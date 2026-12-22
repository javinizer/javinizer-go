package history

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func TestIndependentDirectoryPublicationProofRecovery(t *testing.T) {
	for _, kind := range []string{"delete", "move"} {
		for _, mutation := range []string{"owned-blocked", "foreign", "symlink"} {
			t.Run(kind+"/"+mutation, func(t *testing.T) {
				root, base := t.TempDir(), afero.NewOsFs()
				old, cur := filepath.Join(root, "incoming"), filepath.Join(root, "ABC-123")
				published := filepath.Join(cur, "published.srt")
				mustWriteFile(t, base, published, "owned publication", 0644)
				pi, err := statResidentTestIdentity(t, base, published)
				require.NoError(t, err)
				dev, ino, ok := fsutil.BoundObjectIdentity(base, published, pi)
				require.True(t, ok)
				di, err := statResidentTestIdentity(t, base, cur)
				require.NoError(t, err)
				ddev, dino, ok := fsutil.BoundObjectIdentity(base, cur, di)
				require.True(t, ok)
				mode := uint32(pi.Mode().Perm())
				proof := models.DeleteEntry{IdentityMode: &mode, Path: published, RecoveryPublication: true, IdentityStrong: true, IdentityPinned: true, IdentityDev: dev, IdentityIno: ino, IdentitySize: pi.Size(), IdentityModUnix: pi.ModTime().Unix()}
				ledger := models.GeneratedFilesJSON{PrimaryResident: true, DirectoryMove: &models.DirectoryMove{Original: old, Locations: []string{cur}, Device: ddev, Inode: dino}}
				if kind == "delete" {
					ledger.PlannedDeletes = []models.DeleteEntry{proof}
				} else {
					ledger.MoveBack = []models.FileMove{{OriginalPath: filepath.Join(old, "original.srt"), NewPath: published, Proof: &proof}}
				}
				var foreign os.FileInfo
				external := filepath.Join(root, "external.srt")
				if mutation != "owned-blocked" {
					require.NoError(t, base.Rename(published, published+".saved"))
					if mutation == "foreign" {
						mustWriteFile(t, base, published, "foreign publication", 0644)
						foreign, err = statResidentTestIdentity(t, base, published)
						require.NoError(t, err)
					} else {
						mustWriteFile(t, base, external, "external", 0644)
						mustSymlink(t, external, published)
					}
				}
				dsn := filepath.Join(root, "ledger.sqlite")
				db := openTestSQLite(t, dsn)
				repo := database.NewBatchFileOperationRepository(db)
				op := mustCreateOp(t, repo, &models.BatchFileOperation{
					BatchJobID: "directory-proof", MovieID: "ABC-123", OriginalPath: filepath.Join(old, "resident.mp4"),
					OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusFailed,
					InPlaceRenamed: true, OriginalDirPath: old, GeneratedFiles: models.MarshalLedgerJSON(ledger),
				})
				var blockRemove, blockRename string
				blocked := false
				if mutation == "owned-blocked" {
					if kind == "delete" {
						blockRemove = filepath.Join(old, "published.srt")
					} else {
						blockRename = filepath.Join(old, "original.srt")
					}
				}
				block := &hookLstaterFS{hookFS: hookFS{
					Fs: base,
					onRemove: func(p string) error {
						if filepath.Clean(p) == blockRemove {
							blocked = true
							return os.ErrPermission
						}
						return base.Remove(p)
					},
					onRename: func(a, b string) error {
						if filepath.Clean(b) == blockRename || filepath.Clean(a) == blockRemove {
							blocked = true
							return os.ErrPermission
						}
						return base.Rename(a, b)
					},
				}}
				result, err := NewReverter(block, repo).RevertBatch(context.Background(), op.BatchJobID)
				require.NoError(t, err)
				restored, err := statResidentTestIdentity(t, base, old)
				require.True(t, err == nil && sameResidentTestIdentity(di, restored))
				nowPath := filepath.Join(old, "published.srt")
				if mutation == "owned-blocked" {
					require.True(t, blocked && result.Succeeded == 0 && result.Failed == 1)
					require.NoError(t, db.Close())
					db = openTestSQLite(t, dsn)
					defer db.Close()
					retry, err := NewReverter(base, database.NewBatchFileOperationRepository(db)).RevertBatch(context.Background(), op.BatchJobID)
					require.True(t, err == nil && retry.Succeeded == 1 && retry.Failed == 0)
					statOrMissing(t, base, nowPath, false)
					if kind == "move" {
						now, err := statResidentTestIdentity(t, base, filepath.Join(old, "original.srt"))
						require.True(t, err == nil && sameResidentTestIdentity(pi, now))
					}
				} else {
					defer db.Close()
					require.True(t, result.Succeeded == 1 && result.Failed == 0)
					if mutation == "foreign" {
						now, err := statResidentTestIdentity(t, base, nowPath)
						require.True(t, err == nil && sameResidentTestIdentity(foreign, now))
					} else {
						link, err := os.Readlink(nowPath)
						require.True(t, err == nil && link == external)
					}
					statOrMissing(t, base, filepath.Join(old, "original.srt"), false)
				}
			})
		}
	}
}

func TestIndependentResidentCleanupKeepsEmptyRootAndOutsideParents(t *testing.T) {
	for _, moved := range []bool{false, true} {
		for _, untracked := range []bool{false, true} {
			t.Run(fmt.Sprintf("moved=%v/untracked=%v", moved, untracked), func(t *testing.T) {
				fs, temp := afero.NewOsFs(), t.TempDir()
				original, current := filepath.Join(temp, "resident"), filepath.Join(temp, "resident")
				if moved {
					current = filepath.Join(temp, "renamed")
				}
				require.NoError(t, fs.Mkdir(original, 0755))
				before, err := statResidentTestIdentity(t, fs, original)
				require.NoError(t, err)
				dev, ino, strong := fsutil.BoundObjectIdentity(fs, original, before)
				require.True(t, strong)
				if moved {
					require.NoError(t, fs.Rename(original, current))
				}
				owned := filepath.Join(current, "generated", "deep", "image.jpg")
				mustWriteFile(t, fs, owned, "owned", 0644)
				if untracked {
					require.NoError(t, fs.Mkdir(filepath.Join(current, "untracked-empty"), 0755))
				}
				outsideFile := filepath.Join(original+"-other", "deep", "owned.jpg")
				mustWriteFile(t, fs, outsideFile, "separately owned", 0644)
				ledger := models.GeneratedFilesJSON{PrimaryResident: true, Delete: []string{owned, outsideFile}}
				if moved {
					ledger.DirectoryMove = &models.DirectoryMove{Original: original, Locations: []string{current}, Device: dev, Inode: ino}
				}
				dsn := filepath.Join(temp, "db.sqlite")
				db := openTestSQLite(t, dsn)
				op := mustCreateOp(t, database.NewBatchFileOperationRepository(db), &models.BatchFileOperation{
					BatchJobID: "empty-resident-root", MovieID: "ABC-123", OriginalPath: filepath.Join(original, "missing-primary.mp4"),
					OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
					InPlaceRenamed: moved, OriginalDirPath: original, GeneratedFiles: models.MarshalLedgerJSON(ledger),
				})
				require.NoError(t, db.Close())
				db = openTestSQLite(t, dsn)
				defer db.Close()
				undo, err := NewReverter(fs, database.NewBatchFileOperationRepository(db)).RevertBatch(context.Background(), op.BatchJobID)
				require.True(t, err == nil && undo.Succeeded == 1 && undo.Failed == 0)
				after, err := statResidentTestIdentity(t, fs, original)
				require.True(t, err == nil && sameResidentTestIdentity(before, after))
				statOrMissing(t, fs, filepath.Join(original, "generated"), false)
				statOrMissing(t, fs, outsideFile, false)
				require.DirExists(t, filepath.Dir(outsideFile))
				if untracked {
					require.DirExists(t, filepath.Join(original, "untracked-empty"))
				} else {
					require.Empty(t, dirNames(t, fs, original))
				}
			})
		}
	}
}

func TestPublicationPendingRetainsReplacementAndHistory(t *testing.T) {
	for _, scenario := range []string{"indexed", "fresh-absent", "fresh-present"} {
		t.Run(scenario, func(t *testing.T) {
			fs, repo := afero.NewMemMapFs(), newP3OpRepo()
			dest, backup := "/out/held/poster.jpg", "/out/held/poster.jpg.dlbak."+p3HexB
			writeSweepFile(t, fs, backup, "pre-publication", time.Hour)
			row := journalRow(t, repo, "pending", "held", dest, backup, 1, models.RevertStatusApplied)
			if scenario == "fresh-present" {
				mustWriteFile(t, fs, dest, "retained destination", 0644)
				ledger := readLedger(t, repo, row.ID)
				ledger.Replacements[0].RestorePending = true
				row.GeneratedFiles = models.MarshalLedgerJSON(ledger)
				require.NoError(t, repo.Update(t.Context(), row))
			}
			require.NoError(t, repo.UpdateJournalInTx(t.Context(), row.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
				ledger, err := models.ParseGeneratedFiles(current.GeneratedFiles)
				ledger.PublicationPending = true
				return ledger, true, err
			}))
			if scenario == "indexed" {
				var err error
				row, err = repo.FindByID(t.Context(), row.ID)
				require.NoError(t, err)
			}
			sweeper := NewReplacementSweeper(fs, repo)
			require.False(t, sweeper.restoreAndConsume(t.Context(), row, backup, dest, sweepSlash(backup), nil))
			if scenario == "fresh-present" {
				require.Equal(t, "retained destination", p3ReadFile(t, fs, dest))
			} else {
				statOrMissing(t, fs, dest, false)
			}
			fresh, err := repo.FindByID(t.Context(), row.ID)
			require.True(t, err == nil && models.PrimaryUndoNeedsRetention(*fresh))
			require.Error(t, sweeper.PruneOperationBackups(t.Context(), []models.BatchFileOperation{*fresh}))
		})
	}
}

func TestPublicationRecoveryMoveModeAfterReopen(t *testing.T) {
	for _, mode := range []os.FileMode{0600, 0444, 0751} {
		for _, scenario := range []string{"stored", "missing", "invalid"} {
			t.Run(fmt.Sprintf("%04o/%s", mode, scenario), func(t *testing.T) {
				db, cleanup := setupTestDB(t)
				defer cleanup()
				var dbs []struct{ Name, File string }
				require.NoError(t, db.Raw("PRAGMA database_list").Scan(&dbs).Error)
				var dsn string
				for _, r := range dbs {
					if r.Name == "main" {
						dsn = r.File
					}
				}
				native, root := afero.NewOsFs(), t.TempDir()
				published, original := filepath.Join(root, "published.srt"), filepath.Join(root, "incoming.srt")
				mustWriteFile(t, native, published, "private subtitle", 0600)
				require.NoError(t, native.Chmod(published, mode))
				t.Cleanup(func() { _ = native.Chmod(published, 0600); _ = native.Chmod(original, 0600) })
				info, err := native.Stat(published)
				require.NoError(t, err)
				dev, ino, strong := fsutil.BoundObjectIdentity(native, published, info)
				require.True(t, strong)
				proof := models.DeleteEntry{Path: published, RecoveryPublication: true, IdentityStrong: true, IdentityPinned: true, IdentityDev: dev, IdentityIno: ino, IdentitySize: info.Size(), IdentityModUnix: info.ModTime().Unix()}
				raw := models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryResident: true, MoveBack: []models.FileMove{{OriginalPath: original, NewPath: published, Proof: &proof}}})
				if scenario != "missing" {
					savedMode := uint32(info.Mode().Perm())
					if scenario == "invalid" {
						savedMode = 01000
					}
					raw = strings.Replace(raw, `"identity_strong":true`, fmt.Sprintf(`"identity_strong":true,"identity_mode":%d`, savedMode), 1)
				}
				op := mustCreateOp(t, database.NewBatchFileOperationRepository(db), &models.BatchFileOperation{
					BatchJobID: "recovery-mode", MovieID: "ABC-123", OriginalPath: filepath.Join(root, "resident.mp4"),
					OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusFailed, GeneratedFiles: raw,
				})
				require.NoError(t, db.Close())
				fresh := openTestSQLite(t, dsn)
				defer fresh.Close()
				reopened, crossed := database.NewBatchFileOperationRepository(fresh), 0
				fs := &hookLstaterFS{hookFS: hookFS{Fs: native, onRename: func(a, b string) error {
					if b == original && strings.Contains(a, ".vac.") {
						crossed++
						return syscall.EXDEV
					}
					return native.Rename(a, b)
				}}}
				result, err := NewReverter(fs, reopened).RevertBatch(t.Context(), "recovery-mode")
				require.NoError(t, err)
				if scenario != "stored" {
					require.True(t, result.Succeeded == 0 && result.Failed == 1)
					saved, err := reopened.FindByID(t.Context(), op.ID)
					require.True(t, err == nil && saved.RevertStatus == models.RevertStatusFailed)
					return
				}
				restored, err := native.Stat(original)
				require.True(t, err == nil && result.Succeeded == 1 && crossed > 0 && info.Mode().Perm() == restored.Mode().Perm())
			})
		}
	}
}

func TestPublicationRecoveryRejectsMidstreamModeDrift(t *testing.T) {
	native, root := afero.NewOsFs(), t.TempDir()
	source, target := filepath.Join(root, "published"), filepath.Join(root, "original")
	mustWriteFile(t, native, source, "private subtitle", 0600)
	require.NoError(t, native.Chmod(source, 0644))
	t.Cleanup(func() { _ = native.Chmod(source, 0600); _ = native.Chmod(target, 0600) })
	info, err := native.Stat(source)
	require.NoError(t, err)
	dev, ino, strong := fsutil.BoundObjectIdentity(native, source, info)
	require.True(t, strong)
	mode := uint32(info.Mode().Perm())
	proof := &models.DeleteEntry{IdentityStrong: true, IdentityDev: dev, IdentityIno: ino, IdentitySize: info.Size(), IdentityModUnix: info.ModTime().Unix(), IdentityMode: &mode}
	fs := &hookLstaterFS{hookFS: hookFS{
		Fs: native,
		onRename: func(a, b string) error {
			if b == target && strings.Contains(a, ".vac.") {
				return syscall.EXDEV
			}
			return native.Rename(a, b)
		},
		onOpen: func(path string) (afero.File, error) {
			file, err := native.Open(path)
			if err == nil && strings.Contains(path, ".vac.") {
				fired := false
				return &hookFile{File: file, onRead: func(p []byte) (int, error) {
					n, rerr := file.Read(p)
					if n > 0 && !fired {
						fired = true
						if modeErr := os.Chmod(file.Name(), 0444); modeErr != nil {
							return n, modeErr
						}
					}
					return n, rerr
				}}, nil
			}
			return file, err
		},
	}}
	require.ErrorIs(t, recoverPublicationMove(fs, models.FileMove{NewPath: source, OriginalPath: target, Proof: proof}), fsutil.ErrTakeAsideForeign)
	require.FileExists(t, source)
	statOrMissing(t, native, target, false)
}

func TestRecoverPublicationMoveBoundIdentity(t *testing.T) {
	for _, kind := range []string{"same", "foreign", "weak", "missing mode", "invalid mode", "changed mode"} {
		t.Run(kind, func(t *testing.T) {
			fs, root := afero.NewOsFs(), t.TempDir()
			source, target := filepath.Join(root, "published"), filepath.Join(root, "original")
			mustWriteFile(t, fs, source, "bytes", 0600)
			info, err := fs.Stat(source)
			require.NoError(t, err)
			dev, ino, strong := fsutil.BoundObjectIdentity(fs, source, info)
			require.True(t, strong)
			mode := uint32(info.Mode().Perm())
			proof := &models.DeleteEntry{IdentityMode: &mode, Path: source, IdentityPinned: true, IdentityStrong: true, IdentityDev: dev, IdentityIno: ino, IdentitySize: info.Size(), IdentityModUnix: info.ModTime().Unix()}
			switch kind {
			case "foreign":
				require.NoError(t, fs.Rename(source, source+".saved"))
				mustWriteFile(t, fs, source, "bytes", 0600)
				require.NoError(t, fs.Chtimes(source, info.ModTime(), info.ModTime()))
			case "weak":
				proof.IdentityStrong = false
			case "missing mode":
				proof.IdentityMode = nil
			case "invalid mode":
				inv := uint32(01000)
				proof.IdentityMode = &inv
			case "changed mode":
				require.NoError(t, fs.Chmod(source, 0444))
				t.Cleanup(func() { _ = fs.Chmod(source, 0600) })
			}
			err = recoverPublicationMove(fs, models.FileMove{OriginalPath: target, NewPath: source, Proof: proof})
			if kind == "same" {
				require.NoError(t, err)
				require.FileExists(t, target)
			} else {
				require.Error(t, err)
				require.FileExists(t, source)
				statOrMissing(t, fs, target, false)
			}
		})
	}
}

func TestPublicationRecoveryStatusProof(t *testing.T) {
	for _, kind := range []string{"legacy", "missing", "unproven", "unobservable", "same before", "same after", "foreign", "directory", "weak", "link", "link foreign", "link regular", "link unavailable", "link error"} {
		t.Run(kind, func(t *testing.T) {
			native := afero.NewOsFs()
			var fs afero.Fs = native
			path := filepath.Join(t.TempDir(), "output")
			mustWriteFile(t, native, path, "bytes", 0600)
			info, err := native.Stat(path)
			require.NoError(t, err)
			dev, ino, strong := fsutil.BoundObjectIdentity(native, path, info)
			require.True(t, strong)
			proof := models.DeleteEntry{Path: path, RecoveryPublication: true, IdentityStrong: true, IdentityPinned: true, IdentityDev: dev, IdentityIno: ino, IdentitySize: info.Size(), IdentityModUnix: info.ModTime().Unix()}
			after, wantErr := false, false
			switch kind {
			case "legacy":
				proof.RecoveryPublication = false
			case "missing":
				require.NoError(t, native.Remove(path))
			case "unproven":
				proof.RecoveryUnproven, wantErr = true, true
			case "unobservable":
				fs, wantErr = &hookLstaterFS{hookFS: hookFS{Fs: native}, onLstat: func(string) (os.FileInfo, bool, error) { return nil, true, os.ErrPermission }}, true
			case "same after":
				after, wantErr = true, true
			case "foreign":
				proof.IdentityIno++
				after = true
			case "directory":
				require.NoError(t, native.Remove(path))
				require.NoError(t, native.Mkdir(path, 0700))
				after = true
			case "weak":
				proof.IdentityStrong, wantErr = false, true
			case "link regular":
				proof.LinkTarget, after = "source", true
			case "link", "link foreign", "link unavailable", "link error":
				require.NoError(t, native.Remove(path))
				mustSymlink(t, "source", path)
				proof.LinkTarget = "source"
				switch kind {
				case "link":
					after, wantErr = true, true
				case "link foreign":
					proof.LinkTarget, after = "different", true
				case "link unavailable":
					fs, wantErr = &hookLstaterFS{hookFS: hookFS{Fs: native}}, true
				case "link error":
					fs, wantErr = &hookLinkReaderFS{hookLstaterFS: hookLstaterFS{hookFS: hookFS{Fs: native}}, onReadlink: func(string) (string, error) { return "", os.ErrPermission }}, true
				}
			}
			err = checkPublicationRecovery(fs, models.GeneratedFilesJSON{PlannedDeletes: []models.DeleteEntry{proof}, MoveBack: []models.FileMove{{Proof: &proof}, {}}}, after)
			require.Equal(t, wantErr, err != nil)
		})
	}
}

func TestPublicationRecoveryRetainedOutputStaysRetryable(t *testing.T) {
	for _, weak := range []bool{false, true} {
		t.Run(fmt.Sprint("weak=", weak), func(t *testing.T) {
			db, cleanup := setupTestDB(t)
			defer cleanup()
			repo, native, path := database.NewBatchFileOperationRepository(db), afero.NewOsFs(), filepath.Join(t.TempDir(), "output")
			mustWriteFile(t, native, path, "owned", 0600)
			info, err := native.Stat(path)
			require.NoError(t, err)
			dev, ino, strong := fsutil.BoundObjectIdentity(native, path, info)
			require.True(t, strong)
			proof := models.DeleteEntry{Path: path, RecoveryPublication: true, RecoveryUnproven: weak, IdentityStrong: true, IdentityPinned: true, IdentityDev: dev, IdentityIno: ino, IdentitySize: info.Size(), IdentityModUnix: info.ModTime().Unix()}
			op := mustCreateOp(t, repo, &models.BatchFileOperation{BatchJobID: "rs", MovieID: "ABC-123", OriginalPath: path + ".primary", OperationType: models.OperationTypeCopy, RevertStatus: models.RevertStatusFailed, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryResident: true, PlannedDeletes: []models.DeleteEntry{proof}})})
			result, err := NewReverter(&hookLstaterFS{hookFS: hookFS{Fs: native, onRemove: func(string) error { return os.ErrPermission }}}, repo).revertFile(t.Context(), op)
			require.True(t, err == nil && result.Outcome == models.RevertOutcomeFailed)
			require.NoError(t, native.Remove(path))
			result, err = NewReverter(native, repo).revertFile(t.Context(), op)
			require.True(t, err == nil && result.Outcome == models.RevertOutcomeReverted)
		})
	}
}

type residentCleanupMaskedInfo struct{ os.FileInfo }

func (residentCleanupMaskedInfo) Sys() any { return nil }

func TestResidentCleanupAliasBoundaryRequiresNativeDirectoryProof(t *testing.T) {
	for _, scenario := range []string{"match", "empty-stop", "dot-stop", "no-lstat", "weak", "masked-native", "missing-stop", "missing-child", "file-stop", "file-child", "foreign-root", "following", "symlink-child"} {
		t.Run(scenario, func(t *testing.T) {
			var fs afero.Fs = afero.NewOsFs()
			root := t.TempDir()
			if scenario == "weak" {
				fs = afero.NewMemMapFs()
			}
			stop := filepath.Join(root, "resident")
			dir := filepath.Join(stop, "deep")
			require.NoError(t, fs.MkdirAll(dir, 0755))
			switch scenario {
			case "empty-stop":
				stop = ""
			case "dot-stop":
				stop = "."
			case "no-lstat":
				fs = struct{ afero.Fs }{fs}
			case "masked-native":
				base := fs
				fs = &hookLstaterFS{hookFS: hookFS{Fs: base}, onLstat: func(path string) (os.FileInfo, bool, error) {
					info, follow, err := base.(afero.Lstater).LstatIfPossible(path)
					if err != nil {
						return nil, follow, err
					}
					return residentCleanupMaskedInfo{info}, follow, nil
				}}
			case "missing-stop":
				stop = filepath.Join(root, "missing")
			case "missing-child":
				dir = filepath.Join(root, "missing")
			case "file-stop":
				stop = filepath.Join(root, "file")
				mustWriteFile(t, fs, stop, "file", 0644)
			case "file-child":
				dir = filepath.Join(root, "file")
				mustWriteFile(t, fs, dir, "file", 0644)
			case "foreign-root":
				dir = filepath.Join(root, "other", "deep")
				require.NoError(t, fs.MkdirAll(dir, 0755))
			case "following":
				fs = &residentDirFaultFS{Fs: fs, fault: "following"}
			case "symlink-child":
				dir = filepath.Join(root, "link")
				mustSymlink(t, stop, dir)
			}
			got := residentCleanupAliasBoundary(fs, dir, stop)
			if scenario == "match" {
				require.Equal(t, stop, got)
			} else {
				require.Empty(t, got)
			}
		})
	}
}

func TestResidentCleanupCaseSensitiveRootsStayDistinct(t *testing.T) {
	fs, root := afero.NewOsFs(), t.TempDir()
	lower, upper := filepath.Join(root, "resident"), filepath.Join(root, "RESIDENT")
	require.NoError(t, fs.Mkdir(lower, 0755))
	if _, err := fs.Stat(upper); err == nil {
		t.Skip("case-sensitive volume required")
	}
	branch := filepath.Join(upper, "deep")
	require.NoError(t, fs.MkdirAll(branch, 0755))
	require.Empty(t, residentCleanupAliasBoundary(fs, branch, lower))
}

func TestResidentDirectoryPublicUndoRefusesOccupiedOriginal(t *testing.T) {
	root, fs := t.TempDir(), afero.NewOsFs()
	original, current := filepath.Join(root, "original"), filepath.Join(root, "current")
	owned, foreign := filepath.Join(current, "video.mp4"), filepath.Join(original, "foreign.txt")
	mustWriteFile(t, fs, owned, "owned video", 0600)
	mustWriteFile(t, fs, foreign, "foreign content", 0600)
	admitted, err := fs.Stat(current)
	require.NoError(t, err)
	dev, ino, strong := fsutil.BoundObjectIdentity(fs, current, admitted)
	require.True(t, strong)
	dbPath := filepath.Join(root, "history.sqlite")
	db := openTestSQLite(t, dbPath)
	t.Cleanup(func() { _ = db.Close() })
	repo := database.NewBatchFileOperationRepository(db)
	ledger := models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryResident: true, DirectoryMove: &models.DirectoryMove{Original: original, Locations: []string{current}, Device: dev, Inode: ino}})
	op := mustCreateOp(t, repo, &models.BatchFileOperation{
		BatchJobID: "occupied-directory", MovieID: "GOOD-701", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
		OriginalPath: filepath.Join(original, "video.mp4"), NewPath: owned, OriginalDirPath: original, InPlaceRenamed: true, GeneratedFiles: ledger,
	})
	result, err := NewReverter(fs, repo).RevertBatch(t.Context(), op.BatchJobID)
	require.True(t, err == nil && result.Failed == 1 && result.Outcomes[0].Reason == models.RevertReasonDestinationConflict)
	require.Contains(t, result.Outcomes[0].Error, "directory recovery destination conflict")
	require.NoError(t, db.Close())
	db = openTestSQLite(t, dbPath)
	stored, err := database.NewBatchFileOperationRepository(db).FindByID(t.Context(), op.ID)
	require.True(t, err == nil && stored.RevertStatus == models.RevertStatusFailed)
	requireOnlyUndoAdmissionChanged(t, ledger, stored.GeneratedFiles)
	require.True(t, p3ReadFile(t, fs, owned) == "owned video" && p3ReadFile(t, fs, foreign) == "foreign content")
}

type residentDirFaultFS struct {
	afero.Fs
	fault             string
	original, current string
	fired             bool
}

func (f *residentDirFaultFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	if f.fault == "lstat" {
		return nil, true, os.ErrPermission
	}
	info, nofollow, err := f.Fs.(afero.Lstater).LstatIfPossible(path)
	if f.fault == "following" {
		nofollow = false
	}
	return info, nofollow, err
}
func (f *residentDirFaultFS) OpenFile(path string, flags int, mode os.FileMode) (afero.File, error) {
	if strings.Contains(filepath.Base(path), ".javinizer-directory-") {
		if f.fault == "open" {
			return nil, os.ErrPermission
		}
		file, err := f.Fs.OpenFile(path, flags, mode)
		if err != nil {
			return nil, err
		}
		return &hookFile{File: file,
			onStat: func() (os.FileInfo, error) {
				if f.fault == "stat" {
					return nil, os.ErrPermission
				}
				return file.Stat()
			},
			onClose: func() error {
				err := file.Close()
				if f.fault == "close" {
					return os.ErrPermission
				}
				return err
			},
		}, nil
	}
	return f.Fs.OpenFile(path, flags, mode)
}
func (f *residentDirFaultFS) Rename(source, target string) error {
	if (f.fault == "take" && source == f.current) || (f.fault == "publish" && target == f.original) {
		return os.ErrPermission
	}
	if f.fault == "swap" && source == f.current && !f.fired {
		f.fired = true
		if err := f.Fs.Rename(source, source+".saved"); err != nil {
			return err
		}
		if err := f.Fs.Mkdir(source, 0755); err != nil {
			return err
		}
	}
	return f.Fs.Rename(source, target)
}

type residentDirFaultRepo struct {
	database.BatchFileOperationRepositoryInterface
	fault string
}

func (r residentDirFaultRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	if r.fault == "transaction" {
		return errors.New("injected transaction failure")
	}
	return r.BatchFileOperationRepositoryInterface.UpdateJournalInTx(ctx, id, func(op *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		if r.fault == "malformed" {
			op.GeneratedFiles = "{"
		}
		if r.fault == "missing" {
			op.GeneratedFiles = "{}"
		}
		return fn(op)
	})
}

func TestResidentDirectoryRecoveryFaults(t *testing.T) {
	for _, fault := range []string{"none", "transaction", "malformed", "missing", "open", "stat", "close", "take", "publish", "swap", "lstat", "following", "no-lstat", "missing-object", "occupied-original", "already-restored", "symlink"} {
		t.Run(fault, func(t *testing.T) {
			base, root := afero.NewOsFs(), t.TempDir()
			old, current := filepath.Join(root, "old"), filepath.Join(root, "new")
			require.NoError(t, base.Mkdir(current, 0755))
			info, err := statResidentTestIdentity(t, base, current)
			require.NoError(t, err)
			dev, ino, strong := fsutil.BoundObjectIdentity(base, current, info)
			require.True(t, strong)
			move := &models.DirectoryMove{Original: old, Locations: []string{current}, Device: dev, Inode: ino}
			repo := newP3OpRepo()
			op := mustCreateOp(t, repo, &models.BatchFileOperation{OriginalPath: filepath.Join(old, "video.mp4"), OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryResident: true, DirectoryMove: move})})
			var fs afero.Fs = &residentDirFaultFS{Fs: base, fault: fault, original: old, current: current}
			switch fault {
			case "no-lstat":
				fs = struct{ afero.Fs }{base}
			case "missing-object":
				require.NoError(t, base.Remove(current))
			case "occupied-original":
				require.NoError(t, base.Mkdir(old, 0755))
			case "already-restored":
				require.NoError(t, base.Rename(current, old))
			case "symlink":
				require.NoError(t, base.Rename(current, current+".saved"))
				mustSymlink(t, current+".saved", current)
			}
			err = NewReverter(fs, residentDirFaultRepo{repo, fault}).restoreResidentDirectory(t.Context(), op, move)
			if fault == "none" || fault == "already-restored" {
				require.NoError(t, err)
				after, err := statResidentTestIdentity(t, base, old)
				require.True(t, err == nil && sameResidentTestIdentity(info, after))
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestResidentDirectoryRemapAndGuard(t *testing.T) {
	move := &models.DirectoryMove{Original: "/old", Locations: []string{"/new", "/scratch"}}
	require.Empty(t, remapResidentDirectoryPath(move, ""))
	require.Equal(t, filepath.FromSlash("/old/subtitle"), remapResidentDirectoryPath(move, "/new/subtitle"))
	require.Equal(t, "/outside/file", remapResidentDirectoryPath(move, "/outside/file"))
	require.False(t, directoryIdentityMatches(afero.NewOsFs(), "", nil, move))
	repo := newP3OpRepo()
	op := mustCreateOp(t, repo, &models.BatchFileOperation{OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{DirectoryMove: move})})
	result, err := NewReverter(afero.NewOsFs(), repo).revertFile(t.Context(), op)
	require.True(t, err == nil && result.Reason == models.RevertReasonUnexpectedPathState)
}

type residentTestIdentity struct {
	os.FileInfo
	device, inode uint64
}

func statResidentTestIdentity(t *testing.T, fs afero.Fs, path string) (os.FileInfo, error) {
	t.Helper()
	info, err := fs.Stat(path)
	if err != nil {
		return nil, err
	}
	dev, ino, strong := fsutil.BoundObjectIdentity(fs, path, info)
	require.True(t, strong)
	return residentTestIdentity{info, dev, ino}, nil
}

func sameResidentTestIdentity(a, b os.FileInfo) bool {
	x, xok := a.(residentTestIdentity)
	y, yok := b.(residentTestIdentity)
	return xok && yok && x.device == y.device && x.inode == y.inode
}

func TestResidentNativeIdentitySnapshotRejectsSameByteSuccessor(t *testing.T) {
	for _, directory := range []bool{false, true} {
		t.Run(map[bool]string{false: "file", true: "directory"}[directory], func(t *testing.T) {
			fs, original := afero.NewOsFs(), filepath.Join(t.TempDir(), "original")
			create := func(path string) {
				if directory {
					require.NoError(t, fs.Mkdir(path, 0755))
					path = filepath.Join(path, "payload")
				}
				mustWriteFile(t, fs, path, "identical payload", 0644)
			}
			create(original)
			before, err := statResidentTestIdentity(t, fs, original)
			require.NoError(t, err)
			saved := original + ".saved"
			require.NoError(t, fs.Rename(original, saved))
			create(original)
			require.NoError(t, fs.Chtimes(original, before.ModTime(), before.ModTime()))
			replacement, err := statResidentTestIdentity(t, fs, original)
			require.True(t, err == nil && !sameResidentTestIdentity(before, replacement))
			moved, err := statResidentTestIdentity(t, fs, saved)
			require.True(t, err == nil && sameResidentTestIdentity(before, moved) && !sameResidentTestIdentity(before.(residentTestIdentity).FileInfo, moved))
		})
	}
}
