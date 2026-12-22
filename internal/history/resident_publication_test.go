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
				root := t.TempDir()
				base := afero.NewOsFs()
				old := filepath.Join(root, "incoming")
				cur := filepath.Join(root, "ABC-123")
				require.NoError(t, base.Mkdir(cur, 0755))
				published := filepath.Join(cur, "published.srt")
				require.NoError(t, afero.WriteFile(base, published, []byte("owned publication"), 0644))
				pi, e := statResidentTestIdentity(t, base, published)
				require.NoError(t, e)
				dev, ino, ok := fsutil.BoundObjectIdentity(base, published, pi)
				require.True(t, ok)
				di, e := statResidentTestIdentity(t, base, cur)
				require.NoError(t, e)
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
						require.NoError(t, afero.WriteFile(base, published, []byte("foreign publication"), 0644))
						foreign, e = statResidentTestIdentity(t, base, published)
						require.NoError(t, e)
					} else {
						require.NoError(t, afero.WriteFile(base, external, []byte("external"), 0644))
						if e := os.Symlink(external, published); e != nil {
							t.Skipf("symlink unavailable: %v", e)
						}
					}
				}
				dsn := filepath.Join(root, "ledger.sqlite")
				open := func() *database.DB {
					db, e := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
					require.NoError(t, e)
					require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
					return db
				}
				db := open()
				repo := database.NewBatchFileOperationRepository(db)
				op := &models.BatchFileOperation{BatchJobID: "directory-proof", MovieID: "ABC-123", OriginalPath: filepath.Join(old, "resident.mp4"), OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusFailed, InPlaceRenamed: true, OriginalDirPath: old, GeneratedFiles: models.MarshalLedgerJSON(ledger)}
				require.NoError(t, repo.Create(context.Background(), op))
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
				result, e := NewReverter(block, repo).RevertBatch(context.Background(), op.BatchJobID)
				require.NoError(t, e)
				t.Logf("initial Undo %+v", result)
				restored, e := statResidentTestIdentity(t, base, old)
				require.NoError(t, e)
				require.True(t, sameResidentTestIdentity(di, restored))
				nowPath := filepath.Join(old, "published.srt")
				if mutation == "owned-blocked" {
					require.True(t, blocked, "injected cleanup refusal must execute after directory return")
					require.Zero(t, result.Succeeded)
					require.Equal(t, 1, result.Failed)
					now, e := statResidentTestIdentity(t, base, nowPath)
					require.NoError(t, e)
					require.True(t, sameResidentTestIdentity(pi, now))
					row, e := repo.FindByID(context.Background(), op.ID)
					require.NoError(t, e)
					saved, e := models.ParseGeneratedFiles(row.GeneratedFiles)
					require.NoError(t, e)
					if kind == "delete" {
						require.Len(t, saved.PlannedDeletes, 1)
						require.True(t, saved.PlannedDeletes[0].RecoveryPublication)
					} else {
						require.Len(t, saved.MoveBack, 1)
						require.NotNil(t, saved.MoveBack[0].Proof)
						require.True(t, saved.MoveBack[0].Proof.RecoveryPublication)
					}
					require.NoError(t, db.Close())
					db = open()
					defer db.Close()
					repo = database.NewBatchFileOperationRepository(db)
					retry, e := NewReverter(base, repo).RevertBatch(context.Background(), op.BatchJobID)
					require.NoError(t, e)
					t.Logf("retry %+v", retry)
					require.Equal(t, 1, retry.Succeeded)
					require.Zero(t, retry.Failed)
					_, e = statResidentTestIdentity(t, base, nowPath)
					require.True(t, os.IsNotExist(e))
					if kind == "move" {
						now, e := statResidentTestIdentity(t, base, filepath.Join(old, "original.srt"))
						require.NoError(t, e)
						require.True(t, sameResidentTestIdentity(pi, now))
					}
				} else {
					defer db.Close()
					require.Equal(t, 1, result.Succeeded)
					require.Zero(t, result.Failed)
					if mutation == "foreign" {
						now, e := statResidentTestIdentity(t, base, nowPath)
						require.NoError(t, e)
						require.True(t, sameResidentTestIdentity(foreign, now))
						body, e := afero.ReadFile(base, nowPath)
						require.NoError(t, e)
						require.Equal(t, "foreign publication", string(body))
					} else {
						link, e := os.Readlink(nowPath)
						require.NoError(t, e)
						require.Equal(t, external, link)
						body, e := afero.ReadFile(base, external)
						require.NoError(t, e)
						require.Equal(t, "external", string(body))
					}
					_, e = statResidentTestIdentity(t, base, filepath.Join(old, "original.srt"))
					require.True(t, os.IsNotExist(e), fmt.Sprint("foreign successor must not be moved", e))
				}
			})
		}
	}
}

func TestIndependentResidentCleanupKeepsEmptyRootAndOutsideParents(t *testing.T) {
	for _, moved := range []bool{false, true} {
		for _, untracked := range []bool{false, true} {
			t.Run(fmt.Sprintf("moved=%v/untracked=%v", moved, untracked), func(t *testing.T) {
				fs := afero.NewOsFs()
				temp := t.TempDir()
				original := filepath.Join(temp, "resident")
				current := original
				if moved {
					current = filepath.Join(temp, "renamed")
				}
				require.NoError(t, fs.Mkdir(original, 0755))
				before, e := statResidentTestIdentity(t, fs, original)
				require.NoError(t, e)
				dev, ino, strong := fsutil.BoundObjectIdentity(fs, original, before)
				require.True(t, strong)
				if moved {
					require.NoError(t, fs.Rename(original, current))
				}
				owned := filepath.Join(current, "generated", "deep", "image.jpg")
				require.NoError(t, fs.MkdirAll(filepath.Dir(owned), 0755))
				require.NoError(t, afero.WriteFile(fs, owned, []byte("owned"), 0644))
				if untracked {
					require.NoError(t, fs.Mkdir(filepath.Join(current, "untracked-empty"), 0755))
				}
				outside := original + "-other"
				outsideFile := filepath.Join(outside, "deep", "owned.jpg")
				require.NoError(t, fs.MkdirAll(filepath.Dir(outsideFile), 0755))
				require.NoError(t, afero.WriteFile(fs, outsideFile, []byte("separately owned"), 0644))
				ledger := models.GeneratedFilesJSON{PrimaryResident: true, Delete: []string{owned, outsideFile}}
				if moved {
					ledger.DirectoryMove = &models.DirectoryMove{Original: original, Locations: []string{current}, Device: dev, Inode: ino}
				}
				dsn := filepath.Join(temp, "db.sqlite")
				db, e := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
				require.NoError(t, e)
				require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
				repo := database.NewBatchFileOperationRepository(db)
				op := &models.BatchFileOperation{BatchJobID: "empty-resident-root", MovieID: "ABC-123", OriginalPath: filepath.Join(original, "missing-primary.mp4"), OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, InPlaceRenamed: moved, OriginalDirPath: original, GeneratedFiles: models.MarshalLedgerJSON(ledger)}
				require.NoError(t, repo.Create(context.Background(), op))
				require.NoError(t, db.Close())
				db, e = database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
				require.NoError(t, e)
				defer db.Close()
				repo = database.NewBatchFileOperationRepository(db)
				undo, e := NewReverter(fs, repo).RevertBatch(context.Background(), op.BatchJobID)
				require.NoError(t, e)
				require.Equal(t, 1, undo.Succeeded)
				require.Zero(t, undo.Failed)
				after, e := statResidentTestIdentity(t, fs, original)
				require.NoError(t, e, "resident directory must survive even when now empty")
				require.True(t, sameResidentTestIdentity(before, after))
				_, e = fs.Stat(filepath.Join(original, "generated"))
				require.True(t, os.IsNotExist(e))
				_, e = fs.Stat(filepath.Join(original, "missing-primary.mp4"))
				require.True(t, os.IsNotExist(e))
				_, e = fs.Stat(outsideFile)
				require.True(t, os.IsNotExist(e))
				require.DirExists(t, filepath.Dir(outsideFile), "outside parent chain is outside cleanup authority")
				if untracked {
					require.DirExists(t, filepath.Join(original, "untracked-empty"))
				} else {
					entries, e := afero.ReadDir(fs, original)
					require.NoError(t, e)
					require.Empty(t, entries)
				}
			})
		}
	}
}

func TestPublicationPendingRetainsReplacementAndHistory(t *testing.T) {
	for _, scenario := range []string{"indexed", "fresh-absent", "fresh-present"} {
		t.Run(scenario, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			repo := newP3OpRepo()
			dest := "/out/held/poster.jpg"
			backup := dest + ".dlbak." + p3HexB
			require.NoError(t, fs.MkdirAll("/out/held", 0755))
			writeSweepFile(t, fs, backup, "pre-publication", time.Hour)
			row := journalRow(t, repo, "pending", "held", dest, backup, 1, models.RevertStatusApplied)
			if scenario == "fresh-present" {
				require.NoError(t, afero.WriteFile(fs, dest, []byte("retained destination"), 0644))
				ledger, e := models.ParseGeneratedFiles(row.GeneratedFiles)
				require.NoError(t, e)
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
				var e error
				row, e = repo.FindByID(t.Context(), row.ID)
				require.NoError(t, e)
			}
			sweeper := NewReplacementSweeper(fs, repo)
			require.False(t, sweeper.restoreAndConsume(t.Context(), row, backup, dest, sweepSlash(backup), nil))
			if scenario == "fresh-present" {
				body, e := afero.ReadFile(fs, dest)
				require.NoError(t, e)
				require.Equal(t, "retained destination", string(body))
			} else {
				_, statErr := fs.Stat(dest)
				require.ErrorIs(t, statErr, os.ErrNotExist)
			}
			body, err := afero.ReadFile(fs, backup)
			require.NoError(t, err)
			require.Equal(t, "pre-publication", string(body))
			fresh, err := repo.FindByID(t.Context(), row.ID)
			require.NoError(t, err)
			require.True(t, models.PrimaryUndoNeedsRetention(*fresh))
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
				var databases []struct{ Name, File string }
				require.NoError(t, db.Raw("PRAGMA database_list").Scan(&databases).Error)
				dsn := ""
				for _, row := range databases {
					if row.Name == "main" {
						dsn = row.File
					}
				}
				require.NotEmpty(t, dsn)
				native := afero.NewOsFs()
				root := t.TempDir()
				published, original := filepath.Join(root, "published.srt"), filepath.Join(root, "incoming.srt")
				require.NoError(t, afero.WriteFile(native, published, []byte("private subtitle"), 0600))
				require.NoError(t, native.Chmod(published, mode))
				t.Cleanup(func() { _ = native.Chmod(published, 0600); _ = native.Chmod(original, 0600) })
				info, err := native.Stat(published)
				require.NoError(t, err)
				dev, ino, strong := fsutil.BoundObjectIdentity(native, published, info)
				require.True(t, strong)
				proof := models.DeleteEntry{Path: published, RecoveryPublication: true, IdentityStrong: true, IdentityPinned: true, IdentityDev: dev, IdentityIno: ino, IdentitySize: info.Size(), IdentityModUnix: info.ModTime().Unix()}
				ledger := models.GeneratedFilesJSON{PrimaryResident: true, MoveBack: []models.FileMove{{OriginalPath: original, NewPath: published, Proof: &proof}}}
				raw := models.MarshalLedgerJSON(ledger)
				if scenario != "missing" {
					savedMode := uint32(info.Mode().Perm())
					if scenario == "invalid" {
						savedMode = 01000
					}
					raw = strings.Replace(raw, `"identity_strong":true`, fmt.Sprintf(`"identity_strong":true,"identity_mode":%d`, savedMode), 1)
				}
				repo := database.NewBatchFileOperationRepository(db)
				op := &models.BatchFileOperation{BatchJobID: "recovery-mode", MovieID: "ABC-123", OriginalPath: filepath.Join(root, "resident.mp4"), OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusFailed, GeneratedFiles: raw}
				require.NoError(t, repo.Create(t.Context(), op))
				require.NoError(t, db.Close())
				fresh, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
				require.NoError(t, err)
				defer fresh.Close()
				reopened := database.NewBatchFileOperationRepository(fresh)
				crossed := 0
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
					require.Zero(t, result.Succeeded)
					require.Equal(t, 1, result.Failed)
					require.FileExists(t, published)
					_, statErr := native.Stat(original)
					require.True(t, os.IsNotExist(statErr))
					saved, findErr := reopened.FindByID(t.Context(), op.ID)
					require.NoError(t, findErr)
					require.Equal(t, models.RevertStatusFailed, saved.RevertStatus)
					return
				}
				require.Equal(t, 1, result.Succeeded)
				require.Zero(t, result.Failed)
				require.Positive(t, crossed)
				restored, err := native.Stat(original)
				require.NoError(t, err)
				require.Equal(t, info.Mode().Perm(), restored.Mode().Perm(), "preserve actual supported native permission bits across restart and EXDEV")
				_, err = native.Stat(published)
				require.True(t, os.IsNotExist(err))
			})
		}
	}
}

func TestPublicationRecoveryRejectsMidstreamModeDrift(t *testing.T) {
	native := afero.NewOsFs()
	root := t.TempDir()
	source, target := filepath.Join(root, "published"), filepath.Join(root, "original")
	require.NoError(t, afero.WriteFile(native, source, []byte("private subtitle"), 0600))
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
			file, oerr := native.Open(path)
			if oerr == nil && strings.Contains(path, ".vac.") {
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
			return file, oerr
		},
	}}
	err = recoverPublicationMove(fs, models.FileMove{NewPath: source, OriginalPath: target, Proof: proof})
	require.Error(t, err)
	require.ErrorIs(t, err, fsutil.ErrTakeAsideForeign)
	require.FileExists(t, source)
	_, err = native.Stat(target)
	require.True(t, os.IsNotExist(err), "refuse before publishing stale permissions")
	body, err := afero.ReadFile(native, source)
	require.NoError(t, err)
	require.Equal(t, "private subtitle", string(body))
	changed, err := native.Stat(source)
	require.NoError(t, err)
	require.NotEqual(t, info.Mode().Perm(), changed.Mode().Perm())
}

func TestRecoverPublicationMoveBoundIdentity(t *testing.T) {
	for _, kind := range []string{"same", "foreign", "weak", "missing mode", "invalid mode", "changed mode"} {
		t.Run(kind, func(t *testing.T) {
			fs := afero.NewOsFs()
			root := t.TempDir()
			source, target := filepath.Join(root, "published"), filepath.Join(root, "original")
			require.NoError(t, afero.WriteFile(fs, source, []byte("bytes"), 0600))
			info, err := fs.Stat(source)
			require.NoError(t, err)
			dev, ino, strong := fsutil.BoundObjectIdentity(fs, source, info)
			require.True(t, strong)
			mode := uint32(info.Mode().Perm())
			proof := &models.DeleteEntry{IdentityMode: &mode, Path: source, IdentityPinned: true, IdentityStrong: true, IdentityDev: dev, IdentityIno: ino, IdentitySize: info.Size(), IdentityModUnix: info.ModTime().Unix()}
			if kind == "foreign" {
				require.NoError(t, fs.Rename(source, source+".saved"))
				require.NoError(t, afero.WriteFile(fs, source, []byte("bytes"), 0600))
				require.NoError(t, fs.Chtimes(source, info.ModTime(), info.ModTime()))
			}
			if kind == "weak" {
				proof.IdentityStrong = false
			}
			if kind == "missing mode" {
				proof.IdentityMode = nil
			}
			if kind == "invalid mode" {
				invalid := uint32(01000)
				proof.IdentityMode = &invalid
			}
			if kind == "changed mode" {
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
				_, err = fs.Stat(target)
				require.True(t, os.IsNotExist(err))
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
			require.NoError(t, afero.WriteFile(native, path, []byte("bytes"), 0600))
			info, err := native.Stat(path)
			require.NoError(t, err)
			dev, ino, strong := fsutil.BoundObjectIdentity(native, path, info)
			require.True(t, strong)
			proof := models.DeleteEntry{Path: path, RecoveryPublication: true, IdentityStrong: true, IdentityPinned: true, IdentityDev: dev, IdentityIno: ino, IdentitySize: info.Size(), IdentityModUnix: info.ModTime().Unix()}
			after := false
			wantErr := false
			switch kind {
			case "legacy":
				proof.RecoveryPublication = false
			case "missing":
				require.NoError(t, native.Remove(path))
			case "unproven":
				proof.RecoveryUnproven = true
				wantErr = true
			case "unobservable":
				fs = &hookLstaterFS{hookFS: hookFS{Fs: native}, onLstat: func(string) (os.FileInfo, bool, error) { return nil, true, os.ErrPermission }}
				wantErr = true
			case "same after":
				after = true
				wantErr = true
			case "foreign":
				proof.IdentityIno++
				after = true
			case "directory":
				require.NoError(t, native.Remove(path))
				require.NoError(t, native.Mkdir(path, 0700))
				after = true
			case "weak":
				proof.IdentityStrong = false
				wantErr = true
			case "link regular":
				proof.LinkTarget = "source"
				after = true
			case "link", "link foreign", "link unavailable", "link error":
				require.NoError(t, native.Remove(path))
				if err := os.Symlink("source", path); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				proof.LinkTarget = "source"
				switch kind {
				case "link":
					after = true
					wantErr = true
				case "link foreign":
					proof.LinkTarget = "different"
					after = true
				case "link unavailable":
					fs = &hookLstaterFS{hookFS: hookFS{Fs: native}}
					wantErr = true
				case "link error":
					fs = &hookLinkReaderFS{hookLstaterFS: hookLstaterFS{hookFS: hookFS{Fs: native}}, onReadlink: func(string) (string, error) { return "", os.ErrPermission }}
					wantErr = true
				}
			}
			ledger := models.GeneratedFilesJSON{PlannedDeletes: []models.DeleteEntry{proof}, MoveBack: []models.FileMove{{Proof: &proof}, {}}}
			err = checkPublicationRecovery(fs, ledger, after)
			if wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestPublicationRecoveryRetainedOutputStaysRetryable(t *testing.T) {
	for _, weak := range []bool{false, true} {
		t.Run(fmt.Sprint("weak=", weak), func(t *testing.T) {
			db, cleanup := setupTestDB(t)
			defer cleanup()
			repo := database.NewBatchFileOperationRepository(db)
			native := afero.NewOsFs()
			path := filepath.Join(t.TempDir(), "output")
			require.NoError(t, afero.WriteFile(native, path, []byte("owned"), 0600))
			info, err := native.Stat(path)
			require.NoError(t, err)
			dev, ino, strong := fsutil.BoundObjectIdentity(native, path, info)
			require.True(t, strong)
			proof := models.DeleteEntry{Path: path, RecoveryPublication: true, RecoveryUnproven: weak, IdentityStrong: true, IdentityPinned: true, IdentityDev: dev, IdentityIno: ino, IdentitySize: info.Size(), IdentityModUnix: info.ModTime().Unix()}
			ledger := models.GeneratedFilesJSON{PrimaryResident: true, PlannedDeletes: []models.DeleteEntry{proof}}
			op := &models.BatchFileOperation{BatchJobID: "recovery-status", MovieID: "ABC-123", OriginalPath: path + ".primary", OperationType: models.OperationTypeCopy, RevertStatus: models.RevertStatusFailed, GeneratedFiles: models.MarshalLedgerJSON(ledger)}
			require.NoError(t, repo.Create(t.Context(), op))
			r := NewReverter(&hookLstaterFS{hookFS: hookFS{Fs: native, onRemove: func(string) error { return os.ErrPermission }}}, repo)
			result, err := r.revertFile(t.Context(), op)
			require.NoError(t, err)
			require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
			require.FileExists(t, path)
			row, err := repo.FindByID(t.Context(), op.ID)
			require.NoError(t, err)
			require.Equal(t, models.RevertStatusFailed, row.RevertStatus)
			require.NoError(t, native.Remove(path))
			result, err = NewReverter(native, repo).revertFile(t.Context(), op)
			require.NoError(t, err)
			require.Equal(t, models.RevertOutcomeReverted, result.Outcome)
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
				require.NoError(t, afero.WriteFile(fs, stop, []byte("file"), 0644))
			case "file-child":
				dir = filepath.Join(root, "file")
				require.NoError(t, afero.WriteFile(fs, dir, []byte("file"), 0644))
			case "foreign-root":
				dir = filepath.Join(root, "other", "deep")
				require.NoError(t, fs.MkdirAll(dir, 0755))
			case "following":
				fs = &residentDirFaultFS{Fs: fs, fault: "following"}
			case "symlink-child":
				dir = filepath.Join(root, "link")
				if err := os.Symlink(stop, dir); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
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
	fs := afero.NewOsFs()
	root := t.TempDir()
	lower := filepath.Join(root, "resident")
	upper := filepath.Join(root, "RESIDENT")
	require.NoError(t, fs.Mkdir(lower, 0755))
	if _, err := fs.Stat(upper); err == nil {
		t.Skip("fixture requires a case-sensitive volume")
	}
	require.NoError(t, fs.Mkdir(upper, 0755))
	branch := filepath.Join(upper, "deep")
	require.NoError(t, fs.Mkdir(branch, 0755))
	require.Empty(t, residentCleanupAliasBoundary(fs, branch, lower), "spelling similarity must not authorize another native directory")
	require.DirExists(t, lower)
	require.DirExists(t, branch)
}

func TestResidentDirectoryPublicUndoRefusesOccupiedOriginal(t *testing.T) {
	root := t.TempDir()
	original, current := filepath.Join(root, "original"), filepath.Join(root, "current")
	fs := afero.NewOsFs()
	require.NoError(t, fs.Mkdir(current, 0755))
	require.NoError(t, fs.Mkdir(original, 0755))
	owned := filepath.Join(current, "video.mp4")
	foreign := filepath.Join(original, "foreign.txt")
	require.NoError(t, afero.WriteFile(fs, owned, []byte("owned video"), 0600))
	require.NoError(t, afero.WriteFile(fs, foreign, []byte("foreign content"), 0600))
	admitted, err := fs.Stat(current)
	require.NoError(t, err)
	dev, ino, strong := fsutil.BoundObjectIdentity(fs, current, admitted)
	require.True(t, strong)
	foreignInfo, err := fs.Stat(original)
	require.NoError(t, err)
	foreignDev, foreignIno, foreignStrong := fsutil.BoundObjectIdentity(fs, original, foreignInfo)
	require.True(t, foreignStrong)
	dbPath := filepath.Join(root, "history.sqlite")
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dbPath, LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	repo := database.NewBatchFileOperationRepository(db)
	ledger := models.MarshalLedgerJSON(models.GeneratedFilesJSON{
		PrimaryResident: true,
		DirectoryMove:   &models.DirectoryMove{Original: original, Locations: []string{current}, Device: dev, Inode: ino},
	})
	op := &models.BatchFileOperation{BatchJobID: "occupied-directory", MovieID: "GOOD-701", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, OriginalPath: filepath.Join(original, "video.mp4"), NewPath: owned, OriginalDirPath: original, InPlaceRenamed: true, GeneratedFiles: ledger}
	require.NoError(t, repo.Create(t.Context(), op))
	result, err := NewReverter(fs, repo).RevertBatch(t.Context(), op.BatchJobID)
	require.NoError(t, err)
	require.Equal(t, 1, result.Total)
	require.Equal(t, 1, result.Failed)
	require.Zero(t, result.Succeeded)
	require.Zero(t, result.Skipped)
	require.Len(t, result.Outcomes, 1)
	require.Equal(t, op.ID, result.Outcomes[0].OperationID)
	require.Equal(t, models.RevertOutcomeFailed, result.Outcomes[0].Outcome)
	require.Equal(t, models.RevertReasonDestinationConflict, result.Outcomes[0].Reason)
	require.Contains(t, result.Outcomes[0].Error, "directory recovery destination conflict")
	require.Contains(t, result.Outcomes[0].Error, original)
	require.NoError(t, db.Close())
	db, err = database.New(&database.Config{Type: "sqlite", DSN: dbPath, LogLevel: "error"})
	require.NoError(t, err)
	repo = database.NewBatchFileOperationRepository(db)
	stored, err := repo.FindByID(t.Context(), op.ID)
	require.NoError(t, err)
	require.Equal(t, models.RevertStatusFailed, stored.RevertStatus)
	requireOnlyUndoAdmissionChanged(t, ledger, stored.GeneratedFiles)
	after, err := fs.Stat(current)
	require.NoError(t, err)
	afterDev, afterIno, afterStrong := fsutil.BoundObjectIdentity(fs, current, after)
	require.True(t, afterStrong)
	require.Equal(t, dev, afterDev)
	require.Equal(t, ino, afterIno)
	foreignAfter, err := fs.Stat(original)
	require.NoError(t, err)
	foreignAfterDev, foreignAfterIno, foreignAfterStrong := fsutil.BoundObjectIdentity(fs, original, foreignAfter)
	require.True(t, foreignAfterStrong)
	require.Equal(t, foreignDev, foreignAfterDev)
	require.Equal(t, foreignIno, foreignAfterIno)
	content, err := afero.ReadFile(fs, owned)
	require.NoError(t, err)
	require.Equal(t, "owned video", string(content))
	content, err = afero.ReadFile(fs, foreign)
	require.NoError(t, err)
	require.Equal(t, "foreign content", string(content))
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
		return &residentDirFaultFile{File: file, fault: f.fault}, nil
	}
	return f.Fs.OpenFile(path, flags, mode)
}
func (f *residentDirFaultFS) Rename(source, target string) error {
	if f.fault == "take" && source == f.current {
		return os.ErrPermission
	}
	if f.fault == "publish" && target == f.original {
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

type residentDirFaultFile struct {
	afero.File
	fault string
}

func (f *residentDirFaultFile) Stat() (os.FileInfo, error) {
	if f.fault == "stat" {
		return nil, os.ErrPermission
	}
	return f.File.Stat()
}
func (f *residentDirFaultFile) Close() error {
	err := f.File.Close()
	if f.fault == "close" {
		return os.ErrPermission
	}
	return err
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
			base := afero.NewOsFs()
			root := t.TempDir()
			old, current := filepath.Join(root, "old"), filepath.Join(root, "new")
			require.NoError(t, base.Mkdir(current, 0755))
			info, err := statResidentTestIdentity(t, base, current)
			require.NoError(t, err)
			dev, ino, strong := fsutil.BoundObjectIdentity(base, current, info)
			require.True(t, strong)
			move := &models.DirectoryMove{Original: old, Locations: []string{current}, Device: dev, Inode: ino}
			repo := newP3OpRepo()
			op := &models.BatchFileOperation{OriginalPath: filepath.Join(old, "video.mp4"), OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryResident: true, DirectoryMove: move})}
			require.NoError(t, repo.Create(t.Context(), op))
			wrapped := &residentDirFaultFS{Fs: base, fault: fault, original: old, current: current}
			var fs afero.Fs = wrapped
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
				require.NoError(t, os.Symlink(current+".saved", current))
			}
			r := NewReverter(fs, residentDirFaultRepo{repo, fault})
			err = r.restoreResidentDirectory(t.Context(), op, move)
			if fault == "none" || fault == "already-restored" {
				require.NoError(t, err)
				after, e := statResidentTestIdentity(t, base, old)
				require.NoError(t, e)
				require.True(t, sameResidentTestIdentity(info, after))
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
	op := &models.BatchFileOperation{OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{DirectoryMove: move})}
	require.NoError(t, repo.Create(t.Context(), op))
	result, err := NewReverter(afero.NewOsFs(), repo).revertFile(t.Context(), op)
	require.NoError(t, err)
	require.Equal(t, models.RevertReasonUnexpectedPathState, result.Reason)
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
	require.True(t, strong, "native fixture must expose an eager strong identity: %s", path)
	return residentTestIdentity{info, dev, ino}, nil
}

func sameResidentTestIdentity(a, b os.FileInfo) bool {
	x, xok := a.(residentTestIdentity)
	y, yok := b.(residentTestIdentity)
	return xok && yok && x.device == y.device && x.inode == y.inode
}

func TestResidentNativeIdentitySnapshotRejectsSameByteSuccessor(t *testing.T) {
	for _, directory := range []bool{false, true} {
		name := "file"
		if directory {
			name = "directory"
		}
		t.Run(name, func(t *testing.T) {
			fs := afero.NewOsFs()
			original := filepath.Join(t.TempDir(), "original")
			create := func(path string) {
				if directory {
					require.NoError(t, fs.Mkdir(path, 0755))
					path = filepath.Join(path, "payload")
				}
				require.NoError(t, afero.WriteFile(fs, path, []byte("identical payload"), 0644))
			}
			create(original)
			before, err := statResidentTestIdentity(t, fs, original)
			require.NoError(t, err)
			saved := original + ".saved"
			require.NoError(t, fs.Rename(original, saved))
			create(original)
			require.NoError(t, fs.Chtimes(original, before.ModTime(), before.ModTime()))
			replacement, err := statResidentTestIdentity(t, fs, original)
			require.NoError(t, err)
			require.False(t, sameResidentTestIdentity(before, replacement), "same bytes and timestamp must not replace the historical native key")
			moved, err := statResidentTestIdentity(t, fs, saved)
			require.NoError(t, err)
			require.True(t, sameResidentTestIdentity(before, moved), "identity must survive native rename")
			require.False(t, sameResidentTestIdentity(before.(residentTestIdentity).FileInfo, moved), "uncaptured metadata must never count as identity proof")
		})
	}
}
