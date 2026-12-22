package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

type stagedCaseFoldFS struct {
	afero.Fs
	root string
}

func (f *stagedCaseFoldFS) p(p string) string {
	rel, e := filepath.Rel(f.root, p)
	if e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.Join(f.root, strings.ToLower(rel))
	}
	return p
}
func (f *stagedCaseFoldFS) Create(p string) (afero.File, error) { return f.Fs.Create(f.p(p)) }
func (f *stagedCaseFoldFS) Mkdir(p string, m os.FileMode) error { return f.Fs.Mkdir(f.p(p), m) }
func (f *stagedCaseFoldFS) MkdirAll(p string, m os.FileMode) error {
	return f.Fs.MkdirAll(f.p(p), m)
}
func (f *stagedCaseFoldFS) Open(p string) (afero.File, error) { return f.Fs.Open(f.p(p)) }
func (f *stagedCaseFoldFS) OpenFile(p string, flag int, m os.FileMode) (afero.File, error) {
	return f.Fs.OpenFile(f.p(p), flag, m)
}
func (f *stagedCaseFoldFS) Remove(p string) error              { return f.Fs.Remove(f.p(p)) }
func (f *stagedCaseFoldFS) RemoveAll(p string) error           { return f.Fs.RemoveAll(f.p(p)) }
func (f *stagedCaseFoldFS) Rename(a, b string) error           { return f.Fs.Rename(f.p(a), f.p(b)) }
func (f *stagedCaseFoldFS) Stat(p string) (os.FileInfo, error) { return f.Fs.Stat(f.p(p)) }
func (f *stagedCaseFoldFS) LstatIfPossible(p string) (os.FileInfo, bool, error) {
	return f.Fs.(afero.Lstater).LstatIfPossible(f.p(p))
}
func (f *stagedCaseFoldFS) Chmod(p string, m os.FileMode) error { return f.Fs.Chmod(f.p(p), m) }
func (f *stagedCaseFoldFS) Chown(p string, u, g int) error      { return f.Fs.Chown(f.p(p), u, g) }
func (f *stagedCaseFoldFS) Chtimes(p string, a, m time.Time) error {
	return f.Fs.Chtimes(f.p(p), a, m)
}

// Exercise both a deterministic native-backed case-folding namespace and the
// host filesystem itself. Windows therefore runs the real case-insensitive
// self-skip path without a platform skip; Linux also covers distinct spellings.
func TestStagedSubtitleCaseSpelling(t *testing.T) {
	for _, folded := range []bool{false, true} {
		for _, language := range []string{"eng", "en"} {
			for _, extension := range []string{".srt", ".TTML"} {
				for _, outcome := range []string{"vacant", "late occupant", "rollback", "resident"} {
					name := "native"
					if folded {
						name = "case-folded"
					}
					t.Run(name+"/"+language+extension+"/"+outcome, func(t *testing.T) {
						env := setupCopyIntentE2E(t, "case-subtitle")
						incoming := filepath.Dir(env.source)
						for _, path := range []string{env.source, env.subtitle, env.multipart, env.unrelated} {
							require.NoError(t, env.fs.Remove(path))
						}
						fs := env.fs
						ext := extension
						if folded {
							fs = &stagedCaseFoldFS{Fs: fs, root: filepath.Dir(incoming)}
							ext = strings.ToLower(extension)
						}
						source := filepath.Join(incoming, "abc-123.mp4")
						subtitle := filepath.Join(incoming, "abc-123."+language+ext)
						require.NoError(t, afero.WriteFile(fs, source, []byte("video"), 0644))
						require.NoError(t, afero.WriteFile(fs, subtitle, []byte("subtitle"), 0644))
						env.movie.ID = "ABC-123"
						env.match = models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4", MovieID: env.movie.ID}
						env.fs, env.orch.fs = fs, fs
						env.orch.revertLog = NewDBRevertLog(env.repo, NewRevertLogConfig(true, nil), env.jobID, fs, nil, nil)
						m, err := matcher.NewMatcher(&matcher.Config{})
						require.NoError(t, err)
						mode := operationmode.OperationModeInPlace
						finalDir := filepath.Join(filepath.Dir(incoming), "renamed")
						if outcome == "resident" {
							mode = operationmode.OperationModeInPlaceNoRenameFolder
							finalDir = incoming
						}
						target := filepath.Join(finalDir, "ABC-123.eng"+ext)
						org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "renamed", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{strings.ToLower(ext)}, OperationMode: mode}, template.NewEngine(), m)
						env.orch.organizer = org
						foreign := artifactSourceIdentity{}
						if outcome == "late occupant" {
							env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: org, preExecute: func(*organizer.OrganizePlan) {
								require.NoError(t, fs.MkdirAll(finalDir, 0755))
								require.NoError(t, afero.WriteFile(fs, target, []byte("foreign subtitle"), 0644))
								info, e := lstatArtifactSource(fs, target)
								require.NoError(t, e)
								foreign = captureArtifactSourceIdentity(fs, target, info)
								require.True(t, foreign.hasDevIno)
							}}
						}
						identities := map[string]artifactSourceIdentity{}
						for _, path := range []string{source, subtitle} {
							info, e := lstatArtifactSource(fs, path)
							require.NoError(t, e)
							identities[path] = captureArtifactSourceIdentity(fs, path, info)
							require.True(t, identities[path].hasDevIno)
						}
						resident := false
						if outcome == "resident" {
							if info, e := lstatArtifactSource(fs, target); e == nil {
								resident = identities[subtitle].matches(fs, target, info)
							}
						}
						cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), mode, false, false, organizer.LinkModeNone, false, false)
						fence := postPublishFence{movie: &env.movie}
						if outcome == "rollback" {
							fence.err = os.ErrPermission
						}
						cmd.PublicationFence = fence
						cmd.Organize.ForceUpdate = false
						result, err := env.orch.Execute(t.Context(), cmd)
						if outcome == "rollback" {
							require.ErrorIs(t, err, os.ErrPermission)
							exists, e := afero.Exists(fs, target)
							require.NoError(t, e)
							require.False(t, exists)
						} else {
							require.NoError(t, err)
							require.Equal(t, finalDir, filepath.Dir(result.OrganizeResult.NewPath))
							require.Len(t, result.OrganizeResult.Subtitles, 1)
							sr := result.OrganizeResult.Subtitles[0]
							require.Equal(t, subtitle, sr.OriginalPath)
							require.Equal(t, target, sr.NewPath)
							// A resident canonical subtitle aliases the target on case-insensitive
							// hosts; a language-normalized source still needs an independent copy.
							wantCopied := outcome != "late occupant" && !resident
							require.Equal(t, wantCopied, sr.Copied)
							require.Equal(t, !wantCopied, sr.Skipped)
							data, e := afero.ReadFile(fs, target)
							require.NoError(t, e)
							want := "subtitle"
							if outcome == "late occupant" {
								want = "foreign subtitle"
							}
							require.Equal(t, want, string(data))
							ledger := p3Ledger(t, env.repo, result.OperationID)
							if !wantCopied {
								require.NotContains(t, ledger.Delete, target)
								for _, pin := range ledger.PlannedDeletes {
									require.NotEqual(t, target, pin.Path)
								}
							}
							_, err = history.NewReverter(fs, env.repo).RevertBatch(t.Context(), env.jobID)
							require.NoError(t, err)
							if wantCopied {
								exists, e := afero.Exists(fs, target)
								require.NoError(t, e)
								require.False(t, exists)
							}
							if outcome == "late occupant" {
								info, e := lstatArtifactSource(fs, target)
								require.NoError(t, e)
								require.True(t, foreign.matches(fs, target, info))
							}
						}
						for path, id := range identities {
							info, e := lstatArtifactSource(fs, path)
							require.NoError(t, e)
							require.True(t, id.matches(fs, path, info), "source identity changed: %s", path)
						}
						pr260AssertStageGone(t, fs, filepath.Dir(incoming))
						pr260AssertStageGone(t, fs, incoming)
					})
				}
			}
		}
	}
}

func TestStagedSubtitleOutputCaseExclusion(t *testing.T) {
	s := &artifactStage{stagedSubtitleOutputs: map[string]int{filepath.Join("stage", "ABC-123.eng.srt"): 0}}
	require.True(t, s.isStagedSubtitleOutput(filepath.Join("stage", "abc-123.eng.srt")))
	require.False(t, s.isStagedSubtitleOutput(filepath.Join("stage", "different.eng.srt")))
}

type stagedSubtitleTestLog struct {
	noOpRevertLog
	recordErr, sealErr error
	entries            []models.DeleteEntry
	sealed             bool
}

func (l *stagedSubtitleTestLog) RecordDeleteIntent(_ context.Context, _ OperationID, entries []models.DeleteEntry) error {
	l.entries = append(l.entries, entries...)
	return l.recordErr
}
func (l *stagedSubtitleTestLog) FinalizeDeleteIntentCopyDigest(_ context.Context, _ OperationID, _ string, digest string) error {
	l.sealed = true
	return l.sealErr
}

func newStagedSubtitleFaultFS(base afero.Fs, lstatPath string, lstatErr, mkdirErr error) afero.Fs {
	return &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			onMkdirAll: func(path string, mode os.FileMode) error {
				if mkdirErr != nil {
					return mkdirErr
				}
				return base.MkdirAll(path, mode)
			},
		},
		onLstat: func(path string) (os.FileInfo, bool, error) {
			if path == lstatPath {
				return nil, true, lstatErr
			}
			if fs, ok := base.(afero.Lstater); ok {
				return fs.LstatIfPossible(path)
			}
			info, err := base.Stat(path)
			return info, false, err
		},
	}
}

func stagedSubtitleFixture(t *testing.T) (*artifactStage, *applyOrchImpl, *organizer.OrganizeResult, *stagedSubtitleTestLog, string, string) {
	t.Helper()
	fs := afero.NewOsFs()
	root := t.TempDir()
	stageDir := filepath.Join(root, "stage")
	targetDir := filepath.Join(root, "out")
	require.NoError(t, fs.MkdirAll(stageDir, 0755))
	source := filepath.Join(stageDir, "movie.eng.srt")
	target := filepath.Join(targetDir, "movie.eng.srt")
	require.NoError(t, afero.WriteFile(fs, source, []byte("subtitle"), 0640))
	batch, err := downloader.NewReplacementBatch(fs, "1", nil)
	require.NoError(t, err)
	stage := &artifactStage{fs: fs, root: stageDir, finalRoot: targetDir, inPlace: true, publishBatch: batch, stagedSubtitleOutputs: map[string]int{source: 0}, stagedSubtitleResults: []organizer.SubtitleResult{{SubtitleMove: models.SubtitleMove{OriginalPath: filepath.Join(root, "original.en.srt"), NewPath: target}, Skipped: true}}}
	log := &stagedSubtitleTestLog{}
	orch := &applyOrchImpl{fs: fs, revertLog: log}
	t.Cleanup(func() { _ = batch.Rollback(context.Background()) })
	return stage, orch, &organizer.OrganizeResult{}, log, source, target
}

func TestStagedSubtitlePublisherBoundaries(t *testing.T) {
	failure := errors.New("injected subtitle failure")
	for _, name := range []string{"success", "no recorder", "occupied", "target stat", "source stat", "source directory", "mkdir", "arm failure", "arm occupied", "partial digest", "source drift", "record intent", "copy collision", "copy error", "copy completed", "copy source proof", "observe failure", "observe successor", "confirm failure", "confirm successor", "confirm absent", "bind absent then successor", "seal failure"} {
		t.Run(name, func(t *testing.T) {
			s, o, result, log, source, target := stagedSubtitleFixture(t)
			oldCopy, oldPartial, oldBefore, oldConfirm, oldObserve := stagedSubtitleCopy, stagedSubtitlePartialDigest, stagedSubtitleBeforePublish, stagedSubtitleConfirmPublish, stagedSubtitleBindPublish
			t.Cleanup(func() {
				stagedSubtitleCopy = oldCopy
				stagedSubtitlePartialDigest = oldPartial
				stagedSubtitleBeforePublish = oldBefore
				stagedSubtitleConfirmPublish = oldConfirm
				stagedSubtitleBindPublish = oldObserve
			})
			wantErr := true
			wantInstalled := false
			switch name {
			case "success":
				wantErr = false
				wantInstalled = true
			case "no recorder":
				o.revertLog = nil
				wantErr = false
				wantInstalled = true
			case "occupied":
				require.NoError(t, s.fs.MkdirAll(filepath.Dir(target), 0755))
				require.NoError(t, afero.WriteFile(s.fs, target, []byte("foreign"), 0644))
				wantErr = false
			case "target stat":
				s.fs = newStagedSubtitleFaultFS(s.fs, target, failure, nil)
			case "source stat":
				s.fs = newStagedSubtitleFaultFS(s.fs, source, failure, nil)
			case "source directory":
				require.NoError(t, s.fs.Remove(source))
				require.NoError(t, s.fs.Mkdir(source, 0755))
			case "mkdir":
				s.fs = newStagedSubtitleFaultFS(s.fs, "", nil, failure)
			case "arm failure":
				stagedSubtitleBeforePublish = func(*downloader.ReplacementBatch, context.Context, string, bool) (bool, error) { return false, failure }
			case "arm occupied":
				stagedSubtitleBeforePublish = func(_ *downloader.ReplacementBatch, _ context.Context, path string, replace bool) (bool, error) {
					require.False(t, replace)
					require.NoError(t, afero.WriteFile(s.fs, path, []byte("foreign"), 0644))
					return false, failure
				}
				wantErr = false
			case "partial digest":
				stagedSubtitlePartialDigest = func(afero.Fs, string) (os.FileInfo, string, error) { return nil, "", failure }
			case "source drift":
				stagedSubtitlePartialDigest = func(fs afero.Fs, path string) (os.FileInfo, string, error) {
					require.NoError(t, afero.WriteFile(fs, path, []byte("drifted subtitle content"), 0644))
					return oldPartial(fs, path)
				}
			case "record intent":
				log.recordErr = failure
			case "copy collision":
				stagedSubtitleCopy = func(fs afero.Fs, src, dst string, proof fsutil.VerifiedSourceProof, mode os.FileMode) (string, *fsutil.BoundInstallIdentity, error) {
					require.NoError(t, afero.WriteFile(fs, dst, []byte("foreign"), 0644))
					return oldCopy(fs, src, dst, proof, mode)
				}
				wantErr = false
			case "copy error":
				stagedSubtitleCopy = func(afero.Fs, string, string, fsutil.VerifiedSourceProof, os.FileMode) (string, *fsutil.BoundInstallIdentity, error) {
					return "", nil, failure
				}
			case "copy completed":
				stagedSubtitleCopy = func(fs afero.Fs, src, dst string, proof fsutil.VerifiedSourceProof, mode os.FileMode) (string, *fsutil.BoundInstallIdentity, error) {
					digest, id, err := oldCopy(fs, src, dst, proof, mode)
					require.NoError(t, err)
					return digest, id, fsutil.ErrPublishCompleted
				}
			case "copy source proof":
				stagedSubtitleCopy = func(fs afero.Fs, src, dst string, proof fsutil.VerifiedSourceProof, mode os.FileMode) (string, *fsutil.BoundInstallIdentity, error) {
					require.NoError(t, afero.WriteFile(fs, src, []byte("drifted source"), 0644))
					info, err := fs.Stat(src)
					require.NoError(t, err)
					return "", nil, proof(src, info)
				}
			case "observe failure":
				stagedSubtitleBindPublish = func(*downloader.ReplacementBatch, string, *fsutil.BoundInstallIdentity) error { return failure }
			case "observe successor":
				stagedSubtitleCopy = func(fs afero.Fs, src, dst string, proof fsutil.VerifiedSourceProof, mode os.FileMode) (string, *fsutil.BoundInstallIdentity, error) {
					digest, id, err := oldCopy(fs, src, dst, proof, mode)
					require.NoError(t, err)
					require.NoError(t, fs.Rename(dst, dst+".ours"))
					require.NoError(t, afero.WriteFile(fs, dst, []byte("subtitle"), 0644))
					return digest, id, nil
				}
				wantErr = false
			case "confirm failure":
				stagedSubtitleConfirmPublish = func(*downloader.ReplacementBatch, context.Context, string) error { return failure }
			case "confirm successor":
				stagedSubtitleConfirmPublish = func(batch *downloader.ReplacementBatch, ctx context.Context, path string) error {
					require.NoError(t, oldConfirm(batch, ctx, path))
					require.NoError(t, s.fs.Rename(path, path+".ours"))
					require.NoError(t, afero.WriteFile(s.fs, path, []byte("subtitle"), 0644))
					return nil
				}
			case "confirm absent":
				stagedSubtitleConfirmPublish = func(batch *downloader.ReplacementBatch, ctx context.Context, path string) error {
					require.NoError(t, oldConfirm(batch, ctx, path))
					require.NoError(t, s.fs.Remove(path))
					return nil
				}
			case "bind absent then successor":
				stagedSubtitleBindPublish = func(batch *downloader.ReplacementBatch, path string, installed *fsutil.BoundInstallIdentity) error {
					require.NoError(t, s.fs.Rename(path, path+".ours"))
					bindErr := oldObserve(batch, path, installed)
					require.Error(t, bindErr)
					require.NoError(t, afero.WriteFile(s.fs, path, []byte("subtitle"), 0644))
					return bindErr
				}
			case "seal failure":
				log.sealErr = failure
			}
			err := s.publishStagedSubtitles(context.Background(), o, "1", result)
			if wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Equal(t, wantInstalled, result.Subtitles[0].Copied)
				require.Equal(t, !wantInstalled, result.Subtitles[0].Skipped)
			}
			require.False(t, result.Subtitles[0].Moved)
			if wantInstalled {
				got, e := afero.ReadFile(s.fs, target)
				require.NoError(t, e)
				require.Equal(t, "subtitle", string(got))
				require.NotNil(t, result.Subtitles[0].InstalledIdentity)
			}
			if name == "copy completed" {
				require.NoError(t, s.publishBatch.Rollback(context.Background()))
				require.NoFileExists(t, target)
				require.FileExists(t, source)
			}
			if name == "confirm successor" || name == "bind absent then successor" {
				require.False(t, log.sealed)
				rollbackErr := s.publishBatch.Rollback(context.Background())
				if name == "confirm successor" {
					require.Error(t, rollbackErr)
				} else {
					require.NoError(t, rollbackErr)
				}
				got, e := afero.ReadFile(s.fs, target)
				require.NoError(t, e)
				require.Equal(t, "subtitle", string(got))
			}
			if name == "observe successor" {
				require.True(t, result.Subtitles[0].SuccessorRefused)
				require.False(t, log.sealed)
				require.NoError(t, s.publishBatch.Rollback(context.Background()))
				got, e := afero.ReadFile(s.fs, target)
				require.NoError(t, e)
				require.Equal(t, "subtitle", string(got))
			}
			if name == "occupied" || name == "arm occupied" || name == "copy collision" {
				got, e := afero.ReadFile(s.fs, target)
				require.NoError(t, e)
				require.Equal(t, "foreign", string(got))
				require.False(t, log.sealed)
			}
			if len(log.entries) > 0 {
				require.Empty(t, log.entries[0].SHA256)
				require.NotEmpty(t, log.entries[0].CopyPartialSHA256)
			}
		})
	}
	s, o, result, _, _, _ := stagedSubtitleFixture(t)
	s.publishBatch = nil
	require.Error(t, s.publishStagedSubtitles(context.Background(), o, "1", result))
	s.stagedSubtitleOutputs = nil
	require.NoError(t, s.publishStagedSubtitles(context.Background(), o, "1", nil))
}

func TestCollectStagedSubtitleOutputs(t *testing.T) {
	s, _, _, _, source, target := stagedSubtitleFixture(t)
	original := filepath.Join(filepath.Dir(s.root), "original.en.srt")
	input := filepath.Join(s.root, "original.en.srt")
	s.siblings = []artifactSibling{{sourcePath: original, stagedPath: input, subtitle: true}}
	result := &organizer.OrganizeResult{Subtitles: []organizer.SubtitleResult{{SubtitleMove: models.SubtitleMove{OriginalPath: input, NewPath: source, Copied: true}}, {Skipped: true}}}
	require.NoError(t, s.collectStagedSubtitleOutputs(result))
	require.Equal(t, original, s.stagedSubtitleResults[0].OriginalPath)
	require.Equal(t, target, s.stagedSubtitleResults[0].NewPath)
	require.True(t, s.isStagedSubtitleOutput(source))
	require.False(t, s.stagedSubtitleResults[0].Copied)
	result.Subtitles[0].NewPath = filepath.Join(filepath.Dir(s.root), "outside.srt")
	require.ErrorContains(t, s.collectStagedSubtitleOutputs(result), "escapes staging")
	result.Subtitles[0].NewPath = source
	result.Subtitles[0].OriginalPath = "unknown"
	require.ErrorContains(t, s.collectStagedSubtitleOutputs(result), "no admitted source")
	s.videoDeferred = true
	require.NoError(t, s.collectStagedSubtitleOutputs(result))
	s.videoDeferred = false
	s.inPlace = false
	require.NoError(t, s.collectStagedSubtitleOutputs(result))
	s.inPlace = true
	require.NoError(t, s.collectStagedSubtitleOutputs(nil))
}

func TestStagedSubtitleCanonicalOccupantPreserved(t *testing.T) {
	for _, kind := range []string{"file", "dangling symlink", "late file", "vacant"} {
		t.Run(kind, func(t *testing.T) {
			env := setupCopyIntentE2E(t, "canonical-"+kind)
			old := env.subtitle
			env.subtitle = old[:len(old)-len(".srt")] + ".en.srt"
			require.NoError(t, os.Rename(old, env.subtitle))
			incoming := filepath.Dir(env.source)
			target := filepath.Join(incoming, env.movie.ID+".eng.srt")
			org := organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: "movie", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)
			env.orch.organizer = org
			plant := func() { require.NoError(t, os.WriteFile(target, []byte("foreign subtitle"), 0644)) }
			switch kind {
			case "file":
				plant()
			case "dangling symlink":
				if !pr260LinkSupported(t, organizer.LinkModeSoft, env.source) {
					return
				}
				require.NoError(t, os.Symlink(filepath.Join(incoming, "missing"), target))
			case "late file":
				env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: org, preExecute: func(*organizer.OrganizePlan) { plant() }}
			}
			cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlaceNoRenameFolder, false, false, organizer.LinkModeNone, false, false)
			cmd.Organize.ForceUpdate = false
			result, err := env.orch.Execute(t.Context(), cmd)
			require.NoError(t, err)
			require.Len(t, result.OrganizeResult.Subtitles, 1)
			sr := result.OrganizeResult.Subtitles[0]
			require.Equal(t, env.subtitle, sr.OriginalPath)
			require.Equal(t, target, sr.NewPath)
			require.Equal(t, kind == "vacant", sr.Copied)
			require.Equal(t, kind != "vacant", sr.Skipped)
			require.FileExists(t, env.source)
			require.FileExists(t, env.subtitle)
			if kind != "dangling symlink" {
				got, e := os.ReadFile(target)
				require.NoError(t, e)
				if kind == "vacant" {
					require.Equal(t, "subtitle", string(got))
				} else {
					require.Equal(t, "foreign subtitle", string(got))
				}
			}
			ledger := p3Ledger(t, env.repo, result.OperationID)
			if kind != "vacant" {
				require.NotContains(t, ledger.Delete, target)
				for _, pending := range ledger.PlannedDeletes {
					require.NotEqual(t, target, pending.Path)
				}
			}
			reverter := history.NewReverter(env.fs, env.repo)
			_, err = reverter.RevertBatch(context.Background(), env.jobID)
			require.NoError(t, err)
			if kind == "vacant" {
				require.NoFileExists(t, target)
			} else {
				_, e := os.Lstat(target)
				require.NoError(t, e)
			}
		})
	}
}

type escapingStagedSubtitleOrganizer struct {
	*organizer.Organizer
	outside string
}

func (o *escapingStagedSubtitleOrganizer) Organize(ctx context.Context, cmd organizer.OrganizeCmd) (*organizer.OrganizeResult, error) {
	result, err := o.Organizer.Organize(ctx, cmd)
	if err == nil && len(result.Subtitles) > 0 {
		result.Subtitles[0].NewPath = o.outside
	}
	return result, err
}

func TestStagedSubtitleFailureLeavesOriginals(t *testing.T) {
	for _, escape := range []bool{false, true} {
		name := "publish failure"
		if escape {
			name = "escaped staging output"
		}
		t.Run(name, func(t *testing.T) {
			env := setupCopyIntentE2E(t, "canonical-failure-"+name)
			old := env.subtitle
			env.subtitle = old[:len(old)-len(".srt")] + ".en.srt"
			require.NoError(t, os.Rename(old, env.subtitle))
			incoming := filepath.Dir(env.source)
			target := filepath.Join(incoming, env.movie.ID+".eng.srt")
			org := organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: "movie", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)
			env.orch.organizer = org
			if escape {
				env.orch.organizer = &escapingStagedSubtitleOrganizer{Organizer: org, outside: filepath.Join(filepath.Dir(incoming), "outside.srt")}
			} else {
				oldCopy := stagedSubtitleCopy
				t.Cleanup(func() { stagedSubtitleCopy = oldCopy })
				stagedSubtitleCopy = func(afero.Fs, string, string, fsutil.VerifiedSourceProof, os.FileMode) (string, *fsutil.BoundInstallIdentity, error) {
					return "", nil, os.ErrPermission
				}
			}
			cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlaceNoRenameFolder, false, false, organizer.LinkModeNone, false, false)
			cmd.Organize.ForceUpdate = false
			_, err := env.orch.Execute(t.Context(), cmd)
			require.Error(t, err)
			if escape {
				require.ErrorContains(t, err, "escapes staging")
			} else {
				require.ErrorIs(t, err, os.ErrPermission)
			}
			pr260AssertRetained(t, env.fs, env.source, env.subtitle, env.multipart, env.unrelated)
			require.NoFileExists(t, target)
			require.NoFileExists(t, filepath.Join(incoming, env.movie.ID+".mp4"))
			_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
			require.NoError(t, err)
			pr260AssertRetained(t, env.fs, env.source, env.subtitle, env.multipart, env.unrelated)
		})
	}
}

func TestStagedSubtitleIdenticalForeignRaceSurvivesUndo(t *testing.T) {
	for _, afterCopy := range []bool{false, true} {
		name := "after arm"
		if afterCopy {
			name = "after copy"
		}
		t.Run(name, func(t *testing.T) {
			env := setupCopyIntentE2E(t, "canonical-race-"+name)
			old := env.subtitle
			env.subtitle = old[:len(old)-len(".srt")] + ".en.srt"
			require.NoError(t, os.Rename(old, env.subtitle))
			incoming := filepath.Dir(env.source)
			target := filepath.Join(incoming, env.movie.ID+".eng.srt")
			env.orch.organizer = organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: "movie", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)
			var foreign artifactSourceIdentity
			plant := func(fs afero.Fs, path string) {
				require.NoError(t, afero.WriteFile(fs, path, []byte("subtitle"), 0644))
				info, err := fs.Stat(path)
				require.NoError(t, err)
				foreign = captureArtifactSourceIdentity(fs, path, info)
				require.True(t, foreign.hasDevIno, "foreign object identity must be pinned eagerly, including Windows")
			}
			oldCopy := stagedSubtitleCopy
			t.Cleanup(func() { stagedSubtitleCopy = oldCopy })
			stagedSubtitleCopy = func(fs afero.Fs, source, dest string, proof fsutil.VerifiedSourceProof, mode os.FileMode) (string, *fsutil.BoundInstallIdentity, error) {
				if afterCopy {
					digest, id, err := oldCopy(fs, source, dest, proof, mode)
					require.NoError(t, err)
					require.NoError(t, fs.Rename(dest, dest+".previous"))
					plant(fs, dest)
					return digest, id, nil
				}
				plant(fs, dest)
				return oldCopy(fs, source, dest, proof, mode)
			}
			cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlaceNoRenameFolder, false, false, organizer.LinkModeNone, false, false)
			cmd.Organize.ForceUpdate = false
			result, err := env.orch.Execute(t.Context(), cmd)
			require.NoError(t, err)
			require.Len(t, result.OrganizeResult.Subtitles, 1)
			require.True(t, result.OrganizeResult.Subtitles[0].Skipped)
			require.False(t, result.OrganizeResult.Subtitles[0].Copied)
			info, err := env.fs.Stat(target)
			require.NoError(t, err)
			require.True(t, foreign.matches(env.fs, target, info), "apply must retain the exact foreign object")
			ledger := p3Ledger(t, env.repo, result.OperationID)
			require.NotContains(t, ledger.Delete, target)
			found := false
			for _, pin := range ledger.PlannedDeletes {
				if pin.Path == target {
					found = true
					require.Empty(t, pin.SHA256)
					require.NotEmpty(t, pin.CopyPartialSHA256)
				}
			}
			require.True(t, found, "the raced copy has only an unsealed, non-deleting intent")
			_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
			require.NoError(t, err)
			got, err := os.ReadFile(target)
			require.NoError(t, err)
			require.Equal(t, "subtitle", string(got), "same-byte foreign inode is never owned by the failed copy")
			info, err = env.fs.Stat(target)
			require.NoError(t, err)
			require.True(t, foreign.matches(env.fs, target, info), "Undo must retain the exact foreign object")
			pr260AssertRetained(t, env.fs, env.source, env.subtitle, env.multipart, env.unrelated)
		})
	}
}

func TestCollectStagedSubtitleInputsExhaustive(t *testing.T) {
	for _, outcome := range []string{"self skip", "different source skip", "error", "missing result"} {
		t.Run(outcome, func(t *testing.T) {
			s, o, _, _, source, target := stagedSubtitleFixture(t)
			original := filepath.Join(filepath.Dir(s.root), "movie.eng.srt")
			s.siblings = []artifactSibling{{sourcePath: original, stagedPath: source, subtitle: true}, {stagedPath: filepath.Join(s.root, "video.mp4")}, {subtitle: true}}
			sr := organizer.SubtitleResult{SubtitleMove: models.SubtitleMove{OriginalPath: source, NewPath: source}, Skipped: true}
			switch outcome {
			case "different source skip":
				sr.NewPath = filepath.Join(s.root, "other.eng.srt")
			case "error":
				sr.Skipped = false
				sr.Error = os.ErrPermission
			}
			result := &organizer.OrganizeResult{Subtitles: []organizer.SubtitleResult{sr}}
			if outcome == "missing result" {
				result.Subtitles = nil
			}
			require.NoError(t, s.collectStagedSubtitleOutputs(result))
			require.True(t, s.excludedStagedSubtitleInputs[source])
			require.Len(t, s.excludedStagedSubtitleInputs, 1)
			require.Equal(t, outcome == "self skip", s.isStagedSubtitleOutput(source))
			final := &organizer.OrganizeResult{}
			require.NoError(t, s.publishStagedSubtitles(t.Context(), o, "1", final))
			if outcome != "missing result" {
				require.Equal(t, original, final.Subtitles[0].OriginalPath)
				require.Equal(t, outcome == "self skip", final.Subtitles[0].Copied)
			}
			if outcome == "self skip" {
				require.Equal(t, target, final.Subtitles[0].NewPath)
				require.FileExists(t, target)
			} else {
				require.NoFileExists(t, target)
			}
		})
	}
}

func TestStagedSubtitleSelfPathFinalOwnership(t *testing.T) {
	for _, extension := range []string{".srt", ".SRT", ".ttml"} {
		for _, kind := range []string{"vacant", "late occupant", "resident"} {
			t.Run(extension+"/"+kind, func(t *testing.T) {
				env := setupCopyIntentE2E(t, "self-subtitle")
				incoming := filepath.Dir(env.source)
				require.NoError(t, os.Remove(env.multipart))
				require.NoError(t, os.Remove(env.unrelated))
				newSource := filepath.Join(incoming, env.movie.ID+".mp4")
				require.NoError(t, os.Rename(env.source, newSource))
				env.source, env.match.Path, env.match.Name = newSource, newSource, filepath.Base(newSource)
				newSub := filepath.Join(incoming, env.movie.ID+".eng"+extension)
				require.NoError(t, os.Rename(env.subtitle, newSub))
				env.subtitle = newSub
				mode := operationmode.OperationModeInPlace
				finalDir := filepath.Join(filepath.Dir(incoming), "renamed")
				if kind == "resident" {
					mode, finalDir = operationmode.OperationModeInPlaceNoRenameFolder, incoming
				}
				target := filepath.Join(finalDir, env.movie.ID+".eng"+extension)
				m, err := matcher.NewMatcher(&matcher.Config{})
				require.NoError(t, err)
				org := organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: "renamed", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{strings.ToLower(extension)}, OperationMode: mode}, template.NewEngine(), m)
				env.orch.organizer = org
				fired := false
				if kind == "late occupant" {
					env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: org, preExecute: func(*organizer.OrganizePlan) {
						fired = true
						require.NoError(t, os.MkdirAll(finalDir, 0755))
						require.NoError(t, os.WriteFile(target, []byte("foreign subtitle"), 0644))
					}}
				}
				cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), mode, false, false, organizer.LinkModeNone, false, false)
				cmd.Organize.ForceUpdate = false
				result, err := env.orch.Execute(t.Context(), cmd)
				require.NoError(t, err)
				require.Equal(t, finalDir, filepath.Dir(result.OrganizeResult.NewPath))
				require.Equal(t, kind == "late occupant", fired)
				require.Len(t, result.OrganizeResult.Subtitles, 1)
				sr := result.OrganizeResult.Subtitles[0]
				require.Equal(t, env.subtitle, sr.OriginalPath)
				require.Equal(t, target, sr.NewPath)
				require.Equal(t, kind == "vacant", sr.Copied)
				require.Equal(t, kind != "vacant", sr.Skipped)
				want := "subtitle"
				if kind == "late occupant" {
					want = "foreign subtitle"
				}
				got, err := os.ReadFile(target)
				require.NoError(t, err)
				require.Equal(t, want, string(got))
				ledger := p3Ledger(t, env.repo, result.OperationID)
				if kind != "vacant" {
					require.NotContains(t, ledger.Delete, target)
					for _, pin := range ledger.PlannedDeletes {
						require.NotEqual(t, target, pin.Path)
					}
				}
				_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
				require.NoError(t, err)
				require.FileExists(t, env.source)
				require.FileExists(t, env.subtitle)
				if kind == "vacant" {
					require.NoFileExists(t, target)
				} else {
					got, err = os.ReadFile(target)
					require.NoError(t, err)
					require.Equal(t, want, string(got))
				}
			})
		}
	}
}

func newStagedSubtitleInputOpenFailureFS(base afero.Fs, directory bool) (afero.Fs, *bool) {
	fired := false
	return &hookFS{
		Fs: base,
		onOpen: func(path string) (afero.File, error) {
			if !fired && strings.Contains(path, artifactStageDirPrefix) && ((directory && strings.HasPrefix(filepath.Base(path), artifactStageDirPrefix)) || (!directory && strings.HasSuffix(path, ".en.srt"))) {
				fired = true
				return nil, os.ErrPermission
			}
			return base.Open(path)
		},
	}, &fired
}

func TestStagedSubtitleErrorCannotPublishFallback(t *testing.T) {
	env := setupCopyIntentE2E(t, "input-error")
	old := env.subtitle
	env.subtitle = strings.TrimSuffix(old, ".srt") + ".en.srt"
	require.NoError(t, os.Rename(old, env.subtitle))
	incoming := filepath.Dir(env.source)
	fallback := filepath.Join(incoming, env.movie.ID+".en.srt")
	require.NoError(t, os.WriteFile(fallback, []byte("foreign alternate"), 0644))
	fs, fired := newStagedSubtitleInputOpenFailureFS(env.fs, false)
	env.orch.fs = fs
	env.orch.organizer = organizer.NewOrganizer(fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)
	cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlaceNoRenameFolder, false, false, organizer.LinkModeNone, false, false)
	cmd.Organize.ForceUpdate = false
	result, err := env.orch.Execute(t.Context(), cmd)
	require.NoError(t, err)
	require.True(t, *fired)
	require.Len(t, result.OrganizeResult.Subtitles, 1)
	sr := result.OrganizeResult.Subtitles[0]
	require.ErrorIs(t, sr.Error, os.ErrPermission)
	require.False(t, sr.Copied)
	require.Equal(t, env.subtitle, sr.OriginalPath)
	require.Equal(t, filepath.Join(incoming, env.movie.ID+".eng.srt"), sr.NewPath)
	_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
	require.NoError(t, err)
	got, err := os.ReadFile(fallback)
	require.NoError(t, err)
	require.Equal(t, "foreign alternate", string(got))
	pr260AssertRetained(t, env.fs, env.source, env.subtitle, env.multipart, env.unrelated)
}

func TestStagedSubtitleCannotRetryIntoGenericTree(t *testing.T) {
	for _, directory := range []bool{false, true} {
		name := "file error"
		if directory {
			name = "omitted seats"
		}
		t.Run(name, func(t *testing.T) {
			env := setupCopyIntentE2E(t, "canonical-input-error")
			incoming := filepath.Dir(env.source)
			source := filepath.Join(incoming, env.movie.ID+".mp4")
			require.NoError(t, os.Rename(env.source, source))
			env.source, env.match.Path, env.match.Name = source, source, filepath.Base(source)
			subtitle := filepath.Join(incoming, env.movie.ID+".en.srt")
			require.NoError(t, os.Rename(env.subtitle, subtitle))
			env.subtitle = subtitle
			target := filepath.Join(incoming, env.movie.ID+".eng.srt")
			fs, openFired := newStagedSubtitleInputOpenFailureFS(env.fs, directory)
			env.orch.fs = fs
			org := organizer.NewOrganizer(fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)
			fired := false
			env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: org, preExecute: func(*organizer.OrganizePlan) {
				fired = true
				require.NoError(t, os.WriteFile(target, []byte("foreign canonical"), 0644))
			}}
			cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlaceNoRenameFolder, false, false, organizer.LinkModeNone, false, false)
			cmd.Organize.ForceUpdate = false
			result, err := env.orch.Execute(t.Context(), cmd)
			require.NoError(t, err)
			require.True(t, *openFired && fired)
			got, err := os.ReadFile(target)
			require.NoError(t, err)
			require.Equal(t, "foreign canonical", string(got))
			if directory {
				require.Empty(t, result.OrganizeResult.Subtitles, "a second probe must not introduce staged-only planned results")
			} else {
				require.Len(t, result.OrganizeResult.Subtitles, 1)
				require.ErrorIs(t, result.OrganizeResult.Subtitles[0].Error, os.ErrPermission)
				require.False(t, result.OrganizeResult.Subtitles[0].Copied)
			}
			_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
			require.NoError(t, err)
			got, err = os.ReadFile(target)
			require.NoError(t, err)
			require.Equal(t, "foreign canonical", string(got))
			pr260AssertRetained(t, env.fs, env.source, env.subtitle, env.multipart, env.unrelated)
		})
	}
}

func TestStagedVideoPrimaryResidentHardlinkAlias(t *testing.T) {
	env := setupCopyIntentE2E(t, "resident-hardlink-alias")
	incoming := filepath.Dir(env.source)
	target := filepath.Join(incoming, env.movie.ID+".mp4")
	require.NoError(t, os.Link(env.source, target))
	info, e := os.Lstat(env.source)
	require.NoError(t, e)
	pin := captureArtifactSourceIdentity(env.fs, env.source, info)
	require.True(t, pin.hasDevIno)
	env.orch.organizer = organizer.NewOrganizer(env.fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)
	cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlaceNoRenameFolder, false, false, organizer.LinkModeNone, false, false)
	cmd.Organize.ForceUpdate = false
	_, e = env.orch.Execute(t.Context(), cmd)
	require.NoError(t, e)
	assertStagedVideoAliasUnowned(t, env, target)
	for _, path := range []string{env.source, target} {
		current, e := os.Lstat(path)
		require.NoError(t, e)
		require.True(t, pin.matches(env.fs, path, current), "resident hardlink identity preserved at %s", path)
	}
	_, e = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
	require.NoError(t, e)
	for _, path := range []string{env.source, target} {
		current, e := os.Lstat(path)
		require.NoError(t, e)
		require.True(t, pin.matches(env.fs, path, current), "Undo retains resident hardlink at %s", path)
	}
}

func assertStagedVideoAliasUnowned(t *testing.T, env *copyIntentE2EEnv, target string) {
	t.Helper()
	records, err := env.repo.FindByBatchJobID(t.Context(), env.jobID)
	require.NoError(t, err)
	require.Len(t, records, 1)
	ledger, err := models.ParseGeneratedFiles(records[0].GeneratedFiles)
	require.NoError(t, err)
	require.NotContains(t, ledger.Delete, target)
	for _, entry := range ledger.PlannedDeletes {
		require.NotEqual(t, target, entry.Path)
	}
	for _, entry := range ledger.MoveBack {
		require.NotEqual(t, target, entry.NewPath)
	}
	for _, entry := range ledger.Replacements {
		require.NotEqual(t, target, entry.Destination)
	}
}

func TestStagedVideoPrimaryAliasBoundaries(t *testing.T) {
	for _, kind := range []string{"alias", "missing", "lookup failure", "weak identity", "same bytes", "symlink", "changed source", "multipart unmapped", "no lstat capability", "following probe"} {
		t.Run(kind, func(t *testing.T) {
			fs := afero.NewOsFs()
			root := t.TempDir()
			source, target := filepath.Join(root, "source.mp4"), filepath.Join(root, "target.mp4")
			require.NoError(t, os.WriteFile(source, []byte("video"), 0644))
			info, err := os.Lstat(source)
			require.NoError(t, err)
			pin := captureArtifactSourceIdentity(fs, source, info)
			require.True(t, pin.hasDevIno, "native fixture must expose an eager strong identity")
			s := &artifactStage{fs: fs, sourcePath: source, sourceIdentity: pin}
			primary, wantResident, wantErr := true, false, false
			if kind != "missing" && kind != "same bytes" && kind != "symlink" {
				require.NoError(t, os.Link(source, target))
			}
			switch kind {
			case "alias":
				wantResident = true
			case "lookup failure":
				s.fs = &publicationBranchFS{Fs: fs, lstatPath: target}
				wantErr = true
			case "weak identity":
				s.sourceIdentity.hasDevIno = false
			case "same bytes":
				require.NoError(t, os.WriteFile(target, []byte("video"), 0644))
				require.NoError(t, os.Chtimes(target, info.ModTime(), info.ModTime()))
			case "symlink":
				if !pr260LinkSupported(t, organizer.LinkModeSoft, source) {
					return
				}
				require.NoError(t, os.Symlink(source, target))
			case "changed source":
				require.NoError(t, os.Rename(source, source+".old"))
				require.NoError(t, os.WriteFile(source, []byte("video"), 0644))
				require.NoError(t, os.Chtimes(source, info.ModTime(), info.ModTime()))
				wantResident, wantErr = true, true
			case "no lstat capability":
				s.fs = struct{ afero.Fs }{fs}
			case "following probe":
				s.fs = &stagedVideoFollowingFS{Fs: fs}
			case "multipart unmapped":
				primary = false
				s.siblings = []artifactSibling{{sourcePath: source, identity: pin}}
			}
			resident, err := s.stagedVideoResident("unmapped", target, primary)
			require.Equal(t, wantResident, resident)
			if wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestStagedVideoPrimaryAliasPublicationMatrix(t *testing.T) {
	for _, kind := range []string{"late alias", "forced alias", "rejected fence", "same bytes", "symlink", "target substitution", "source substitution"} {
		t.Run(kind, func(t *testing.T) {
			env := setupCopyIntentE2E(t, "primary-alias-matrix")
			incoming := filepath.Dir(env.source)
			target := filepath.Join(incoming, env.movie.ID+".mp4")
			pins := map[string]artifactSourceIdentity{}
			pinPath := func(path string) {
				info, err := os.Lstat(path)
				require.NoError(t, err)
				pin := captureArtifactSourceIdentity(env.fs, path, info)
				require.True(t, pin.hasDevIno)
				pins[path] = pin
			}
			pinPath(env.source)
			if kind == "same bytes" {
				require.NoError(t, os.WriteFile(target, []byte("video"), 0644))
				pinPath(target)
			} else if kind == "symlink" {
				if !pr260LinkSupported(t, organizer.LinkModeSoft, env.source) {
					return
				}
				require.NoError(t, os.Symlink(env.source, target))
			} else if kind != "late alias" {
				require.NoError(t, os.Link(env.source, target))
				pinPath(target)
			}
			org := organizer.NewOrganizer(env.fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)
			env.orch.organizer = org
			if kind == "late alias" || kind == "target substitution" || kind == "source substitution" {
				env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: org, preExecute: func(*organizer.OrganizePlan) {
					if kind == "late alias" {
						require.NoError(t, os.Link(env.source, target))
						pinPath(target)
						return
					}
					path := target
					if kind == "source substitution" {
						path = env.source
					}
					old := pins[path]
					require.NoError(t, os.Rename(path, path+".old"))
					require.NoError(t, os.WriteFile(path, []byte("video"), 0644))
					require.NoError(t, os.Chtimes(path, old.modTime, old.modTime))
					pinPath(path)
				}}
			}
			cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlaceNoRenameFolder, false, false, organizer.LinkModeNone, false, false)
			cmd.Organize.ForceUpdate = kind == "forced alias"
			if kind == "rejected fence" {
				cmd.PublicationFence = postPublishFence{movie: &env.movie, err: os.ErrPermission}
			}
			_, err := env.orch.Execute(t.Context(), cmd)
			if kind == "late alias" || kind == "forced alias" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			assertStagedVideoAliasUnowned(t, env, target)
			checkNames := func() {
				for path, pin := range pins {
					info, err := os.Lstat(path)
					require.NoError(t, err)
					require.True(t, pin.matches(env.fs, path, info), "existing object at %s survives", path)
				}
				if kind == "symlink" {
					link, err := os.Readlink(target)
					require.NoError(t, err)
					require.Equal(t, env.source, link)
				}
			}
			checkNames()
			_, _ = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
			checkNames()
		})
	}
}

func TestStagedVideoPrimaryCaseOnlyAlias(t *testing.T) {
	env := setupCopyIntentE2E(t, "case-only-alias")
	incoming := filepath.Dir(env.source)
	source := filepath.Join(incoming, strings.ToLower(env.movie.ID)+".mp4")
	target := filepath.Join(incoming, env.movie.ID+".mp4")
	require.NotEqual(t, source, target)
	require.NoError(t, os.Rename(env.source, source))
	if _, err := os.Lstat(target); os.IsNotExist(err) {
		t.Skip("native filesystem has case-sensitive names")
	}
	env.source, env.match.Path, env.match.Name = source, source, filepath.Base(source)
	info, err := os.Lstat(source)
	require.NoError(t, err)
	pin := captureArtifactSourceIdentity(env.fs, source, info)
	require.True(t, pin.hasDevIno, "native fixture must expose an eager strong identity")
	s := &artifactStage{fs: env.fs, sourcePath: source, sourceIdentity: pin}
	resident, err := s.stagedVideoResident(source, target, true)
	require.NoError(t, err)
	require.True(t, resident)
	env.orch.organizer = organizer.NewOrganizer(env.fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)
	cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlaceNoRenameFolder, false, false, organizer.LinkModeNone, false, false)
	cmd.Organize.ForceUpdate = false
	_, err = env.orch.Execute(t.Context(), cmd)
	require.NoError(t, err)
	assertStagedVideoAliasUnowned(t, env, target)
	checkNames := func() {
		for _, path := range []string{source, target} {
			info, err := os.Lstat(path)
			require.NoError(t, err)
			require.True(t, pin.matches(env.fs, path, info))
		}
	}
	checkNames()
	_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
	require.NoError(t, err)
	checkNames()
}

func TestStagedVideoMultipartAliasCannotAdoptOtherSource(t *testing.T) {
	env := setupCopyIntentE2E(t, "multipart-wrong-alias")
	incoming := filepath.Dir(env.source)
	ext := filepath.Ext(env.source)
	other := strings.TrimSuffix(env.source, ext) + "-cd3" + ext
	require.NoError(t, os.WriteFile(other, []byte("third part"), 0644))
	target := filepath.Join(incoming, env.movie.ID+"-cd2.mp4")
	require.NoError(t, os.Link(other, target))
	info, e := os.Lstat(other)
	require.NoError(t, e)
	pin := captureArtifactSourceIdentity(env.fs, other, info)
	require.True(t, pin.hasDevIno)
	env.orch.organizer = organizer.NewOrganizer(env.fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)
	cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlaceNoRenameFolder, false, false, organizer.LinkModeNone, false, false)
	cmd.Organize.ForceUpdate = false
	_, e = env.orch.Execute(t.Context(), cmd)
	require.Error(t, e, "part2 cannot silently accept part3's alias as its own resident output")
	for _, p := range []string{env.source, env.multipart, other} {
		require.FileExists(t, p)
	}
	current, e := os.Lstat(target)
	require.NoError(t, e)
	require.True(t, pin.matches(env.fs, target, current))
	assertStagedVideoAliasUnowned(t, env, target)
	_, e = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
	require.NoError(t, e)
	current, e = os.Lstat(target)
	require.NoError(t, e)
	require.True(t, pin.matches(env.fs, target, current))
}

func TestStagedVideoResidentMultipartHardlinkAlias(t *testing.T) {
	env := setupCopyIntentE2E(t, "resident-multipart-alias")
	incoming := filepath.Dir(env.source)
	target := filepath.Join(incoming, env.movie.ID+"-cd2.mp4")
	require.NoError(t, os.Link(env.multipart, target))
	info, e := os.Lstat(env.multipart)
	require.NoError(t, e)
	pin := captureArtifactSourceIdentity(env.fs, env.multipart, info)
	require.True(t, pin.hasDevIno)
	env.orch.organizer = organizer.NewOrganizer(env.fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)
	cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlaceNoRenameFolder, false, false, organizer.LinkModeNone, false, false)
	cmd.Organize.ForceUpdate = false
	_, e = env.orch.Execute(t.Context(), cmd)
	require.NoError(t, e)
	for _, path := range []string{env.multipart, target} {
		current, e := os.Lstat(path)
		require.NoError(t, e)
		require.True(t, pin.matches(env.fs, path, current), "resident hardlink identity preserved at %s", path)
	}
	assertStagedVideoAliasUnowned(t, env, target)
	_, e = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
	require.NoError(t, e)
	for _, path := range []string{env.multipart, target} {
		current, e := os.Lstat(path)
		require.NoError(t, e)
		require.True(t, pin.matches(env.fs, path, current), "Undo retains resident hardlink at %s", path)
	}
}

type stagedVideoTestLog struct {
	noOpRevertLog
	recordErr, sealErr error
	entries            []models.DeleteEntry
	sealed             string
}

func (l *stagedVideoTestLog) RecordDeleteIntent(_ context.Context, _ OperationID, entries []models.DeleteEntry) error {
	l.entries = append(l.entries, entries...)
	return l.recordErr
}

func (l *stagedVideoTestLog) FinalizeDeleteIntentCopyDigest(_ context.Context, _ OperationID, _, digest string) error {
	l.sealed = digest
	return l.sealErr
}

func stagedVideoFixture(t *testing.T) (*artifactStage, *stagedVideoTestLog, string, string) {
	t.Helper()
	fs := afero.NewOsFs()
	root := t.TempDir()
	stageDir, targetDir := filepath.Join(root, "stage"), filepath.Join(root, "out")
	require.NoError(t, fs.MkdirAll(stageDir, 0755))
	require.NoError(t, fs.MkdirAll(targetDir, 0755))
	source, target := filepath.Join(stageDir, "movie.mp4"), filepath.Join(targetDir, "movie.mp4")
	require.NoError(t, afero.WriteFile(fs, source, []byte("video"), 0640))
	log := &stagedVideoTestLog{}
	batch, err := downloader.NewReplacementBatch(fs, "1", log)
	require.NoError(t, err)
	s := &artifactStage{fs: fs, root: stageDir, finalRoot: targetDir, publishBatch: batch, publishCtx: context.Background(), publishVideoLog: log, publishVideoOpID: "1"}
	t.Cleanup(func() { _ = batch.Rollback(context.Background()) })
	return s, log, source, target
}

func TestStagedVideoPublisherBoundaries(t *testing.T) {
	failure := errors.New("injected staged-video failure")
	for _, name := range []string{"success", "no recorder", "no operation", "no batch", "source missing", "source directory", "occupied", "authorized replacement", "arm failure", "partial digest", "pin drift", "intent failure", "digest failure", "move collision", "move failure", "move completed", "move successor", "source proof", "bind failure", "confirm failure", "confirm successor", "confirm vacant", "seal failure"} {
		t.Run(name, func(t *testing.T) {
			s, log, source, target := stagedVideoFixture(t)
			oldMove, oldPartial, oldDigest := stagedVideoMove, stagedVideoPartialDigest, stagedVideoDigest
			oldBefore, oldBind, oldConfirm := stagedVideoBeforePublish, stagedVideoBindPublish, stagedVideoConfirmPublish
			t.Cleanup(func() {
				stagedVideoMove, stagedVideoPartialDigest, stagedVideoDigest = oldMove, oldPartial, oldDigest
				stagedVideoBeforePublish, stagedVideoBindPublish, stagedVideoConfirmPublish = oldBefore, oldBind, oldConfirm
			})
			wantErr, replace := true, false
			switch name {
			case "success":
				wantErr = false
			case "no recorder":
				s.publishVideoLog = nil
				wantErr = false
			case "no operation":
				s.publishVideoOpID = ""
				wantErr = false
			case "no batch":
				s.publishBatch = nil
			case "source missing":
				require.NoError(t, s.fs.Remove(source))
			case "source directory":
				require.NoError(t, s.fs.Remove(source))
				require.NoError(t, s.fs.Mkdir(source, 0755))
			case "occupied", "authorized replacement":
				require.NoError(t, afero.WriteFile(s.fs, target, []byte("foreign"), 0644))
				replace = name == "authorized replacement"
				wantErr = !replace
			case "arm failure":
				stagedVideoBeforePublish = func(*downloader.ReplacementBatch, context.Context, string, bool) (bool, error) { return false, failure }
			case "partial digest":
				stagedVideoPartialDigest = func(afero.Fs, string) (os.FileInfo, string, error) { return nil, "", failure }
			case "pin drift":
				stagedVideoPartialDigest = func(fs afero.Fs, path string) (os.FileInfo, string, error) {
					require.NoError(t, afero.WriteFile(fs, path, []byte("changed staged source"), 0640))
					return oldPartial(fs, path)
				}
			case "intent failure":
				log.recordErr = failure
			case "digest failure":
				stagedVideoDigest = func(afero.Fs, string) (string, error) { return "", failure }
			case "move collision":
				stagedVideoMove = func(fs afero.Fs, src, dst string, proof fsutil.VerifiedSourceProof, mode os.FileMode) (*fsutil.BoundInstallIdentity, error) {
					require.NoError(t, afero.WriteFile(fs, dst, []byte("foreign"), 0644))
					return oldMove(fs, src, dst, proof, mode)
				}
			case "move failure":
				stagedVideoMove = func(afero.Fs, string, string, fsutil.VerifiedSourceProof, os.FileMode) (*fsutil.BoundInstallIdentity, error) {
					return nil, failure
				}
			case "move completed", "move successor":
				stagedVideoMove = func(fs afero.Fs, src, dst string, proof fsutil.VerifiedSourceProof, mode os.FileMode) (*fsutil.BoundInstallIdentity, error) {
					id, err := oldMove(fs, src, dst, proof, mode)
					require.NoError(t, err)
					if name == "move successor" {
						require.NoError(t, fs.Rename(dst, dst+".ours"))
						require.NoError(t, afero.WriteFile(fs, dst, []byte("foreign"), 0644))
						return id, errors.Join(fsutil.ErrPublishCompleted, fsutil.ErrPublishSuccessorUnproven)
					}
					return id, fsutil.ErrPublishCompleted
				}
			case "source proof":
				stagedVideoMove = func(fs afero.Fs, src, dst string, proof fsutil.VerifiedSourceProof, mode os.FileMode) (*fsutil.BoundInstallIdentity, error) {
					require.NoError(t, afero.WriteFile(fs, src, []byte("foreign source"), 0644))
					return oldMove(fs, src, dst, proof, mode)
				}
			case "bind failure":
				stagedVideoBindPublish = func(*downloader.ReplacementBatch, string, string, *fsutil.BoundInstallIdentity) error { return failure }
			case "confirm failure":
				stagedVideoConfirmPublish = func(*downloader.ReplacementBatch, context.Context, string) error { return failure }
			case "confirm successor", "confirm vacant":
				stagedVideoConfirmPublish = func(b *downloader.ReplacementBatch, ctx context.Context, path string) error {
					require.NoError(t, oldConfirm(b, ctx, path))
					require.NoError(t, s.fs.Rename(path, path+".ours"))
					if name == "confirm successor" {
						require.NoError(t, afero.WriteFile(s.fs, path, []byte("video"), 0644))
					}
					return nil
				}
			case "seal failure":
				log.sealErr = failure
			}
			err := s.publishStagedVideo(source, target, replace)
			if wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				body, readErr := afero.ReadFile(s.fs, target)
				require.NoError(t, readErr)
				require.Equal(t, "video", string(body))
				require.NoFileExists(t, source)
			}
			if name == "success" {
				require.Len(t, log.sealed, 64)
				require.NoError(t, s.publishBatch.Rollback(context.Background()))
				require.NoFileExists(t, target)
			}
			if name == "authorized replacement" {
				require.Empty(t, log.entries)
				require.NoError(t, s.publishBatch.Rollback(context.Background()))
				body, readErr := afero.ReadFile(s.fs, target)
				require.NoError(t, readErr)
				require.Equal(t, "foreign", string(body))
			}
			if name == "move completed" || name == "confirm failure" || name == "seal failure" {
				require.NoError(t, s.publishBatch.Rollback(context.Background()))
				require.NoFileExists(t, target)
			}
			if name == "occupied" || name == "move collision" || name == "move successor" || name == "confirm successor" {
				require.Empty(t, log.sealed)
				_ = s.publishBatch.Rollback(context.Background())
				body, readErr := afero.ReadFile(s.fs, target)
				require.NoError(t, readErr)
				want := "foreign"
				if name == "confirm successor" {
					want = "video"
				}
				require.Equal(t, want, string(body))
			}
			if len(log.entries) != 0 {
				require.Empty(t, log.entries[0].SHA256)
				require.NotEmpty(t, log.entries[0].CopyPartialSHA256)
			}
		})
	}
}

type stagedVideoFollowingFS struct{ afero.Fs }

func (fs *stagedVideoFollowingFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	info, err := fs.Stat(path)
	return info, false, err
}

func TestStagedVideoCaseOnlyPublication(t *testing.T) {
	testStagedVideoCaseOnlyPublication(t, false)
}

// Native Windows CI exercises the real organizer, real directory entries, and
// eager NTFS identities. Case-sensitive native filesystems skip only this variant.
func TestStagedVideoCaseOnlyNativePublication(t *testing.T) {
	testStagedVideoCaseOnlyPublication(t, true)
}

func testStagedVideoCaseOnlyPublication(t *testing.T, native bool) {
	for _, part := range []string{"primary", "multipart"} {
		for _, occupied := range []bool{false, true} {
			name := part + "/vacant"
			if occupied {
				name = part + "/late occupant"
			}
			t.Run(name, func(t *testing.T) {
				env := setupCopyIntentE2E(t, "casefold-video")
				incoming := filepath.Dir(env.source)
				source := filepath.Join(incoming, "abc-123.mp4")
				require.NoError(t, os.Rename(env.source, source))
				require.NoError(t, os.Remove(env.subtitle))
				multipart := filepath.Join(incoming, "abc-123-cd2.mp4")
				if part == "multipart" {
					require.NoError(t, os.Rename(env.multipart, multipart))
				} else {
					require.NoError(t, os.Remove(env.multipart))
				}
				if native {
					if _, err := os.Lstat(filepath.Join(incoming, "ABC-123.mp4")); os.IsNotExist(err) {
						t.Skip("native filesystem has case-sensitive names")
					}
				} else {
					env.fs = &stagedCaseFoldFS{Fs: env.fs, root: filepath.Dir(incoming)}
					env.orch.fs = env.fs
				}
				env.movie.ID = "ABC-123"
				env.source, env.match.Path, env.match.Name, env.match.MovieID = source, source, filepath.Base(source), env.movie.ID
				pins := map[string]artifactSourceIdentity{}
				pinPath := func(path string) {
					info, err := lstatArtifactSource(env.fs, path)
					require.NoError(t, err)
					pin := captureArtifactSourceIdentity(env.fs, path, info)
					require.True(t, pin.hasDevIno, "native fixture requires eager strong object identity")
					pins[path] = pin
				}
				pinPath(source)
				if part == "multipart" {
					pinPath(multipart)
				}
				m, err := matcher.NewMatcher(&matcher.Config{})
				require.NoError(t, err)
				org := organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: "renamed", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlace}, template.NewEngine(), m)
				primary := filepath.Join(filepath.Dir(incoming), "renamed", "ABC-123.mp4")
				target := primary
				want := "video"
				if part == "multipart" {
					target = filepath.Join(filepath.Dir(primary), "ABC-123-cd2.mp4")
					want = "part two"
				}
				plan, err := org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: incoming, OperationMode: operationmode.OperationModeInPlace})
				require.NoError(t, err)
				require.Equal(t, primary, plan.TargetPath, "must actually plan the NEW final folder")
				executed := false
				env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: org, preExecute: func(plan *organizer.OrganizePlan) {
					executed = true
					require.True(t, strings.EqualFold(plan.SourcePath, plan.TargetPath), "stage strategy must perform a case-only same-object no-op")
					entries, err := afero.ReadDir(env.fs, filepath.Dir(plan.SourcePath))
					require.NoError(t, err)
					actual := ""
					for _, entry := range entries {
						if strings.EqualFold(entry.Name(), filepath.Base(plan.TargetPath)) {
							actual = entry.Name()
						}
					}
					require.NotEmpty(t, actual)
					require.NotEqual(t, filepath.Base(plan.TargetPath), actual, "real staged entry must retain its original lowercase spelling")
					require.True(t, artifactSameRegularFile(env.fs, plan.TargetPath, filepath.Join(filepath.Dir(plan.SourcePath), actual)))
					if occupied {
						require.NoError(t, env.fs.MkdirAll(filepath.Dir(target), 0755))
						require.NoError(t, afero.WriteFile(env.fs, target, []byte(want), 0644))
						pinPath(target) // Same bytes cannot grant ownership of the foreign winner.
					}
				}}
				cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlace, false, false, organizer.LinkModeNone, false, false)
				cmd.PublicationFence = postPublishFence{movie: &env.movie}
				cmd.Organize.ForceUpdate = false
				_, err = env.orch.Execute(t.Context(), cmd)
				require.True(t, executed)
				if occupied {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}
				data, err := afero.ReadFile(env.fs, target)
				require.NoError(t, err)
				require.Equal(t, want, string(data))
				checkPins := func() {
					for path, pin := range pins {
						info, err := lstatArtifactSource(env.fs, path)
						require.NoError(t, err)
						require.True(t, pin.matches(env.fs, path, info), "retain exact original object at %s", path)
					}
				}
				checkPins()
				if occupied {
					assertStagedVideoAliasUnowned(t, env, target)
				}
				_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
				require.NoError(t, err)
				checkPins()
			})
		}
	}
}

func TestStagedVideoOutputRoleBoundaries(t *testing.T) {
	for _, kind := range []string{"exact", "unrelated", "alias", "different inode", "missing registered", "symlink", "no lstat capability", "following probe", "weak identity"} {
		t.Run(kind, func(t *testing.T) {
			base := afero.NewOsFs()
			root := t.TempDir()
			registered, actual := filepath.Join(root, "VIDEO.mp4"), filepath.Join(root, "video.mp4")
			require.NoError(t, afero.WriteFile(base, registered, []byte("video"), 0644))
			if _, err := base.Stat(actual); os.IsNotExist(err) {
				require.NoError(t, os.Link(registered, actual))
			}
			s := &artifactStage{fs: base, root: root, finalRoot: filepath.Join(root, "final"), stagedVideoOutputs: map[string]bool{registered: false}}
			wantVideo, wantErr := false, false
			switch kind {
			case "exact":
				actual = registered
				wantVideo = true
			case "unrelated":
				actual = filepath.Join(root, "trailer.mp4")
			case "alias":
				wantVideo = true
			case "different inode", "missing registered", "symlink":
				// These alternate entries can only coexist on a case-sensitive filesystem.
				entries, err := os.ReadDir(root)
				require.NoError(t, err)
				if len(entries) != 2 {
					t.Skip("native filesystem cannot hold distinct case-only entries")
				}
				require.NoError(t, base.Remove(actual))
				if kind == "symlink" {
					if !pr260LinkSupported(t, organizer.LinkModeSoft, registered) {
						return
					}
					require.NoError(t, os.Symlink(registered, actual))
				} else {
					require.NoError(t, afero.WriteFile(base, actual, []byte("video"), 0644))
				}
				if kind == "missing registered" {
					require.NoError(t, base.Remove(registered))
				}
				wantErr = true
			case "no lstat capability":
				s.fs = struct{ afero.Fs }{base}
				wantErr = true
			case "following probe":
				s.fs = &stagedVideoFollowingFS{Fs: base}
				wantErr = true
			case "weak identity":
				s.fs = &artifactAliasProbeFS{Fs: base, probe: func(path string) (os.FileInfo, bool, error) {
					info, err := os.Lstat(path)
					return weakIdentityInfo{info}, true, err
				}}
				wantErr = true
			}
			key, primary, video, err := s.stagedVideoOutput(actual)
			require.Equal(t, wantVideo, video)
			require.False(t, primary, "exact multipart role must survive spelling recovery")
			if wantVideo {
				require.Equal(t, registered, key)
			} else {
				require.Empty(t, key)
			}
			if wantErr {
				require.ErrorIs(t, err, errArtifactSourceChanged)
				_, installErr := s.installPaths([]string{actual}, nil, "", "", nil)
				require.ErrorIs(t, installErr, errArtifactSourceChanged, "ambiguous video role cannot reach generic publication")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestStagedVideoRehomeCaseOnlyBoundaries(t *testing.T) {
	for _, kind := range []string{"native rename", "proven alias", "hidden no-follow", "false no-follow", "distinct target", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			base := afero.NewOsFs()
			source := filepath.Join(root, "movie-cd2.mp4")
			target := filepath.Join(root, "MOVIE-cd2.mp4")
			require.NoError(t, afero.WriteFile(base, source, []byte("part two"), 0644))
			info, err := os.Lstat(source)
			require.NoError(t, err)
			pin := captureArtifactSourceIdentity(base, source, info)
			require.True(t, pin.hasDevIno)
			var fs afero.Fs = base
			wantErr := false
			switch kind {
			case "proven alias", "hidden no-follow", "false no-follow":
				fs = &stagedCaseFoldFS{Fs: base, root: root}
				if kind == "hidden no-follow" {
					fs = struct{ afero.Fs }{fs}
					wantErr = true
				}
				if kind == "false no-follow" {
					fs = &stagedVideoFollowingFS{Fs: fs}
					wantErr = true
				}
			case "distinct target", "symlink":
				if _, err := base.Stat(target); err == nil {
					t.Skip("requires distinct case-sensitive entries")
				}
				if kind == "symlink" {
					if !pr260LinkSupported(t, organizer.LinkModeSoft, source) {
						return
					}
					require.NoError(t, os.Symlink(source, target))
				} else {
					require.NoError(t, afero.WriteFile(base, target, []byte("foreign"), 0644))
				}
				wantErr = true
			}
			s := &artifactStage{fs: fs, stagedSource: filepath.Join(root, "movie.mp4"), siblings: []artifactSibling{{stagedPath: source}}}
			err = s.rehomeRemainingSiblings(filepath.Join(root, "MOVIE.mp4"), nil)
			if wantErr {
				require.ErrorIs(t, err, errArtifactSourceChanged)
				current, err := os.Lstat(source)
				require.NoError(t, err)
				require.True(t, pin.matches(base, source, current), "ambiguous alias never deletes the staged source")
			} else {
				require.NoError(t, err)
				current, err := lstatArtifactSource(fs, target)
				require.NoError(t, err)
				require.True(t, pin.matches(fs, target, current))
			}
		})
	}
}

func TestStagedVideoLatePublicationPolicyMatrix(t *testing.T) {
	for _, primary := range []bool{false, true} {
		for _, force := range []bool{false, true} {
			for _, rollback := range []bool{false, true} {
				name := "multipart"
				if primary {
					name = "primary"
				}
				if force {
					name += "/force"
				} else {
					name += "/no-force"
				}
				if rollback {
					name += "/rollback"
				}
				t.Run(name, func(t *testing.T) {
					env := setupCopyIntentE2E(t, "late-video-policy")
					incoming := filepath.Dir(env.source)
					leaf := env.movie.ID + "-cd2.mp4"
					if primary {
						leaf = env.movie.ID + ".mp4"
					}
					target := filepath.Join(incoming, leaf)
					org := organizer.NewOrganizer(env.fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)
					fired := false
					env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: org, preExecute: func(*organizer.OrganizePlan) {
						fired = true
						require.NoError(t, os.WriteFile(target, []byte("foreign video"), 0644))
					}}
					cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlaceNoRenameFolder, false, false, organizer.LinkModeNone, false, false)
					cmd.Organize.ForceUpdate = force
					if rollback {
						cmd.PublicationFence = postPublishFence{movie: &env.movie, err: os.ErrPermission}
					}
					_, err := env.orch.Execute(t.Context(), cmd)
					require.True(t, fired)
					want := "foreign video"
					if primary && force && !rollback {
						require.NoError(t, err)
						want = "video"
					}
					if primary && force && rollback {
						require.ErrorIs(t, err, os.ErrPermission)
					}
					b, e := os.ReadFile(target)
					require.NoError(t, e)
					require.Equal(t, want, string(b))
					for path, content := range map[string]string{env.source: "video", env.multipart: "part two"} {
						b, e := os.ReadFile(path)
						require.NoError(t, e)
						require.Equal(t, content, string(b))
					}
				})
			}
		}
	}
}

func TestStagedVideoResidentSourcesRemainUnowned(t *testing.T) {
	for _, substituted := range []string{"", "primary", "multipart"} {
		t.Run("resident_"+substituted, func(t *testing.T) {
			env := setupCopyIntentE2E(t, "resident-video")
			incoming := filepath.Dir(env.source)
			primary := filepath.Join(incoming, env.movie.ID+".mp4")
			multipart := filepath.Join(incoming, env.movie.ID+"-cd2.mp4")
			require.NoError(t, os.Rename(env.source, primary))
			require.NoError(t, os.Rename(env.multipart, multipart))
			env.source, env.multipart = primary, multipart
			env.match.Path, env.match.Name = primary, filepath.Base(primary)
			org := organizer.NewOrganizer(env.fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)
			env.orch.organizer = org
			identities := map[string]artifactSourceIdentity{}
			pin := func(path string) {
				info, err := os.Stat(path)
				require.NoError(t, err)
				identity := captureArtifactSourceIdentity(env.fs, path, info)
				// Capture the kernel key now. Windows os.SameFile can load a
				// stored FileInfo's identity lazily from a replacement pathname.
				require.True(t, identity.hasDevIno, "native fixture requires an eagerly captured strong identity")
				identities[path] = identity
			}
			for _, path := range []string{primary, multipart} {
				pin(path)
			}
			if substituted != "" {
				env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: org, preExecute: func(*organizer.OrganizePlan) {
					path, body := primary, "video"
					if substituted == "multipart" {
						path, body = multipart, "part two"
					}
					require.NoError(t, os.Rename(path, path+".old"))
					require.NoError(t, os.WriteFile(path, []byte(body), 0644))
					pin(path)
				}}
			}
			cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlaceNoRenameFolder, false, false, organizer.LinkModeNone, false, false)
			cmd.Organize.ForceUpdate = false
			_, err := env.orch.Execute(t.Context(), cmd)
			if substituted == "" {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, errArtifactSourceChanged)
			}
			assertResidentIdentities := func() {
				for path, before := range identities {
					after, err := os.Stat(path)
					require.NoError(t, err)
					require.True(t, before.matches(env.fs, path, after), "resident or substituted source must never become this apply's output")
				}
			}
			assertResidentIdentities()
			_, _ = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
			assertResidentIdentities()
		})
	}
}

type stagedVideoPlantAfterIntentLog struct {
	RevertLog
	fs      afero.Fs
	target  string
	fired   bool
	body    []byte
	planted artifactSourceIdentity
}

func (l *stagedVideoPlantAfterIntentLog) RecordDeleteIntent(ctx context.Context, id OperationID, entries []models.DeleteEntry) error {
	if err := l.RevertLog.RecordDeleteIntent(ctx, id, entries); err != nil {
		return err
	}
	for _, entry := range entries {
		if filepath.Clean(entry.Path) == filepath.Clean(l.target) && !l.fired {
			l.fired = true
			body := l.body
			if body == nil {
				body = []byte("foreign after arm")
			}
			if err := os.WriteFile(l.target, body, 0644); err != nil {
				return err
			}
			info, err := os.Stat(l.target)
			if err != nil {
				return err
			}
			l.planted = captureArtifactSourceIdentity(l.fs, l.target, info)
			return nil
		}
	}
	return nil
}
func TestStagedVideoAfterArmMatrix(t *testing.T) {
	for _, primary := range []bool{false, true} {
		for _, force := range []bool{false, true} {
			name := "multipart"
			if primary {
				name = "primary"
			}
			if force {
				name += "/force"
			} else {
				name += "/no-force"
			}
			t.Run(name, func(t *testing.T) {
				env := setupCopyIntentE2E(t, "after-arm-video")
				incoming := filepath.Dir(env.source)
				leaf := env.movie.ID + "-cd2.mp4"
				if primary {
					leaf = env.movie.ID + ".mp4"
				}
				target := filepath.Join(incoming, leaf)
				env.orch.organizer = organizer.NewOrganizer(env.fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)
				l := &stagedVideoPlantAfterIntentLog{RevertLog: env.orch.revertLog, fs: env.fs, target: target}
				env.orch.revertLog = l
				cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlaceNoRenameFolder, false, false, organizer.LinkModeNone, false, false)
				cmd.Organize.ForceUpdate = force
				_, _ = env.orch.Execute(t.Context(), cmd)
				require.True(t, l.fired, "occupant must be planted after durable create intent/arming")
				require.True(t, l.planted.hasDevIno, "native fixture requires an eagerly captured strong identity")
				after, e := os.Stat(target)
				require.NoError(t, e)
				require.True(t, l.planted.matches(env.fs, target, after), "after-arm foreign object must not be replaced")
				b, e := os.ReadFile(target)
				require.NoError(t, e)
				require.Equal(t, "foreign after arm", string(b))
				require.FileExists(t, env.source)
				require.FileExists(t, env.multipart)
			})
		}
	}
}

func TestStagedVideoSameBytesAfterArmRetainsOwnership(t *testing.T) {
	for _, primary := range []bool{false, true} {
		name := "multipart"
		if primary {
			name = "primary"
		}
		t.Run(name, func(t *testing.T) {
			env := setupCopyIntentE2E(t, "same-bytes-after-arm")
			incoming := filepath.Dir(env.source)
			leaf := env.movie.ID + "-cd2.mp4"
			body := "part two"
			if primary {
				leaf = env.movie.ID + ".mp4"
				body = "video"
			}
			target := filepath.Join(incoming, leaf)
			env.orch.organizer = organizer.NewOrganizer(env.fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)
			l := &stagedVideoPlantAfterIntentLog{RevertLog: env.orch.revertLog, fs: env.fs, target: target, body: []byte(body)}
			env.orch.revertLog = l
			cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlaceNoRenameFolder, false, false, organizer.LinkModeNone, false, false)
			cmd.Organize.ForceUpdate = false
			_, _ = env.orch.Execute(t.Context(), cmd)
			require.True(t, l.fired)
			require.True(t, l.planted.hasDevIno, "native fixture requires an eagerly captured strong identity")
			after, e := os.Stat(target)
			require.NoError(t, e)
			require.True(t, l.planted.matches(env.fs, target, after), "same-content foreign object must not be replaced")
			_, revErr := history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
			t.Logf("revert outcome: %v", revErr)
			after, e = os.Stat(target)
			require.NoError(t, e, "revert must not delete same-content foreign claimant")
			require.True(t, l.planted.matches(env.fs, target, after), "Undo must retain the exact foreign object captured at planting")
			require.FileExists(t, env.source)
		})
	}
}

// dupSubFiles mirrors pr260FencedFiles but stages TWO subtitle sources whose
// language suffixes normalize onto ONE organizer destination name
// (.en.srt and .eng.srt both become <target>.eng.srt — codex P2,
// PRRT_kwDORn9KaM6m7CBR).
func dupSubFiles(t *testing.T, slug string) (afero.Fs, string, string, string, string, string, string, models.FileMatchInfo) {
	t.Helper()
	fs := afero.NewOsFs()
	root := t.TempDir()
	sourceDir := filepath.Join(root, "incoming")
	base := "PR260-" + strings.ToUpper(slug)
	source := filepath.Join(sourceDir, base+".mp4")
	subFirst := filepath.Join(sourceDir, base+".en.srt")
	subSecond := filepath.Join(sourceDir, base+".eng.srt")
	multipart := filepath.Join(sourceDir, base+"-cd2.mp4")
	unrelated := filepath.Join(sourceDir, "do-not-touch.txt")
	require.NoError(t, fs.MkdirAll(sourceDir, 0o755))
	require.NoError(t, afero.WriteFile(fs, source, []byte("video"), 0o644))
	require.NoError(t, afero.WriteFile(fs, subFirst, []byte("english-sub-first"), 0o644))
	require.NoError(t, afero.WriteFile(fs, subSecond, []byte("english-sub-second"), 0o644))
	require.NoError(t, afero.WriteFile(fs, multipart, []byte("part two"), 0o644))
	require.NoError(t, afero.WriteFile(fs, unrelated, []byte("unrelated"), 0o644))
	match := models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4"}
	return fs, root, source, subFirst, subSecond, multipart, unrelated, match
}

// The deferred copy/link arming loop dedupes normalized subtitle endpoints
// BEFORE arming (first-wins, mirroring the organizer's sequential lane): one
// BeforePublish/Yield per endpoint, one durable pin keyed to the FIRST planned
// source's digest, and one keep entry at reconciliation. Before the fix the
// second BeforePublish collided with the first's own live busy claim and
// failed the whole apply.
func TestDeferredCopyDuplicateSubtitleEndpointsSinglePin(t *testing.T) {
	base, root, source, subFirst, subSecond, multipart, unrelated, match := dupSubFiles(t, "copy-dup-single-pin")
	dest := filepath.Join(root, "library")
	real := copyIntentOrganizer(base)
	ledger := &completeCallFaultLog{}
	orch := &applyOrchImpl{fs: base, organizer: real, revertLog: ledger}
	cmd := copyIntentCommand(&models.Movie{ContentID: "copy-dup-single-pin"}, match, dest)
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, finalPlan := copyIntentPlans(t, real, stage, match, source, dest)
	subMoves := real.PlanSubtitleMoves(finalPlan)
	require.Len(t, subMoves, 2, "both source subtitles plan onto the endpoint set")
	require.Equal(t, filepath.Clean(subMoves[0].NewPath), filepath.Clean(subMoves[1].NewPath), "both normalize onto ONE endpoint")
	require.Equal(t, filepath.Clean(subFirst), filepath.Clean(subMoves[0].OriginalPath), "the alphabetically-first source plans first")
	require.Equal(t, filepath.Clean(subSecond), filepath.Clean(subMoves[1].OriginalPath))
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}

	require.NoError(t, stage.publish(context.Background(), orch, state, nil),
		"duplicate-normalized endpoints must not collide their own busy claim")

	wantFirst, err := artifactDigest(base, subFirst)
	require.NoError(t, err)
	wantVideo, err := artifactDigest(base, source)
	require.NoError(t, err)
	wantVideoInfo, wantVideoPartial, err := fsutil.PartialCopyDigest(base, source)
	require.NoError(t, err)
	wantPart, err := artifactDigest(base, multipart)
	require.NoError(t, err)
	wantPartInfo, wantPartPartial, err := fsutil.PartialCopyDigest(base, multipart)
	require.NoError(t, err)
	partTarget := filepath.Join(finalPlan.TargetDir, "movie-cd2.mp4")
	require.Equal(t, []models.DeleteEntry{
		{Path: subMoves[0].NewPath, SHA256: wantFirst},
		{Path: finalPlan.TargetPath, CopySize: wantVideoInfo.Size(), CopyPartialSHA256: wantVideoPartial},
		{Path: partTarget, CopySize: wantPartInfo.Size(), CopyPartialSHA256: wantPartPartial},
	}, ledger.deletePaths, "one subtitle pin follows the first planned source; primary and multipart pins stay partial until verified publication")
	require.Equal(t, []sealedCopyDigest{{path: finalPlan.TargetPath, sha256: wantVideo}, {path: partTarget, sha256: wantPart}}, ledger.sealsCaptured,
		"only verified installs seal primary and multipart ownership with the admitted bytes' full digest")
	pinHits := 0
	for _, pd := range ledger.deletePaths {
		if pd.Path == subMoves[0].NewPath {
			pinHits++
		}
	}
	require.Equal(t, 1, pinHits, "no duplicate pin survives the arming dedupe")
	require.Equal(t, []string{subMoves[0].NewPath}, ledger.deleteKeepCaptured, "the reconciler keep-set carries the single armed endpoint once")

	endpointBytes, err := afero.ReadFile(base, subMoves[0].NewPath)
	require.NoError(t, err)
	assert.Equal(t, "english-sub-first", string(endpointBytes), "the first-planned source's bytes won the endpoint")
	require.Len(t, state.organizeResult.Subtitles, 2)
	assert.True(t, state.organizeResult.Subtitles[0].Copied, "first seat installed")
	assert.Equal(t, filepath.Clean(subFirst), filepath.Clean(state.organizeResult.Subtitles[0].OriginalPath))
	assert.True(t, state.organizeResult.Subtitles[1].Skipped, "second seat skipped over the first's install")
	assert.Equal(t, filepath.Clean(subSecond), filepath.Clean(state.organizeResult.Subtitles[1].OriginalPath))

	busy, err := afero.Exists(base, subMoves[0].NewPath+fsutil.ReplacementBusySuffix)
	require.NoError(t, err)
	assert.False(t, busy, "the single armed leg confirmed and released its claim")
	entries, err := afero.ReadDir(base, finalPlan.TargetDir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	assert.NotContains(t, names, "movie.en.srt", "the installed seat's staged duplicate never double-published through the tree (PRRT_kwDORn9KaM6m7CBi exclusion)")
	assert.Contains(t, names, "movie.eng.srt")
	assert.Contains(t, names, "movie-cd2.mp4", "unplanned siblings still install through the tree")
	secondRetained, err := afero.Exists(base, subSecond)
	require.NoError(t, err)
	assert.True(t, secondRetained, "copy mode retains the skipped duplicate source")
	pr260AssertRetained(t, base, source, subFirst, multipart, unrelated)
}

// The deferred-MOVE intent journaling dedupes the same normalized endpoint
// BEFORE any pending intent lands (codex P2, PRRT_kwDORn9KaM6m_lgt): the
// organizer's sequential lane moves the FIRST planned source and skips the
// duplicate, so exactly one MoveBack intent journals per shared destination
// (pinned to the winner's source), the skipped duplicate keeps no row at all
// for the outcome reconciliation to retract, and the reconciler's keep-set
// carries exactly video + winner.
func TestDeferredMoveDuplicateSubtitleEndpointsSingleIntent(t *testing.T) {
	fs, root, source, subFirst, subSecond, multipart, unrelated, match := dupSubFiles(t, "move-dup-single-intent")
	dest := filepath.Join(root, "library")
	real := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	ledger := &completeCallFaultLog{}
	orch := &applyOrchImpl{fs: fs, organizer: real, revertLog: ledger}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "move-dup-single-intent"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.Download = false

	stage, state, publishErr := verifiedStagePublish(t, orch, real, fs, root, source, dest, match, cmd)
	defer stage.cleanup()
	require.NoError(t, publishErr)

	require.Len(t, state.organizeResult.Subtitles, 2, "both source subtitles enumerate onto the endpoint set")
	seats := state.organizeResult.Subtitles
	require.Equal(t, filepath.Clean(seats[0].NewPath), filepath.Clean(seats[1].NewPath), "both normalize onto ONE endpoint")
	assert.True(t, seats[0].Moved, "the first-planned source won the endpoint")
	assert.True(t, seats[1].Skipped, "the duplicate source was skipped in place")
	require.Equal(t, filepath.Clean(subFirst), filepath.Clean(seats[0].OriginalPath))
	require.Equal(t, filepath.Clean(subSecond), filepath.Clean(seats[1].OriginalPath))
	endpoint := filepath.Clean(seats[0].NewPath)

	endpointIntents := 0
	for _, mv := range ledger.movesCaptured {
		assert.NotEqual(t, filepath.Clean(subSecond), filepath.Clean(mv.OriginalPath), "the skipped duplicate never journals a move intent — no row for reconciliation to see")
		if filepath.Clean(mv.NewPath) == endpoint {
			endpointIntents++
			assert.Equal(t, filepath.Clean(subFirst), filepath.Clean(mv.OriginalPath), "the shared endpoint's only intent names the winner's source")
		}
	}
	assert.Equal(t, 1, endpointIntents, "single MoveBack intent per normalized destination")
	assert.Len(t, ledger.movesCaptured, 3, "video + winner subtitle + trampoline-published multipart")
	videoTarget := state.organizeResult.NewPath
	require.Len(t, ledger.keepCaptured, 2, "the reconciler keep-set carries exactly the winner video and winner subtitle")
	assert.Contains(t, ledger.keepCaptured, models.FileMove{OriginalPath: source, NewPath: videoTarget})
	assert.Contains(t, ledger.keepCaptured, models.FileMove{OriginalPath: subFirst, NewPath: seats[0].NewPath})

	got, err := afero.ReadFile(fs, seats[0].NewPath)
	require.NoError(t, err)
	assert.Equal(t, "english-sub-first", string(got), "the first-planned source's bytes won the endpoint")
	gone, statErr := afero.Exists(fs, subFirst)
	require.NoError(t, statErr)
	assert.False(t, gone, "the winner's source was consumed by the move")
	got, err = afero.ReadFile(fs, subSecond)
	require.NoError(t, err)
	assert.Equal(t, "english-sub-second", string(got), "the skipped duplicate keeps its source spot, unconsumed")
	got, err = afero.ReadFile(fs, videoTarget)
	require.NoError(t, err)
	assert.Equal(t, "video", string(got))
	for _, gone := range []string{source, multipart} {
		exists, serr := afero.Exists(fs, gone)
		require.NoError(t, serr)
		assert.False(t, exists, gone)
	}
	exists, statErr := afero.Exists(fs, unrelated)
	require.NoError(t, statErr)
	assert.True(t, exists)
}

// Winner refusal on a shared endpoint, deferred MOVE (codex P2,
// PRRT_kwDORn9KaM6nmSaI): the first-planned duplicate's verified-source proof
// detects a swap AFTER the pre-execution gate and refuses before publishing,
// leaving the endpoint vacant. Before the strict first-wins gate the SECOND
// duplicate then moved into that vacancy with NO journaled inverse — the
// intent dedupe journals the first source only — so a crash before
// reconciliation stranded the second source's bytes at the destination. Now
// the duplicate is blocked (Skipped, never Moved), its seat keeps no journal
// row, and the endpoint's only pending intent still names the first source.
// The apply itself aborts on the swapped winner's republish revalidation
// exactly like the single-subtitle refusal, and rollback restores everything.
func TestDeferredMoveDuplicateWinnerRefusalBlocksSecond(t *testing.T) {
	fs, root, source, subFirst, subSecond, multipart, unrelated, match := dupSubFiles(t, "move-dup-winner-refusal")
	dest := filepath.Join(root, "library")
	real := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	ledger := &completeCallFaultLog{}
	aside := filepath.Join(root, "incoming", "swapped-aside.srt")
	seats := map[string]organizer.SubtitleResult{}
	fault := &pr260PublicationFaultOrganizer{Organizer: real, preExecute: func(*organizer.OrganizePlan) {
		// The winner's bound proof detects this rename-swap at the consume —
		// after the pre-execution gate already passed.
		_ = fs.Rename(subFirst, aside)
		_ = afero.WriteFile(fs, subFirst, []byte("replacement subtitle"), 0o644)
	}, afterExecute: func(_ *organizer.OrganizePlan, result *organizer.OrganizeResult) {
		for _, sr := range result.Subtitles {
			seats[filepath.Clean(sr.OriginalPath)] = sr
		}
	}}
	orch := &applyOrchImpl{fs: fs, organizer: fault, revertLog: ledger}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "move-dup-winner-refusal"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.Download = false

	stage, _, publishErr := verifiedStagePublish(t, orch, real, fs, root, source, dest, match, cmd)
	defer stage.cleanup()

	require.ErrorIs(t, publishErr, errArtifactSourceChanged, "the swapped winner aborts the apply exactly like the single-subtitle refusal")
	winner, ok := seats[filepath.Clean(subFirst)]
	require.True(t, ok, "the winner seat exists")
	require.Error(t, winner.Error)
	assert.True(t, errors.Is(winner.Error, fsutil.ErrTakeAsideForeign), "winner seat error class: %v", winner.Error)
	assert.False(t, winner.Moved || winner.Skipped, "a refusal is none of the consumption classes")
	dup, ok := seats[filepath.Clean(subSecond)]
	require.True(t, ok, "the duplicate seat exists")
	assert.True(t, dup.Skipped, "strict first-wins blocks the duplicate after the winner's failed attempt")
	assert.False(t, dup.Moved, "pre-fix the duplicate moved into the vacant endpoint with no journaled inverse")
	endpoint := filepath.Clean(winner.NewPath)
	require.NotEmpty(t, endpoint)
	require.Equal(t, endpoint, filepath.Clean(dup.NewPath), "both seats normalize onto ONE endpoint")

	for _, mv := range ledger.movesCaptured {
		assert.NotEqual(t, filepath.Clean(subSecond), filepath.Clean(mv.OriginalPath), "the blocked duplicate never journals a move intent")
		if filepath.Clean(mv.NewPath) == endpoint {
			assert.Equal(t, filepath.Clean(subFirst), filepath.Clean(mv.OriginalPath), "the endpoint's only intent names the first-planned source")
		}
	}
	exists, err := afero.Exists(fs, endpoint)
	require.NoError(t, err)
	assert.False(t, exists, "rollback leaves the shared endpoint vacant — nothing unjournaled installed")
	got, err := afero.ReadFile(fs, source)
	require.NoError(t, err)
	assert.Equal(t, "video", string(got), "rollback restored the moved video")
	got, err = afero.ReadFile(fs, subFirst)
	require.NoError(t, err)
	assert.Equal(t, "replacement subtitle", string(got), "the foreign replacement rides back onto the winner's name byte-intact")
	got, err = afero.ReadFile(fs, aside)
	require.NoError(t, err)
	assert.Equal(t, "english-sub-first", string(got), "the admitted winner object is never consumed")
	got, err = afero.ReadFile(fs, subSecond)
	require.NoError(t, err)
	assert.Equal(t, "english-sub-second", string(got), "the blocked duplicate keeps its source spot, unconsumed")
	pr260AssertNoFinals(t, fs, dest)
	for _, kept := range []string{multipart, unrelated} {
		exists, serr := afero.Exists(fs, kept)
		require.NoError(t, serr)
		assert.True(t, exists, kept)
	}
}

// subtitleStagingOrganizer gives prepare-only fixtures an explicit subtitle
// policy instead of relying on admission without an organizer.
func subtitleStagingOrganizer(fs afero.Fs) *organizer.Organizer {
	return organizer.NewOrganizer(fs, &organizer.Config{MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, nil, nil)
}

func TestArtifactSubtitleSkippedDanglingSubtitle(t *testing.T) {
	for _, move := range []bool{false, true} {
		name := "copy"
		if move {
			name = "move"
		}
		t.Run(name, func(t *testing.T) {
			fs := afero.NewOsFs()
			root := t.TempDir()
			source := filepath.Join(root, "incoming", "ABC-123.mkv")
			sub := filepath.Join(root, "incoming", "ABC-123.en.srt")
			require.NoError(t, os.MkdirAll(filepath.Dir(source), 0755))
			require.NoError(t, os.WriteFile(source, []byte("video"), 0644))
			require.NoError(t, os.WriteFile(sub, []byte("subtitle"), 0644))
			if !pr260LinkSupported(t, organizer.LinkModeSoft, source) {
				return
			}
			library := filepath.Join(root, "library")
			movieDir := filepath.Join(library, "movie")
			require.NoError(t, os.MkdirAll(movieDir, 0755))
			target := filepath.Join(movieDir, "movie.eng.srt")
			require.NoError(t, os.Symlink(filepath.Join(root, "missing"), target))
			movie := models.Movie{ID: "ABC-123", ContentID: "dangling-sub", RenderGeneration: 1}
			org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
			orch := &applyOrchImpl{fs: fs, organizer: org}
			cmd := ApplyCmd{Movie: &movie, PublicationFence: postPublishFence{movie: &movie}, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: movie.ID}, DestPath: library, Organize: OrganizeOptions{MoveFiles: move}, OperationMode: operationmode.OperationModeOrganize}
			result, err := orch.Execute(context.Background(), cmd)
			require.NoError(t, err)
			require.Len(t, result.OrganizeResult.Subtitles, 1)
			require.True(t, result.OrganizeResult.Subtitles[0].Skipped)
			require.FileExists(t, sub)
			_, err = os.Lstat(target)
			require.NoError(t, err)
			_, err = os.Stat(filepath.Join(movieDir, "movie.en.srt"))
			require.True(t, os.IsNotExist(err), "refused subtitle must not get installed under unnormalized alternate name")
		})
	}
}

func TestArtifactSubtitleSkippedDanglingSubtitleForeignFallback(t *testing.T) {
	for _, move := range []bool{false, true} {
		name := "copy"
		if move {
			name = "move"
		}
		t.Run(name, func(t *testing.T) {
			fs := afero.NewOsFs()
			root := t.TempDir()
			source := filepath.Join(root, "incoming", "ABC-123.mkv")
			sub := filepath.Join(root, "incoming", "ABC-123.en.srt")
			require.NoError(t, os.MkdirAll(filepath.Dir(source), 0755))
			require.NoError(t, os.WriteFile(source, []byte("video"), 0644))
			require.NoError(t, os.WriteFile(sub, []byte("subtitle"), 0644))
			if !pr260LinkSupported(t, organizer.LinkModeSoft, source) {
				return
			}
			library := filepath.Join(root, "library")
			movieDir := filepath.Join(library, "movie")
			require.NoError(t, os.MkdirAll(movieDir, 0755))
			target := filepath.Join(movieDir, "movie.eng.srt")
			require.NoError(t, os.Symlink(filepath.Join(root, "missing"), target))
			fallback := filepath.Join(movieDir, "movie.en.srt")
			require.NoError(t, os.WriteFile(fallback, []byte("foreign subtitle must survive"), 0644))
			movie := models.Movie{ID: "ABC-123", ContentID: "dangling-sub", RenderGeneration: 1}
			org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
			orch := &applyOrchImpl{fs: fs, organizer: org}
			cmd := ApplyCmd{Movie: &movie, PublicationFence: postPublishFence{movie: &movie}, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: movie.ID}, DestPath: library, Organize: OrganizeOptions{MoveFiles: move}, OperationMode: operationmode.OperationModeOrganize}
			result, err := orch.Execute(context.Background(), cmd)
			require.NoError(t, err)
			require.Len(t, result.OrganizeResult.Subtitles, 1)
			require.True(t, result.OrganizeResult.Subtitles[0].Skipped)
			require.FileExists(t, sub)
			_, err = os.Lstat(target)
			require.NoError(t, err)
			body, err := os.ReadFile(fallback)
			require.NoError(t, err)
			require.Equal(t, "foreign subtitle must survive", string(body), "refused subtitle must not overwrite a foreign unnormalized destination")
		})
	}
}

func TestArtifactSubtitleDanglingSubtitleDurableForeignFallback(t *testing.T) {
	env := setupCopyIntentE2E(t, "adversarial-dangling-foreign")
	if !pr260LinkSupported(t, organizer.LinkModeSoft, env.source) {
		return
	}
	old := env.subtitle
	env.subtitle = old[:len(old)-len(".srt")] + ".en.srt"
	require.NoError(t, os.Rename(old, env.subtitle))
	plan, err := env.org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest, OperationMode: operationmode.OperationModeOrganize})
	require.NoError(t, err)
	subs := env.org.PlanSubtitleMoves(plan)
	require.Len(t, subs, 1)
	target := subs[0].NewPath
	fallback := target[:len(target)-len(".eng.srt")] + ".en.srt"
	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0755))
	require.NoError(t, os.Symlink(filepath.Join(filepath.Dir(env.dest), "missing"), target))
	require.NoError(t, os.WriteFile(fallback, []byte("foreign subtitle must survive"), 0644))
	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, false, organizer.LinkModeNone, false, false)
	cmd.Organize.ForceUpdate = false
	result, err := env.orch.Execute(t.Context(), cmd)
	require.NoError(t, err)
	require.Len(t, result.OrganizeResult.Subtitles, 1)
	require.True(t, result.OrganizeResult.Subtitles[0].Skipped)
	body, err := os.ReadFile(fallback)
	require.NoError(t, err)
	require.Equal(t, "foreign subtitle must survive", string(body), "skipped source cannot replace foreign fallback")
	ledger := p3Ledger(t, env.repo, result.OperationID)
	for _, path := range []string{target, fallback} {
		require.NotContains(t, ledger.Delete, path)
		for _, pin := range ledger.PlannedDeletes {
			require.NotEqual(t, path, pin.Path)
		}
		for _, replacement := range ledger.Replacements {
			require.NotEqual(t, path, replacement.Destination)
		}
	}
	reverted, err := history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
	require.NoError(t, err)
	require.Equal(t, 1, reverted.Succeeded)
	body, err = os.ReadFile(fallback)
	require.NoError(t, err)
	require.Equal(t, "foreign subtitle must survive", string(body), "revert must retain the foreign fallback")
	require.FileExists(t, env.subtitle)

}

func TestArtifactSubtitleVacatedCanonicalForeignFallback(t *testing.T) {
	env := setupCopyIntentE2E(t, "adversarial-vacated-foreign")
	old := env.subtitle
	env.subtitle = old[:len(old)-len(".srt")] + ".en.srt"
	require.NoError(t, os.Rename(old, env.subtitle))
	plan, err := env.org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest, OperationMode: operationmode.OperationModeOrganize})
	require.NoError(t, err)
	subs := env.org.PlanSubtitleMoves(plan)
	require.Len(t, subs, 1)
	target := subs[0].NewPath
	fallback := target[:len(target)-len(".eng.srt")] + ".en.srt"
	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0755))
	require.NoError(t, os.WriteFile(target, []byte("canonical foreign"), 0644))
	require.NoError(t, os.WriteFile(fallback, []byte("alternate foreign must survive"), 0644))
	env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: env.org, preExecute: func(*organizer.OrganizePlan) { require.NoError(t, os.Remove(target)) }}
	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, false, organizer.LinkModeNone, false, false)
	cmd.Organize.ForceUpdate = false
	result, err := env.orch.Execute(t.Context(), cmd)
	require.NoError(t, err)
	require.Len(t, result.OrganizeResult.Subtitles, 1)
	require.True(t, result.OrganizeResult.Subtitles[0].Skipped)
	body, err := os.ReadFile(fallback)
	require.NoError(t, err)
	require.Equal(t, "alternate foreign must survive", string(body), "vacated normalized destination cannot license overwriting a different occupied destination")
	ledger := p3Ledger(t, env.repo, result.OperationID)
	for _, path := range []string{target, fallback} {
		require.NotContains(t, ledger.Delete, path)
		for _, pin := range ledger.PlannedDeletes {
			require.NotEqual(t, path, pin.Path)
		}
		for _, replacement := range ledger.Replacements {
			require.NotEqual(t, path, replacement.Destination)
		}
	}
	reverted, err := history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
	require.NoError(t, err)
	require.Equal(t, 1, reverted.Succeeded)
	body, err = os.ReadFile(fallback)
	require.NoError(t, err)
	require.Equal(t, "alternate foreign must survive", string(body), "revert must retain the foreign fallback")
	require.FileExists(t, env.subtitle)

}

func TestArtifactSubtitleInPlaceSubtitlePolicies(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, move := range []bool{false, true} {
			for _, policy := range []struct {
				name, ext string
				enabled   bool
			}{{"disabled", ".SRT", false}, {"case-language", ".SRT", true}, {"custom", ".ttml", true}} {
				name := string(mode) + "/copy/" + policy.name
				if move {
					name = string(mode) + "/move/" + policy.name
				}
				t.Run(name, func(t *testing.T) {
					fs := afero.NewOsFs()
					root := t.TempDir()
					incoming := filepath.Join(root, "incoming")
					require.NoError(t, os.Mkdir(incoming, 0755))
					source := filepath.Join(incoming, "ABC-123 original.mkv")
					sub := filepath.Join(incoming, "ABC-123 original.en"+policy.ext)
					require.NoError(t, os.WriteFile(source, []byte("video"), 0644))
					require.NoError(t, os.WriteFile(sub, []byte("sub"), 0644))
					movie := models.Movie{ID: "ABC-123", ContentID: "inplace-policy", RenderGeneration: 1}
					m, err := matcher.NewMatcher(&matcher.Config{})
					require.NoError(t, err)
					org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "renamed", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: policy.enabled, SubtitleExtensions: []string{policy.ext}, OperationMode: mode}, template.NewEngine(), m)
					orch := &applyOrchImpl{fs: fs, organizer: org}
					cmd := ApplyCmd{Movie: &movie, PublicationFence: postPublishFence{movie: &movie}, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: movie.ID}, DestPath: incoming, Organize: OrganizeOptions{MoveFiles: move}, OperationMode: mode}
					result, err := orch.Execute(t.Context(), cmd)
					require.NoError(t, err)
					dir := filepath.Dir(result.OrganizeResult.NewPath)
					require.FileExists(t, result.OrganizeResult.NewPath)
					if !move {
						require.FileExists(t, source)
						b, e := os.ReadFile(sub)
						require.NoError(t, e)
						require.Equal(t, "sub", string(b))
					}
					if policy.enabled {
						require.Len(t, result.OrganizeResult.Subtitles, 1)
						b, e := os.ReadFile(filepath.Join(dir, "ABC-123.eng"+policy.ext))
						require.NoError(t, e)
						require.Equal(t, "sub", string(b))
						require.NoFileExists(t, filepath.Join(dir, "ABC-123.en"+policy.ext))
						if filepath.Clean(dir) != filepath.Clean(incoming) {
							require.NoFileExists(t, filepath.Join(dir, filepath.Base(sub)), "the old subtitle leaf is not an extra output either")
						}
					} else {
						require.Empty(t, result.OrganizeResult.Subtitles)
						require.NoFileExists(t, filepath.Join(dir, "ABC-123.eng"+policy.ext))
					}
				})
			}
		}
	}
}

func TestArtifactSubtitleInPlaceCopyForeignFallback(t *testing.T) {
	env := setupCopyIntentE2E(t, "adversarial-inplace-foreign")
	old := env.subtitle
	env.subtitle = old[:len(old)-len(".srt")] + ".en.srt"
	require.NoError(t, os.Rename(old, env.subtitle))
	incoming := filepath.Dir(env.source)
	fallback := filepath.Join(incoming, env.movie.ID+".en.srt")
	require.NoError(t, os.WriteFile(fallback, []byte("foreign subtitle must survive"), 0644))
	env.orch.organizer = organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: "movie", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)
	cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlaceNoRenameFolder, false, false, organizer.LinkModeNone, false, false)
	cmd.Organize.ForceUpdate = false
	result, err := env.orch.Execute(t.Context(), cmd)
	require.NoError(t, err)
	require.NotNil(t, result.OrganizeResult)
	require.FileExists(t, env.source)
	require.FileExists(t, env.subtitle)
	b, err := os.ReadFile(fallback)
	require.NoError(t, err)
	require.Equal(t, "foreign subtitle must survive", string(b), "in-place CopyOnly cannot overwrite alternate subtitle")
}

// A failed publisher is terminal for its admitted subtitle source. The
// workflow may finish unrelated work, but cannot retry under a different name.
type errorSubtitlePublisher struct {
	*organizer.Organizer
	source string
	omit   bool
}

func (o errorSubtitlePublisher) SubtitleSourcePaths(models.FileMatchInfo) []string {
	return []string{o.source}
}
func (o errorSubtitlePublisher) PlanSubtitleMoves(p *organizer.OrganizePlan) []models.SubtitleMove {
	stem := strings.TrimSuffix(filepath.Base(p.TargetPath), filepath.Ext(p.TargetPath))
	return []models.SubtitleMove{{OriginalPath: o.source, NewPath: filepath.Join(p.TargetDir, stem+".eng.srt")}}
}
func (o errorSubtitlePublisher) ExecuteOrganizePlan(p *organizer.OrganizePlan, move bool, link organizer.LinkMode) (*organizer.OrganizeResult, error) {
	result, err := o.Organizer.ExecuteOrganizePlan(p, move, link)
	if result != nil && !o.omit {
		result.Subtitles = []organizer.SubtitleResult{{SubtitleMove: o.PlanSubtitleMoves(p)[0], Error: os.ErrPermission}}
	}
	return result, err
}

func TestDeferredSubtitleErrorNeverPublishesFallback(t *testing.T) {
	for _, tc := range []struct {
		name       string
		move, omit bool
	}{{"copy-error", false, false}, {"move-error", true, false}, {"copy-omitted", false, true}, {"move-omitted", true, true}} {
		move, name := tc.move, tc.name
		t.Run(name, func(t *testing.T) {
			env := setupCopyIntentE2E(t, "failed-subtitle-"+name)
			old := env.subtitle
			env.subtitle = strings.TrimSuffix(old, ".srt") + ".en.srt"
			require.NoError(t, env.fs.Rename(old, env.subtitle))
			org := errorSubtitlePublisher{Organizer: organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: "movie", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil), source: env.subtitle, omit: tc.omit}
			env.orch.organizer = org
			plan, err := org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest, OperationMode: operationmode.OperationModeOrganize})
			require.NoError(t, err)
			target := org.PlanSubtitleMoves(plan)[0].NewPath
			fallback := strings.TrimSuffix(target, ".eng.srt") + ".en.srt"
			require.NoError(t, env.fs.MkdirAll(filepath.Dir(fallback), 0755))
			require.NoError(t, afero.WriteFile(env.fs, fallback, []byte("foreign fallback"), 0644))
			cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, move, organizer.LinkModeNone, false, false)
			result, err := env.orch.Execute(t.Context(), cmd)
			require.NoError(t, err)
			if tc.omit {
				require.Empty(t, result.OrganizeResult.Subtitles)
			} else {
				require.Len(t, result.OrganizeResult.Subtitles, 1)
				require.ErrorIs(t, result.OrganizeResult.Subtitles[0].Error, os.ErrPermission)
			}
			require.NoFileExists(t, target)
			for _, path := range []string{env.subtitle, fallback} {
				require.FileExists(t, path)
			}
			ledger := p3Ledger(t, env.repo, result.OperationID)
			for _, path := range []string{target, fallback} {
				require.NotContains(t, ledger.Delete, path)
				for _, pin := range ledger.PlannedDeletes {
					require.NotEqual(t, path, pin.Path)
				}
				for _, replacement := range ledger.Replacements {
					require.NotEqual(t, path, replacement.Destination)
				}
				for _, m := range ledger.MoveBack {
					require.NotEqual(t, path, m.NewPath)
				}
			}
			_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
			require.NoError(t, err)
			body, err := afero.ReadFile(env.fs, fallback)
			require.NoError(t, err)
			require.Equal(t, "foreign fallback", string(body))
			body, err = afero.ReadFile(env.fs, env.subtitle)
			require.NoError(t, err)
			require.Equal(t, "subtitle", string(body))
		})
	}
}
