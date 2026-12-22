package workflow

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

type publicationGuardPlanRecorder struct {
	*pr260PublicationFaultOrganizer
	commands      []organizer.OrganizeCmd
	beforeFailure func(organizer.OrganizeCmd)
}

func (o *publicationGuardPlanRecorder) PlanOrganize(ctx context.Context, cmd organizer.OrganizeCmd) (*organizer.OrganizePlan, error) {
	o.commands = append(o.commands, cmd)
	if o.planCalls+1 == o.failPlanAt {
		o.beforeFailure(cmd)
	}
	return o.pr260PublicationFaultOrganizer.PlanOrganize(ctx, cmd)
}

func requirePublicationClaimsReleased(t *testing.T, fs afero.Fs, tracker *organizer.DuplicateTracker, source, target string) {
	t.Helper()
	release, err := fsutil.AcquireReplacementBusy(fs, target)
	require.NoError(t, err, "failed publication must release its durable destination claim")
	require.NotNil(t, release)
	release()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	other := source + ".next"
	_, duplicate := tracker.ObserveClaim(ctx, other, target, true)
	defer tracker.ReleaseClaim(other, target)
	require.NoError(t, ctx.Err(), "failed publication must unblock duplicate claim waiters")
	require.False(t, duplicate, "failed publication must not settle a duplicate claim")
}

func requirePublicationInputsUnchanged(t *testing.T, env *copyIntentE2EEnv) {
	t.Helper()
	for path, want := range map[string]string{env.source: "video", env.subtitle: "subtitle", env.multipart: "part two", env.unrelated: "unrelated"} {
		got, err := afero.ReadFile(env.fs, path)
		require.NoError(t, err)
		require.Equal(t, want, string(got), path)
	}
}

func TestApplyGuardReplanFailureRestoresDisplacedVideo(t *testing.T) {
	env := setupCopyIntentE2E(t, "guard-replan-failure")
	tracker := organizer.NewDuplicateTracker(false)
	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false)
	cmd.Organize.DuplicateTracker = tracker
	plan, err := env.org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest, ForceUpdate: true, MoveFiles: true})
	require.NoError(t, err)
	require.NoError(t, env.fs.MkdirAll(plan.TargetDir, 0755))
	require.NoError(t, afero.WriteFile(env.fs, plan.TargetPath, []byte("old destination video"), 0644))
	// Prepare's claim plan, the pipeline's plan, and publication's replan all
	// precede the guarded replan. Fail only after the old occupant is journaled.
	guard := &publicationGuardPlanRecorder{pr260PublicationFaultOrganizer: &pr260PublicationFaultOrganizer{Organizer: env.org, failPlanAt: 4}}
	guard.beforeFailure = func(cmd organizer.OrganizeCmd) {
		require.False(t, cmd.ForceUpdate, "the publisher must surrender overwrite authority before replanning")
		_, err := env.fs.Stat(plan.TargetPath)
		require.True(t, os.IsNotExist(err), "the old destination must already be set aside")
		rows, err := env.repo.FindByBatchJobID(t.Context(), env.jobID)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		ledger, err := models.ParseGeneratedFiles(rows[0].GeneratedFiles)
		require.NoError(t, err)
		require.Len(t, ledger.Replacements, 1)
		require.Equal(t, plan.TargetPath, ledger.Replacements[0].Destination)
		saved, err := afero.ReadFile(env.fs, ledger.Replacements[0].Backup)
		require.NoError(t, err)
		require.Equal(t, "old destination video", string(saved))
	}
	env.orch.organizer = guard
	result, err := env.orch.Execute(t.Context(), cmd)
	require.ErrorContains(t, err, "guard staged video publication: publication plan denied")
	require.NotNil(t, result)
	require.NotEmpty(t, result.OperationID)
	require.Len(t, guard.commands, 4)
	for _, previous := range guard.commands[:3] {
		require.True(t, previous.ForceUpdate)
	}
	require.False(t, guard.commands[3].ForceUpdate)
	requirePublicationInputsUnchanged(t, env)
	body, err := afero.ReadFile(env.fs, plan.TargetPath)
	require.NoError(t, err)
	require.Equal(t, "old destination video", string(body))
	requirePublicationClaimsReleased(t, env.fs, tracker, env.source, plan.TargetPath)
	require.Empty(t, p3Ledger(t, env.repo, result.OperationID).Replacements, "successful rollback consumes the displaced-video journal entry")
	pr260AssertStageGone(t, env.fs, filepath.Dir(env.dest))
}

func TestApplyCopiedSubtitleConfirmFailureRollsBackOwnedOutputs(t *testing.T) {
	env := setupCopyIntentE2E(t, "sidecar-confirm-failure")
	fs, targetPtr, armedPtr := newResidentConfirmationFaultFS(env.fs)
	real := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	env.orch.fs, env.orch.organizer = fs, real
	tracker := organizer.NewDuplicateTracker(false)
	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, false, organizer.LinkModeNone, false, false)
	cmd.Organize.DuplicateTracker = tracker
	plan, err := real.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest})
	require.NoError(t, err)
	subtitles := real.PlanSubtitleMoves(plan)
	require.Len(t, subtitles, 1)
	target := subtitles[0].NewPath
	require.NoError(t, env.fs.MkdirAll(plan.TargetDir, 0755))
	foreign := filepath.Join(plan.TargetDir, "keep-user-file.txt")
	require.NoError(t, afero.WriteFile(env.fs, foreign, []byte("user owned"), 0644))
	original := observeBoundSidecarPublish
	t.Cleanup(func() { observeBoundSidecarPublish = original })
	observations := 0
	observeBoundSidecarPublish = func(batch *downloader.ReplacementBatch, destination string, identity *fsutil.BoundInstallIdentity) error {
		observations++
		require.Equal(t, target, destination)
		require.NotNil(t, identity, "use the real copied sidecar's installed identity")
		err := original(batch, destination, identity)
		require.NoError(t, err, "the real bound observation must precede the confirmation fault")
		*targetPtr, *armedPtr = destination, true
		return err
	}
	result, err := env.orch.Execute(t.Context(), cmd)
	require.ErrorIs(t, err, os.ErrPermission)
	require.ErrorContains(t, err, "inspect staged publication result")
	require.Equal(t, 1, observations)
	require.False(t, *armedPtr, "ConfirmPublish must consume the one-shot Lstat failure")
	require.NotNil(t, result)
	require.NotEmpty(t, result.OperationID)
	requirePublicationInputsUnchanged(t, env)
	require.NoFileExists(t, plan.TargetPath)
	require.NoFileExists(t, target)
	got, err := afero.ReadFile(env.fs, foreign)
	require.NoError(t, err)
	require.Equal(t, "user owned", string(got))
	requirePublicationClaimsReleased(t, env.fs, tracker, env.source, plan.TargetPath)
	release, err := fsutil.AcquireReplacementBusy(fs, target)
	require.NoError(t, err, "sidecar confirmation failure must release its claim too")
	require.NotNil(t, release)
	release()
	reopenPublicationRecoveryDB(t, env)
	ledger := p3Ledger(t, env.repo, result.OperationID)
	require.Empty(t, ledger.Delete, "an unconfirmed sidecar must not graduate into unconditional deletion")
	require.Empty(t, ledger.MoveBack, "copy mode must not invent move ownership")
	subtitleDigest, err := artifactDigest(env.fs, env.subtitle)
	require.NoError(t, err)
	videoInfo, videoDigest, err := fsutil.PartialCopyDigest(env.fs, env.source)
	require.NoError(t, err)
	require.ElementsMatch(t, []models.DeleteEntry{
		{Path: target, SHA256: subtitleDigest},
		{Path: plan.TargetPath, CopySize: videoInfo.Size(), CopyPartialSHA256: videoDigest},
	}, ledger.PlannedDeletes, "the reopened journal retains only the real pre-publication payload pins")
	rows, err := env.repo.FindByBatchJobID(t.Context(), env.jobID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, models.RevertStatusNoOp, rows[0].RevertStatus, "successful rollback is durably terminal rather than an anchor-missing failure")
	reverted, err := history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
	require.NoError(t, err)
	require.Zero(t, reverted.Failed, "durable failed-apply bookkeeping must remain recoverable after reopen")
	require.Zero(t, reverted.Skipped, "rollback must not leave an unresolved Undo anchor")
	requirePublicationInputsUnchanged(t, env)
	got, err = afero.ReadFile(env.fs, foreign)
	require.NoError(t, err)
	require.Equal(t, "user owned", string(got))
	pr260AssertStageGone(t, env.fs, filepath.Dir(env.dest))
}

type recoveryDenyRollbackFS struct {
	afero.Fs
	armed       bool
	dir         string
	prefix      string
	removeFault bool
	removals    int
}

func (f *recoveryDenyRollbackFS) LstatIfPossible(p string) (os.FileInfo, bool, error) {
	return f.Fs.(afero.Lstater).LstatIfPossible(p)
}
func (f *recoveryDenyRollbackFS) OpenFile(p string, flags int, perm os.FileMode) (afero.File, error) {
	if f.armed && !f.removeFault && flags&os.O_CREATE != 0 && ((f.prefix == "" && filepath.Dir(p) == f.dir) || (f.prefix != "" && strings.HasPrefix(p, f.prefix))) {
		return nil, os.ErrPermission
	}
	return f.Fs.OpenFile(p, flags, perm)
}
func (f *recoveryDenyRollbackFS) Remove(p string) error {
	if f.armed && f.removeFault && strings.Contains(p, ".vac.") {
		if info, err := f.Fs.Stat(p); err == nil && info.Size() > 0 {
			f.removals++
			return os.ErrPermission
		}
	}
	return f.Fs.Remove(p)
}
func TestResidentPublicationArtifactFailureUndo(t *testing.T) {
	for _, kind := range []string{"subtitle", "nfo", "poster"} {
		for _, move := range []bool{false, true} {
			for _, scenario := range []string{"owned refusal", "foreign successor", "successful rollback"} {
				foreign := scenario == "foreign successor"
				blocked := scenario == "owned refusal"
				t.Run(fmt.Sprint(kind, "/move=", move, "/", scenario), func(t *testing.T) {
					env := setupCopyIntentE2E(t, "review-artifact-failure")
					require.NoError(t, env.fs.Remove(env.multipart))
					if kind != "subtitle" {
						require.NoError(t, env.fs.Remove(env.subtitle))
					}
					targetDir := filepath.Join(env.dest, env.movie.ID)
					require.NoError(t, env.fs.MkdirAll(targetDir, 0755))
					target := filepath.Join(targetDir, env.movie.ID+".mp4")
					require.NoError(t, os.Link(env.source, target))
					fs := &recoveryDenyRollbackFS{Fs: env.fs, dir: targetDir}
					bytes := pr260PosterBytes(t)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "image/jpeg")
						_, _ = w.Write(bytes)
					}))
					defer server.Close()
					env.movie.Poster.PosterURL = server.URL + "/poster.jpg"
					orch := pr260RealApply(fs, &env.movie, organizer.MediaFormatConfig{PosterFormat: "poster.jpg"}, server.Client(), true)
					orch.revertLog = env.orch.revertLog
					orch.organizer = organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
					output := ""
					foreignBody := []byte("foreign bytes")
					fence := postPublishFence{movie: &env.movie, err: errors.New("fence failure"), after: func() {
						entries, e := afero.ReadDir(env.fs, targetDir)
						require.NoError(t, e)
						for _, entry := range entries {
							ext := filepath.Ext(entry.Name())
							if (kind == "subtitle" && ext == ".srt") || (kind == "nfo" && ext == ".nfo") || (kind == "poster" && ext == ".jpg") {
								output = filepath.Join(targetDir, entry.Name())
							}
						}
						require.NotEmpty(t, output)
						if foreign {
							foreignBody, e = afero.ReadFile(env.fs, output)
							require.NoError(t, e)
							require.NoError(t, env.fs.Rename(output, output+".saved"))
							require.NoError(t, afero.WriteFile(env.fs, output, foreignBody, 0644))
						} else if blocked {
							fs.armed = true
						}
					}}
					cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, move, organizer.LinkModeNone, false, false)
					cmd.PublicationFence = fence
					cmd.GenerateNFO = kind == "nfo"
					cmd.Download = kind == "poster"
					result, err := orch.Execute(t.Context(), cmd)
					require.Error(t, err)
					require.NotNil(t, result)
					fs.armed = false
					if blocked {
						require.False(t, result.PrePublication, "owned artifact rollback failure is not a no-op")
					}
					reopenPublicationRecoveryDB(t, env)
					_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
					require.NoError(t, err)
					if foreign {
						body, e := afero.ReadFile(env.fs, output)
						require.NoError(t, e, "foreign successor must survive Undo")
						require.Equal(t, string(foreignBody), string(body))
					} else {
						_, e := env.fs.Stat(output)
						require.True(t, os.IsNotExist(e), "owned output should be compensated")
					}
					require.FileExists(t, target)
				})
			}
		}
	}
}

func TestResidentPublicationMixedOwnForeignUndo(t *testing.T) {
	for _, kind := range []string{"subtitle"} {
		for _, move := range []bool{false, true} {
			for _, foreign := range []bool{true} {
				t.Run(fmt.Sprint(kind, "/move=", move, "/foreign=", foreign), func(t *testing.T) {
					env := setupCopyIntentE2E(t, "review-artifact-failure")
					require.NoError(t, env.fs.Remove(env.multipart))
					if kind != "subtitle" {
						require.NoError(t, env.fs.Remove(env.subtitle))
					}
					targetDir := filepath.Join(env.dest, env.movie.ID)
					require.NoError(t, env.fs.MkdirAll(targetDir, 0755))
					target := filepath.Join(targetDir, env.movie.ID+".mp4")
					require.NoError(t, os.Link(env.source, target))
					fs := &recoveryDenyRollbackFS{Fs: env.fs, dir: targetDir}
					bytes := pr260PosterBytes(t)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "image/jpeg")
						_, _ = w.Write(bytes)
					}))
					defer server.Close()
					env.movie.Poster.PosterURL = server.URL + "/poster.jpg"
					orch := pr260RealApply(fs, &env.movie, organizer.MediaFormatConfig{PosterFormat: "poster.jpg"}, server.Client(), true)
					orch.revertLog = env.orch.revertLog
					orch.organizer = organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
					output := ""
					nfoPath := ""
					foreignBody := []byte("foreign bytes")
					fence := postPublishFence{movie: &env.movie, err: errors.New("fence failure"), after: func() {
						entries, e := afero.ReadDir(env.fs, targetDir)
						require.NoError(t, e)
						for _, entry := range entries {
							ext := filepath.Ext(entry.Name())
							if ext == ".nfo" {
								nfoPath = filepath.Join(targetDir, entry.Name())
							}
							if (kind == "subtitle" && ext == ".srt") || (kind == "nfo" && ext == ".nfo") || (kind == "poster" && ext == ".jpg") {
								output = filepath.Join(targetDir, entry.Name())
							}
						}
						require.NotEmpty(t, output)
						if foreign {
							foreignBody, e = afero.ReadFile(env.fs, output)
							require.NoError(t, e)
							require.NoError(t, env.fs.Rename(output, output+".saved"))
							require.NoError(t, afero.WriteFile(env.fs, output, foreignBody, 0644))
							require.NotEmpty(t, nfoPath)
							fs.prefix = nfoPath
							fs.armed = true
						} else {
							fs.armed = true
						}
					}}
					cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, move, organizer.LinkModeNone, false, false)
					cmd.PublicationFence = fence
					cmd.GenerateNFO = true
					cmd.Download = kind == "poster"
					result, err := orch.Execute(t.Context(), cmd)
					require.Error(t, err)
					require.NotNil(t, result)
					fs.armed = false
					require.False(t, result.PrePublication, "owned NFO rollback failure must remain revertable")
					reopenPublicationRecoveryDB(t, env)
					_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
					require.NoError(t, err)
					if foreign {
						body, e := afero.ReadFile(env.fs, output)
						require.NoError(t, e, "foreign successor must survive Undo")
						require.Equal(t, string(foreignBody), string(body))
					} else {
						_, e := env.fs.Stat(output)
						require.True(t, os.IsNotExist(e), "owned output should be compensated")
					}
					require.FileExists(t, target)
					_, e := env.fs.Stat(nfoPath)
					require.True(t, os.IsNotExist(e), "own NFO must be compensated")
				})
			}
		}
	}
}
func TestResidentPublicationSwapAfterFailureBeforeUndo(t *testing.T) {
	for _, kind := range []string{"subtitle", "nfo", "poster"} {
		for _, move := range []bool{false, true} {
			for _, foreign := range []bool{false} {
				t.Run(fmt.Sprint(kind, "/move=", move, "/foreign=", foreign), func(t *testing.T) {
					env := setupCopyIntentE2E(t, "review-artifact-failure")
					require.NoError(t, env.fs.Remove(env.multipart))
					if kind != "subtitle" {
						require.NoError(t, env.fs.Remove(env.subtitle))
					}
					targetDir := filepath.Join(env.dest, env.movie.ID)
					require.NoError(t, env.fs.MkdirAll(targetDir, 0755))
					target := filepath.Join(targetDir, env.movie.ID+".mp4")
					require.NoError(t, os.Link(env.source, target))
					fs := &recoveryDenyRollbackFS{Fs: env.fs, dir: targetDir}
					bytes := pr260PosterBytes(t)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "image/jpeg")
						_, _ = w.Write(bytes)
					}))
					defer server.Close()
					env.movie.Poster.PosterURL = server.URL + "/poster.jpg"
					orch := pr260RealApply(fs, &env.movie, organizer.MediaFormatConfig{PosterFormat: "poster.jpg"}, server.Client(), true)
					orch.revertLog = env.orch.revertLog
					orch.organizer = organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
					output := ""
					foreignBody := []byte("foreign bytes")
					fence := postPublishFence{movie: &env.movie, err: errors.New("fence failure"), after: func() {
						entries, e := afero.ReadDir(env.fs, targetDir)
						require.NoError(t, e)
						for _, entry := range entries {
							ext := filepath.Ext(entry.Name())
							if (kind == "subtitle" && ext == ".srt") || (kind == "nfo" && ext == ".nfo") || (kind == "poster" && ext == ".jpg") {
								output = filepath.Join(targetDir, entry.Name())
							}
						}
						require.NotEmpty(t, output)
						if foreign {
							foreignBody, e = afero.ReadFile(env.fs, output)
							require.NoError(t, e)
							require.NoError(t, env.fs.Rename(output, output+".saved"))
							require.NoError(t, afero.WriteFile(env.fs, output, foreignBody, 0644))
						} else {
							fs.armed = true
						}
					}}
					cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, move, organizer.LinkModeNone, false, false)
					cmd.PublicationFence = fence
					cmd.GenerateNFO = kind == "nfo"
					cmd.Download = kind == "poster"
					result, err := orch.Execute(t.Context(), cmd)
					require.Error(t, err)
					require.NotNil(t, result)
					fs.armed = false
					foreignBody, err = afero.ReadFile(env.fs, output)
					require.NoError(t, err)
					require.NoError(t, env.fs.Rename(output, output+".saved"))
					require.NoError(t, afero.WriteFile(env.fs, output, foreignBody, 0644))
					foreign = true
					if !foreign {
						require.False(t, result.PrePublication, "owned artifact rollback failure is not a no-op")
					}
					t.Logf("recovery ledger: %+v", p3Ledger(t, env.repo, result.OperationID))
					reopenPublicationRecoveryDB(t, env)
					_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
					require.NoError(t, err)
					if foreign {
						body, e := afero.ReadFile(env.fs, output)
						require.NoError(t, e, "foreign successor must survive Undo")
						require.Equal(t, string(foreignBody), string(body))
					} else {
						_, e := env.fs.Stat(output)
						require.True(t, os.IsNotExist(e), "owned output should be compensated")
					}
					require.FileExists(t, target)
				})
			}
		}
	}
}

func TestResidentPublicationActualUnlinkFailureUndo(t *testing.T) {
	for _, kind := range []string{"subtitle", "nfo", "poster"} {
		for _, move := range []bool{false} {
			for _, foreign := range []bool{false} {
				t.Run(fmt.Sprint(kind, "/move=", move, "/foreign=", foreign), func(t *testing.T) {
					env := setupCopyIntentE2E(t, "review-artifact-failure")
					require.NoError(t, env.fs.Remove(env.multipart))
					if kind != "subtitle" {
						require.NoError(t, env.fs.Remove(env.subtitle))
					}
					targetDir := filepath.Join(env.dest, env.movie.ID)
					require.NoError(t, env.fs.MkdirAll(targetDir, 0755))
					target := filepath.Join(targetDir, env.movie.ID+".mp4")
					require.NoError(t, os.Link(env.source, target))
					fs := &recoveryDenyRollbackFS{Fs: env.fs, dir: targetDir, removeFault: true}
					bytes := pr260PosterBytes(t)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "image/jpeg")
						_, _ = w.Write(bytes)
					}))
					defer server.Close()
					env.movie.Poster.PosterURL = server.URL + "/poster.jpg"
					orch := pr260RealApply(fs, &env.movie, organizer.MediaFormatConfig{PosterFormat: "poster.jpg"}, server.Client(), true)
					orch.revertLog = env.orch.revertLog
					orch.organizer = organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
					output := ""
					foreignBody := []byte("foreign bytes")
					fence := postPublishFence{movie: &env.movie, err: errors.New("fence failure"), after: func() {
						entries, e := afero.ReadDir(env.fs, targetDir)
						require.NoError(t, e)
						for _, entry := range entries {
							ext := filepath.Ext(entry.Name())
							if (kind == "subtitle" && ext == ".srt") || (kind == "nfo" && ext == ".nfo") || (kind == "poster" && ext == ".jpg") {
								output = filepath.Join(targetDir, entry.Name())
							}
						}
						require.NotEmpty(t, output)
						if foreign {
							foreignBody, e = afero.ReadFile(env.fs, output)
							require.NoError(t, e)
							require.NoError(t, env.fs.Rename(output, output+".saved"))
							require.NoError(t, afero.WriteFile(env.fs, output, foreignBody, 0644))
						} else {
							fs.armed = true
						}
					}}
					cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, move, organizer.LinkModeNone, false, false)
					cmd.PublicationFence = fence
					cmd.GenerateNFO = kind == "nfo"
					cmd.Download = kind == "poster"
					result, err := orch.Execute(t.Context(), cmd)
					require.Error(t, err)
					require.NotNil(t, result)
					fs.armed = false
					require.Positive(t, fs.removals, "actual rollback unlink reached")
					if !foreign {
						require.False(t, result.PrePublication, "owned artifact rollback failure is not a no-op")
					}
					t.Logf("recovery ledger: %+v", p3Ledger(t, env.repo, result.OperationID))
					reopenPublicationRecoveryDB(t, env)
					_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
					require.NoError(t, err)
					if foreign {
						body, e := afero.ReadFile(env.fs, output)
						require.NoError(t, e, "foreign successor must survive Undo")
						require.Equal(t, string(foreignBody), string(body))
					} else {
						_, e := env.fs.Stat(output)
						require.True(t, os.IsNotExist(e), "owned output should be compensated")
					}
					require.FileExists(t, target)
				})
			}
		}
	}
}

func TestResidentPublicationCompensatedOutputNoop(t *testing.T) {
	for _, kind := range []string{"subtitle", "nfo", "poster"} {
		for _, move := range []bool{false, true} {
			for _, foreign := range []bool{false} {
				t.Run(fmt.Sprint(kind, "/move=", move, "/foreign=", foreign), func(t *testing.T) {
					env := setupCopyIntentE2E(t, "review-artifact-failure")
					require.NoError(t, env.fs.Remove(env.multipart))
					if kind != "subtitle" {
						require.NoError(t, env.fs.Remove(env.subtitle))
					}
					targetDir := filepath.Join(env.dest, env.movie.ID)
					require.NoError(t, env.fs.MkdirAll(targetDir, 0755))
					target := filepath.Join(targetDir, env.movie.ID+".mp4")
					require.NoError(t, os.Link(env.source, target))
					fs := &recoveryDenyRollbackFS{Fs: env.fs, dir: targetDir}
					bytes := pr260PosterBytes(t)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "image/jpeg")
						_, _ = w.Write(bytes)
					}))
					defer server.Close()
					env.movie.Poster.PosterURL = server.URL + "/poster.jpg"
					orch := pr260RealApply(fs, &env.movie, organizer.MediaFormatConfig{PosterFormat: "poster.jpg"}, server.Client(), true)
					orch.revertLog = env.orch.revertLog
					orch.organizer = organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
					output := ""
					foreignBody := []byte("foreign bytes")
					fence := postPublishFence{movie: &env.movie, err: errors.New("fence failure"), after: func() {
						entries, e := afero.ReadDir(env.fs, targetDir)
						require.NoError(t, e)
						for _, entry := range entries {
							ext := filepath.Ext(entry.Name())
							if (kind == "subtitle" && ext == ".srt") || (kind == "nfo" && ext == ".nfo") || (kind == "poster" && ext == ".jpg") {
								output = filepath.Join(targetDir, entry.Name())
							}
						}
						require.NotEmpty(t, output)
						if foreign {
							foreignBody, e = afero.ReadFile(env.fs, output)
							require.NoError(t, e)
							require.NoError(t, env.fs.Rename(output, output+".saved"))
							require.NoError(t, afero.WriteFile(env.fs, output, foreignBody, 0644))
						} else {
							fs.armed = false
						}
					}}
					cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, move, organizer.LinkModeNone, false, false)
					cmd.PublicationFence = fence
					cmd.GenerateNFO = kind == "nfo"
					cmd.Download = kind == "poster"
					result, err := orch.Execute(t.Context(), cmd)
					require.Error(t, err)
					require.NotNil(t, result)
					fs.armed = false
					if !foreign {
						require.True(t, result.PrePublication, "successful compensation should be no-op")
					}
					t.Logf("recovery ledger: %+v", p3Ledger(t, env.repo, result.OperationID))
					reopenPublicationRecoveryDB(t, env)
					_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
					require.NoError(t, err)
					if foreign {
						body, e := afero.ReadFile(env.fs, output)
						require.NoError(t, e, "foreign successor must survive Undo")
						require.Equal(t, string(foreignBody), string(body))
					} else {
						_, e := env.fs.Stat(output)
						require.True(t, os.IsNotExist(e), "owned output should be compensated")
					}
					require.FileExists(t, target)
				})
			}
		}
	}
}

func reopenPublicationRecoveryDB(t *testing.T, env *copyIntentE2EEnv) {
	t.Helper()
	var rows []struct {
		Name string
		File string
	}
	require.NoError(t, env.db.Raw("PRAGMA database_list").Scan(&rows).Error)
	file := ""
	for _, r := range rows {
		if r.Name == "main" {
			file = r.File
		}
	}
	require.NotEmpty(t, file)
	require.NoError(t, env.db.Close())
	fresh, err := database.New(&database.Config{Type: "sqlite", DSN: file, LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = fresh.Close() })
	env.db = fresh
	env.repo = database.NewBatchFileOperationRepository(fresh)
}

func TestResidentPublicationWeakProofNotReportedSuccess(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(fmt.Sprint(move), func(t *testing.T) {
			env := setupCopyIntentE2E(t, "review-weak-recovery")
			output := filepath.Join(t.TempDir(), "owned.srt")
			require.NoError(t, afero.WriteFile(env.fs, output, []byte("retain"), 0600))
			proof := models.DeleteEntry{Path: output, RecoveryUnproven: true}
			ledger := models.GeneratedFilesJSON{PrimaryResident: true}
			typ := models.OperationTypeCopy
			if move {
				typ = models.OperationTypeMove
				ledger.MoveBack = []models.FileMove{{OriginalPath: output + ".original", NewPath: output, Proof: &proof}}
			} else {
				ledger.PlannedDeletes = []models.DeleteEntry{proof}
			}
			row := &models.BatchFileOperation{BatchJobID: env.jobID, MovieID: env.movie.ID, OriginalPath: env.source, OperationType: typ, RevertStatus: models.RevertStatusFailed, GeneratedFiles: models.MarshalLedgerJSON(ledger)}
			require.NoError(t, env.repo.Create(t.Context(), row))
			reopenPublicationRecoveryDB(t, env)
			undone, err := history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
			require.NoError(t, err)
			require.Zero(t, undone.Succeeded, "retained unsupported proof must not report successful recovery")
			require.Equal(t, 1, undone.Failed)
			saved, err := env.repo.FindByID(t.Context(), row.ID)
			require.NoError(t, err)
			require.Equal(t, models.RevertStatusFailed, saved.RevertStatus)
			require.FileExists(t, output)
		})
	}
}
func TestResidentPublicationSamePayloadLinkRetained(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(fmt.Sprint(move), func(t *testing.T) {
			env := setupCopyIntentE2E(t, "review-weak-recovery")
			output := filepath.Join(t.TempDir(), "owned.srt")
			if err := os.Symlink("same-target", output); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			// Replace the observed link with a distinct same-payload entry.
			require.NoError(t, os.Rename(output, output+".saved"))
			require.NoError(t, os.Symlink("same-target", output))
			proof := models.DeleteEntry{Path: output, RecoveryUnproven: true}
			ledger := models.GeneratedFilesJSON{PrimaryResident: true}
			typ := models.OperationTypeCopy
			if move {
				typ = models.OperationTypeMove
				ledger.MoveBack = []models.FileMove{{OriginalPath: output + ".original", NewPath: output, Proof: &proof}}
			} else {
				ledger.PlannedDeletes = []models.DeleteEntry{proof}
			}
			row := &models.BatchFileOperation{BatchJobID: env.jobID, MovieID: env.movie.ID, OriginalPath: env.source, OperationType: typ, RevertStatus: models.RevertStatusFailed, GeneratedFiles: models.MarshalLedgerJSON(ledger)}
			require.NoError(t, env.repo.Create(t.Context(), row))
			reopenPublicationRecoveryDB(t, env)
			undone, err := history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
			require.NoError(t, err)
			require.Zero(t, undone.Succeeded, "retained unsupported proof must not report successful recovery")
			require.Equal(t, 1, undone.Failed)
			saved, err := env.repo.FindByID(t.Context(), row.ID)
			require.NoError(t, err)
			require.Equal(t, models.RevertStatusFailed, saved.RevertStatus)
			target, err := os.Readlink(output)
			require.NoError(t, err)
			require.Equal(t, "same-target", target)
		})
	}
}

func TestResidentPublicationUnarmedForeignMovedSubtitleRetained(t *testing.T) {
	env := setupCopyIntentE2E(t, "review-unarmed-foreign")
	require.NoError(t, env.fs.Remove(env.multipart))
	org := organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	targetDir := filepath.Join(env.dest, env.movie.ID)
	require.NoError(t, env.fs.MkdirAll(targetDir, 0755))
	primary := filepath.Join(targetDir, env.movie.ID+".mp4")
	require.NoError(t, os.Link(env.source, primary))
	output := ""
	var foreign os.FileInfo
	env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: org, afterExecute: func(_ *organizer.OrganizePlan, result *organizer.OrganizeResult) {
		for _, sr := range result.Subtitles {
			if sr.Moved {
				output = sr.NewPath
				body, err := afero.ReadFile(env.fs, output)
				require.NoError(t, err)
				require.NoError(t, env.fs.Rename(output, output+".saved"))
				require.NoError(t, afero.WriteFile(env.fs, output, body, 0644))
				foreign, err = env.fs.Stat(output)
				require.NoError(t, err)
			}
		}
	}}
	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false)
	result, err := env.orch.Execute(t.Context(), cmd)
	require.Error(t, err)
	require.NotEmpty(t, output)
	t.Logf("error=%v ledger=%+v", err, p3Ledger(t, env.repo, result.OperationID))
	reopenPublicationRecoveryDB(t, env)
	_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
	require.NoError(t, err)
	now, err := env.fs.Stat(output)
	require.NoError(t, err, "unarmed foreign successor must remain at target")
	require.True(t, os.SameFile(foreign, now))
	require.FileExists(t, primary)
}

func TestResidentPublicationMissingMoveProofRetainsRetryable(t *testing.T) {
	env := setupCopyIntentE2E(t, "missing-move-proof")
	require.NoError(t, env.fs.Remove(env.multipart))
	org := organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	dir := filepath.Join(env.dest, env.movie.ID)
	require.NoError(t, env.fs.MkdirAll(dir, 0755))
	require.NoError(t, os.Link(env.source, filepath.Join(dir, env.movie.ID+".mp4")))
	output := ""
	env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: org, afterExecute: func(_ *organizer.OrganizePlan, result *organizer.OrganizeResult) {
		for i, sr := range result.Subtitles {
			if sr.Moved {
				output = sr.NewPath
				result.Subtitles[i].InstalledIdentity = nil
			}
		}
	}}
	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false)
	result, err := env.orch.Execute(t.Context(), cmd)
	require.Error(t, err)
	require.NotNil(t, result)
	require.NotEmpty(t, output)
	ledger := p3Ledger(t, env.repo, result.OperationID)
	require.Len(t, ledger.MoveBack, 1)
	require.True(t, ledger.MoveBack[0].Proof.RecoveryUnproven)
	reopenPublicationRecoveryDB(t, env)
	undone, err := history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
	require.NoError(t, err)
	require.Zero(t, undone.Succeeded)
	require.Equal(t, 1, undone.Failed)
	require.FileExists(t, output)
}

func TestReplacementBusyControlNames(t *testing.T) {
	token := "0123456789abcdef0123456789abcdef"
	cases := []struct {
		name    string
		control bool
	}{
		{"fanart.jpg.dlbusy", true}, {"fanart.jpg.dlbusy.takeover-123-abcd", true},
		{"fanart.jpg.dlbusy.quarantine-123-0", true}, {"fanart.jpg.dlbusy.takeover-123-ffffffffffffffff", true},
		{"fanart.jpg.dlbusy.vac." + token, true}, {"fanart.jpg.dlbusy.takeover-123-abcd.vac." + token, true},
		{"fanart.jpg.dlbusy.quarantine-123-abcd.vac." + token + ".vac." + token, true},
		{"FANART.JPG.DLBUSY.TAKEOVER-123-ABCD.VAC." + strings.ToUpper(token), true},
		{"movie.dlbusy.nfo", false}, {"movie.dlbusy.mp4", false}, {"movie.dlbusy.fanart.jpg", false},
		{"movie.dlbusy.takeover-123-abcd.nfo", false}, {"movie.dlbusy.quarantine-123-abcd.jpg", false},
		{"movie.dlbusy.takeover-pid-abcd", false}, {"movie.dlbusy.takeover-0-abcd", false},
		{"movie.dlbusy.takeover-001-abcd", false}, {"movie.dlbusy.takeover-123-abcdef12345678901", false},
		{"movie.dlbusy.quarantine-123-xyz", false}, {"movie.dlbusy.takeover-123-abcd.trailing", false},
		{"movie.dlbusy.vac.001", false}, {"movie.dlbusy.vac." + token + ".nfo", false},
		{"movie.dlbusy-reference.txt", false}, {"日本語.dlbusy.metadata.nfo", false}, {"", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, tc.control, stagedBusyReservation(tc.name)) })
	}
}

type reservationNameCaptureFS struct {
	afero.Fs
	names        []string
	marker       string
	foreignToken string
}

func (f *reservationNameCaptureFS) OpenFile(path string, flags int, mode os.FileMode) (afero.File, error) {
	if flags&os.O_EXCL != 0 {
		f.names = append(f.names, path)
	}
	return f.Fs.OpenFile(path, flags, mode)
}
func (f *reservationNameCaptureFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	return f.Fs.(afero.Lstater).LstatIfPossible(path)
}
func (f *reservationNameCaptureFS) Rename(oldPath, newPath string) error {
	if err := f.Fs.Rename(oldPath, newPath); err != nil {
		return err
	}
	if oldPath == f.marker && f.foreignToken != "" {
		token := f.foreignToken
		f.foreignToken = ""
		if err := afero.WriteFile(f.Fs, newPath, []byte(token), 0o600); err != nil {
			return err
		}
		return afero.WriteFile(f.Fs, oldPath, []byte(token), 0o600)
	}
	return nil
}

func TestReplacementBusyControlNamesMatchProducers(t *testing.T) {
	base := afero.NewOsFs()
	root := t.TempDir()
	foreignRelease, foreignToken, err := fsutil.AcquireReplacementBusyEx(base, filepath.Join(root, "foreign"))
	require.NoError(t, err)
	defer foreignRelease()
	fs := &reservationNameCaptureFS{Fs: base}
	for _, artifact := range []string{"movie.dlbusy.nfo", "日本語.dlbusy.fanart.jpg", "MOVIE.MP4"} {
		for i := 0; i < 16; i++ {
			destination := filepath.Join(root, artifact)
			release, err := fsutil.AcquireReplacementBusy(fs, destination)
			require.NoError(t, err)
			release()
			fs.marker = fsutil.ReplacementBusyPath(destination)
			fs.foreignToken = foreignToken
			require.NoError(t, afero.WriteFile(base, fs.marker, []byte("pid=999999999,time=1"), 0o600))
			_, err = fsutil.AcquireReplacementBusy(fs, destination)
			require.ErrorIs(t, err, fsutil.ErrReplacementBusy)
			require.NoError(t, base.Remove(fs.marker))
			fs.marker = ""
		}
	}
	require.NotEmpty(t, fs.names)
	takeoverSeen, quarantineSeen, vacuumSeen := false, false, false
	for _, generated := range fs.names {
		name := filepath.Base(generated)
		require.True(t, stagedBusyReservation(name), name)
		require.True(t, stagedBusyReservation(strings.ToUpper(name)), name)
		for _, extension := range []string{".nfo", ".jpg", ".mp4", ".srt"} {
			require.False(t, stagedBusyReservation(name+extension), name+extension)
		}
		takeoverSeen = takeoverSeen || strings.Contains(name, ".takeover-")
		quarantineSeen = quarantineSeen || strings.Contains(name, ".quarantine-")
		vacuumSeen = vacuumSeen || strings.Contains(name, ".vac.")
	}
	require.True(t, takeoverSeen)
	require.True(t, quarantineSeen)
	require.True(t, vacuumSeen)
}

func FuzzReplacementBusyControlNamesPreserveArtifactExtensions(f *testing.F) {
	for _, seed := range []string{"movie", "movie.dlbusy", "movie.dlbusy.takeover-123-abcd", "movie.dlbusy.quarantine-123-abcd", "MOVIE.DLBUSY", "日本語.dlbusy", "movie.dlbusy.vac.0123456789abcdef0123456789abcdef"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, name string) {
		for _, extension := range []string{".nfo", ".jpg", ".mp4", ".srt"} {
			require.False(t, stagedBusyReservation(name+extension))
		}
	})
}

type artifactAliasProbeFS struct {
	afero.Fs
	probe func(string) (os.FileInfo, bool, error)
}

func (f *artifactAliasProbeFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	return f.probe(path)
}

func TestArtifactStageResidentAliasProof(t *testing.T) {
	for _, kind := range []string{"hardlink", "no lstat capability", "source lookup error", "source followed", "source weak", "source directory", "source symlink", "target lookup error", "target followed", "target weak", "target symlink", "different inode same metadata", "source replaced after target", "source recheck error", "source recheck followed"} {
		t.Run(kind, func(t *testing.T) {
			base := afero.NewOsFs()
			dir := t.TempDir()
			source, target := filepath.Join(dir, "source.mkv"), filepath.Join(dir, "target.mkv")
			require.NoError(t, afero.WriteFile(base, source, []byte("video"), 0644))
			require.NoError(t, os.Link(source, target))
			original, err := os.Lstat(source)
			require.NoError(t, err)
			identity := captureArtifactSourceIdentity(base, source, original)
			require.True(t, identity.hasDevIno, "native files must expose eager strong identity")
			switch kind {
			case "source directory":
				require.NoError(t, base.Remove(source))
				require.NoError(t, base.Mkdir(source, 0755))
			case "source symlink", "target symlink":
				path, referent := target, source
				if kind == "source symlink" {
					path, referent = source, target
				}
				require.NoError(t, base.Remove(path))
				if err := os.Symlink(referent, path); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			case "different inode same metadata":
				require.NoError(t, base.Remove(target))
				require.NoError(t, afero.WriteFile(base, target, []byte("video"), original.Mode().Perm()))
				require.NoError(t, base.Chtimes(target, original.ModTime(), original.ModTime()))
			}
			visits := 0
			fs := &artifactAliasProbeFS{Fs: base}
			fs.probe = func(path string) (os.FileInfo, bool, error) {
				if path == source {
					visits++
					if kind == "source lookup error" || (kind == "source recheck error" && visits == 2) {
						return nil, true, os.ErrPermission
					}
				} else if kind == "target lookup error" {
					return nil, true, os.ErrPermission
				}
				info, didLstat, err := base.(afero.Lstater).LstatIfPossible(path)
				if (path == source && kind == "source followed") || (path == target && kind == "target followed") || (path == source && visits == 2 && kind == "source recheck followed") {
					didLstat = false
				}
				if (path == source && kind == "source weak") || (path == target && kind == "target weak") {
					info = weakIdentityInfo{info}
				}
				if path == target && kind == "source replaced after target" {
					require.NoError(t, base.Rename(source, source+".old"))
					require.NoError(t, afero.WriteFile(base, source, []byte("video"), original.Mode().Perm()))
					require.NoError(t, base.Chtimes(source, original.ModTime(), original.ModTime()))
				}
				return info, didLstat, err
			}
			var probe afero.Fs = fs
			if kind == "no lstat capability" {
				probe = struct{ afero.Fs }{base}
			}
			require.Equal(t, kind == "hardlink", artifactSameRegularFile(probe, source, target))
		})
	}
}

type publicationFenceWorkflowStub struct {
	cmd ApplyCmd
}

func (s *publicationFenceWorkflowStub) Execute(_ context.Context, cmd ApplyCmd) (*ApplyResult, error) {
	s.cmd = cmd
	return &ApplyResult{Movie: cmd.Movie}, nil
}

func (*publicationFenceWorkflowStub) planDuplicatePriming(context.Context, ApplyCmd) (organizer.DuplicatePriming, error) {
	return organizer.DuplicatePriming{}, nil
}

type publicationFenceStub struct{}

func (*publicationFenceStub) WithApplyPublicationFence(context.Context, string, int64, func(*models.Movie) error) error {
	return nil
}

func TestWorkflowApplyCarriesPublicationFencePR260(t *testing.T) {
	fencer := &publicationFenceStub{}
	orchestrator := &publicationFenceWorkflowStub{}
	wf := &Workflow{apply: orchestrator}
	movie := &models.Movie{ID: "PR260-WIRING", ContentID: "pr260-wiring"}

	_, err := wf.Apply(context.Background(), ApplyCmd{Movie: movie, PublicationFence: fencer})
	require.NoError(t, err)
	require.Same(t, fencer, orchestrator.cmd.PublicationFence)
}

func TestPublicationRecoveryReconcilesOnlyManagedClaims(t *testing.T) {
	ledger := models.GeneratedFilesJSON{Delete: []string{"/managed", "/other"}, PlannedDeletes: []models.DeleteEntry{{Path: "/managed"}, {Path: "/other"}}, MoveBack: []models.FileMove{{NewPath: "/managed"}, {NewPath: "/other"}}}
	proof := models.DeleteEntry{Path: "/owned", IdentityPinned: true}
	next := reconcilePublicationRecovery(ledger, &models.PublicationRecovery{Managed: []string{"/managed"}, Deletes: []models.DeleteEntry{proof}, Moves: []models.FileMove{{NewPath: "/moved", Proof: &proof}}})
	require.Equal(t, []string{"/other"}, next.Delete)
	require.Len(t, next.PlannedDeletes, 2)
	require.Equal(t, "/other", next.PlannedDeletes[0].Path)
	require.Len(t, next.MoveBack, 2)
	require.Equal(t, "/other", next.MoveBack[0].NewPath)
	_, _, _, err := completionLedgerMergeOpt("invalid", "invalid", "", true, &models.PublicationRecovery{})
	require.Error(t, err)
}

func TestSharedArtifactCoordinatorIdenticalGenericPaths(t *testing.T) {
	for _, name := range []string{"movie.nfo", "poster.jpg", "trailer.mp4"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), name)
			coordinator := NewSharedArtifactCoordinator([]string{"part-1", "part-2"})
			first, err := coordinator.Claim(t.Context(), path, "same", "part-1")
			require.NoError(t, err)
			require.True(t, first.OwnsPublication())

			result := make(chan struct {
				claim SharedArtifactClaim
				err   error
			}, 1)
			go func() {
				claim, err := coordinator.Claim(t.Context(), path, "same", "part-2")
				result <- struct {
					claim SharedArtifactClaim
					err   error
				}{claim, err}
			}()
			coordinator.Complete(first, SharedArtifactPublished)
			got := <-result
			require.NoError(t, got.err)
			require.False(t, got.claim.OwnsPublication())
			coordinator.Done("part-1")
			coordinator.Done("part-2")
		})
	}
}

func TestSharedArtifactCoordinatorConflictFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fanart.jpg")
	coordinator := NewSharedArtifactCoordinator([]string{"part-1", "part-2"})
	first, err := coordinator.Claim(t.Context(), path, "first", "part-1")
	require.NoError(t, err)
	require.True(t, first.OwnsPublication())
	coordinator.Complete(first, SharedArtifactPublished)
	claim, err := coordinator.Claim(t.Context(), path, "different", "part-2")
	require.False(t, claim.OwnsPublication())
	require.ErrorContains(t, err, "content conflict")
}

func TestSharedArtifactCoordinatorPromotesAfterOwnerFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cover.jpg")
	coordinator := NewSharedArtifactCoordinator([]string{"part-1", "part-2"})
	first, err := coordinator.Claim(t.Context(), path, "same", "part-1")
	require.NoError(t, err)
	require.True(t, first.OwnsPublication())

	result := make(chan struct {
		claim SharedArtifactClaim
		err   error
	}, 1)
	go func() {
		claim, err := coordinator.Claim(t.Context(), path, "same", "part-2")
		result <- struct {
			claim SharedArtifactClaim
			err   error
		}{claim, err}
	}()
	coordinator.Complete(first, SharedArtifactSafeToPromote)
	coordinator.Done("part-1")
	got := <-result
	require.NoError(t, got.err)
	require.True(t, got.claim.OwnsPublication())
	coordinator.Complete(got.claim, SharedArtifactPublished)
}

func TestSharedArtifactCoordinatorPoisonFailsAllWaitersClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.nfo")
	coordinator := NewSharedArtifactCoordinator([]string{"part-1", "part-2", "part-3"})
	owner, err := coordinator.Claim(t.Context(), path, "same", "part-1")
	require.NoError(t, err)
	require.True(t, owner.OwnsPublication())

	waiter := make(chan error, 1)
	go func() {
		_, claimErr := coordinator.Claim(t.Context(), path, "same", "part-2")
		waiter <- claimErr
	}()
	coordinator.Complete(owner, SharedArtifactPoisoned)
	require.ErrorContains(t, <-waiter, "poisoned")

	_, err = coordinator.Claim(t.Context(), path, "same", "part-3")
	require.ErrorContains(t, err, "poisoned")
	coordinator.Done("part-1")
	coordinator.Done("part-2")
	coordinator.Done("part-3")
}

func TestSharedArtifactCoordinatorIncompleteOwnerPoisonsBucket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.nfo")
	coordinator := NewSharedArtifactCoordinator([]string{"part-1", "part-2"})
	owner, err := coordinator.Claim(t.Context(), path, "same", "part-1")
	require.NoError(t, err)
	require.True(t, owner.OwnsPublication())
	coordinator.Done("part-1")

	_, err = coordinator.Claim(t.Context(), path, "same", "part-2")
	require.ErrorContains(t, err, "poisoned")
	coordinator.Done("part-2")
}

func TestSharedArtifactCoordinatorCancellationIsBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.nfo")
	coordinator := NewSharedArtifactCoordinator([]string{"part-1", "part-2"})
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		close(started)
		_, err := coordinator.Claim(ctx, path, "same", "part-2")
		result <- err
	}()
	<-started
	cancel()
	require.ErrorIs(t, <-result, context.Canceled)
	coordinator.Done("part-2")
	claim, err := coordinator.Claim(t.Context(), path, "same", "part-1")
	require.NoError(t, err)
	require.True(t, claim.OwnsPublication())
}

func TestSharedArtifactCoordinatorStressExactlyOneOwner(t *testing.T) {
	for iteration := 0; iteration < 100; iteration++ {
		const count = 32
		contenders := make([]string, count)
		for i := range contenders {
			contenders[i] = fmt.Sprintf("part-%03d", i)
		}
		coordinator := NewSharedArtifactCoordinator(contenders)
		path := filepath.Join(t.TempDir(), "screens", "shared.jpg")
		var owners atomic.Int64
		var wg sync.WaitGroup
		start := make(chan struct{})
		for _, contender := range contenders {
			contender := contender
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer coordinator.Done(contender)
				<-start
				claim, err := coordinator.Claim(t.Context(), path, "same", contender)
				require.NoError(t, err)
				if claim.OwnsPublication() {
					owners.Add(1)
					coordinator.Complete(claim, SharedArtifactPublished)
				}
			}()
		}
		close(start)
		wg.Wait()
		require.Equal(t, int64(1), owners.Load())
		require.Empty(t, coordinator.paths)
		require.Empty(t, coordinator.rank)
		require.Empty(t, coordinator.done)
		require.Nil(t, coordinator.resolver)
	}
}

func TestSharedArtifactCoordinatorDefensiveLifecycle(t *testing.T) {
	var nilCoordinator *SharedArtifactCoordinator
	claim, err := nilCoordinator.Claim(t.Context(), "unused", "digest", "part")
	require.NoError(t, err)
	require.True(t, claim.OwnsPublication())
	nilCoordinator.Complete(claim, SharedArtifactPublished)
	nilCoordinator.Done("part")

	path := filepath.Join(t.TempDir(), "movie.nfo")
	coordinator := NewSharedArtifactCoordinator([]string{"part-1", "part-2"})
	claim, err = coordinator.Claim(t.Context(), path, "first", "unknown")
	require.False(t, claim.OwnsPublication())
	require.ErrorContains(t, err, "not registered")

	absFailure := NewSharedArtifactCoordinator([]string{"part"})
	absFailure.absolute = func(string) (string, error) { return "", errors.New("cwd unavailable") }
	_, err = absFailure.Claim(t.Context(), path, "first", "part")
	require.ErrorContains(t, err, "canonicalize shared artifact destination")

	first, err := coordinator.Claim(t.Context(), path, "first", "part-1")
	require.NoError(t, err)
	require.True(t, first.OwnsPublication())
	claim, err = coordinator.Claim(t.Context(), path, "first", "part-1")
	require.NoError(t, err)
	require.True(t, claim.OwnsPublication())
	claim, err = coordinator.Claim(t.Context(), path, "changed", "part-1")
	require.False(t, claim.OwnsPublication())
	require.ErrorContains(t, err, "changed content")

	coordinator.Complete(SharedArtifactClaim{}, SharedArtifactPublished)
	coordinator.Complete(first, SharedArtifactPublished)
	coordinator.Complete(first, SharedArtifactPublished) // stale completion cannot republish
	coordinator.Done("unknown")
	coordinator.Done("part-1")
	claim, err = coordinator.Claim(t.Context(), path, "first", "part-1")
	require.ErrorContains(t, err, "already done")
	coordinator.Done("part-1")
	second, err := coordinator.Claim(t.Context(), path, "first", "part-2")
	require.NoError(t, err)
	require.False(t, second.OwnsPublication())
	claim, err = coordinator.Claim(t.Context(), path, "first", "part-2")
	require.NoError(t, err)
	require.False(t, claim.OwnsPublication())
}

func TestSharedArtifactCoordinatorRetiredWaitFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.nfo")
	coordinator := NewSharedArtifactCoordinator([]string{"part-1", "part-2"})
	first, err := coordinator.Claim(t.Context(), path, "same", "part-1")
	require.NoError(t, err)
	require.True(t, first.OwnsPublication())

	result := make(chan error, 1)
	go func() {
		_, claimErr := coordinator.Claim(t.Context(), path, "same", "part-2")
		result <- claimErr
	}()
	require.Eventually(t, func() bool {
		coordinator.mu.Lock()
		defer coordinator.mu.Unlock()
		bucket := coordinator.paths[first.key]
		return bucket != nil && bucket.candidates["part-2"] == "same"
	}, time.Second, time.Millisecond)

	coordinator.mu.Lock()
	delete(coordinator.paths, first.key)
	close(coordinator.changed)
	coordinator.changed = make(chan struct{})
	coordinator.mu.Unlock()

	require.ErrorContains(t, <-result, "retired before completion")
	coordinator.Done("part-1")
	coordinator.Done("part-2")
}

func TestSharedArtifactCoordinatorWindowsExistingCaseAndSeparatorAliasesShareBucket(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires the Windows runtime and its case-insensitive temporary filesystem")
	}

	root := t.TempDir()
	directory := filepath.Join(root, "Library")
	require.NoError(t, os.Mkdir(directory, 0o755))
	firstPath := filepath.Join(directory, "Poster.jpg")
	require.NoError(t, os.WriteFile(firstPath, []byte("poster"), 0o600))
	secondPath := filepath.ToSlash(filepath.Join(root, "library", "poster.JPG"))
	_, err := os.Stat(secondPath)
	require.NoError(t, err, "both spellings must resolve to the existing file before testing coordination")

	coordinator := NewSharedArtifactCoordinator([]string{"part-1", "part-2"})
	first, err := coordinator.Claim(t.Context(), firstPath, "same", "part-1")
	require.NoError(t, err)
	require.True(t, first.OwnsPublication())
	coordinator.Complete(first, SharedArtifactPublished)
	coordinator.Done("part-1")
	require.Len(t, coordinator.paths, 1)

	second, err := coordinator.Claim(t.Context(), secondPath, "same", "part-2")
	require.NoError(t, err)
	require.False(t, second.OwnsPublication(), "the case-and-separator alias must consume the existing publication")
	require.Equal(t, first.key, second.key, "the default resolver must derive one destination bucket")
	require.Len(t, coordinator.paths, 1)
	coordinator.Done("part-2")
	require.Empty(t, coordinator.paths)
}

func TestSharedArtifactCoordinatorPOSIXExistingPathSemantics(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX path semantics")
	}

	t.Run("literal backslash is a distinct filename", func(t *testing.T) {
		root := t.TempDir()
		directory := filepath.Join(root, "library")
		require.NoError(t, os.Mkdir(directory, 0o755))
		slashPath := filepath.Join(directory, "poster.jpg")
		backslashPath := filepath.Join(root, `library\poster.jpg`)
		require.NoError(t, os.WriteFile(slashPath, []byte("slash"), 0o600))
		require.NoError(t, os.WriteFile(backslashPath, []byte("backslash"), 0o600))

		coordinator := NewSharedArtifactCoordinator([]string{"part-1", "part-2"})
		first, err := coordinator.Claim(t.Context(), slashPath, "same", "part-1")
		require.NoError(t, err)
		require.True(t, first.OwnsPublication())
		coordinator.Complete(first, SharedArtifactPublished)
		coordinator.Done("part-1")

		second, err := coordinator.Claim(t.Context(), backslashPath, "same", "part-2")
		require.NoError(t, err)
		require.True(t, second.OwnsPublication(), "a POSIX literal backslash must not become a separator")
		require.NotEqual(t, first.key, second.key)
		require.Len(t, coordinator.paths, 2)
		coordinator.Complete(second, SharedArtifactPublished)
		coordinator.Done("part-2")
	})

	t.Run("case-distinct files use distinct buckets", func(t *testing.T) {
		root := t.TempDir()
		upper := filepath.Join(root, "Poster.jpg")
		lower := filepath.Join(root, "poster.jpg")
		require.NoError(t, os.WriteFile(upper, []byte("upper"), 0o600))
		file, err := os.OpenFile(lower, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			t.Skip("the POSIX host filesystem is case-insensitive; Windows-style alias coverage exercises that posture")
		}
		require.NoError(t, err)
		require.NoError(t, file.Close())

		coordinator := NewSharedArtifactCoordinator([]string{"part-1", "part-2"})
		first, err := coordinator.Claim(t.Context(), upper, "same", "part-1")
		require.NoError(t, err)
		require.True(t, first.OwnsPublication())
		coordinator.Complete(first, SharedArtifactPublished)
		coordinator.Done("part-1")

		second, err := coordinator.Claim(t.Context(), lower, "same", "part-2")
		require.NoError(t, err)
		require.True(t, second.OwnsPublication(), "two existing case-distinct files need separate publications")
		require.NotEqual(t, first.key, second.key)
		require.Len(t, coordinator.paths, 2)
		coordinator.Complete(second, SharedArtifactPublished)
		coordinator.Done("part-2")
	})
}

func TestSharedArtifactCoordinatorUnknownDispositionFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.nfo")
	coordinator := NewSharedArtifactCoordinator([]string{"part-1", "part-2"})
	owner, err := coordinator.Claim(t.Context(), path, "same", "part-1")
	require.NoError(t, err)
	coordinator.Complete(owner, SharedArtifactCompletionDisposition(255))
	coordinator.Done("part-1")
	_, err = coordinator.Claim(t.Context(), path, "same", "part-2")
	require.ErrorContains(t, err, "poisoned")
	coordinator.Done("part-2")
}

func newArtifactDigestFaultFS(base afero.Fs, openErr, readErr, closeErr bool) afero.Fs {
	return &hookFS{
		Fs: base,
		onOpen: func(name string) (afero.File, error) {
			if openErr {
				return nil, errors.New("open denied")
			}
			file, err := base.Open(name)
			if err != nil {
				return nil, err
			}
			return &hookFile{
				File: file,
				onRead: func(p []byte) (int, error) {
					if readErr {
						return 0, errors.New("read denied")
					}
					return file.Read(p)
				},
				onClose: func() error {
					err := file.Close()
					if closeErr {
						return errors.New("close denied")
					}
					return err
				},
			}, nil
		},
	}
}

func TestArtifactDigestErrorsPropagateFromSharedPreflight(t *testing.T) {
	for _, tc := range []struct {
		name string
		fs   func(afero.Fs) afero.Fs
		want string
	}{
		{name: "open", fs: func(base afero.Fs) afero.Fs { return newArtifactDigestFaultFS(base, true, false, false) }, want: "open staged artifact for digest"},
		{name: "read", fs: func(base afero.Fs) afero.Fs { return newArtifactDigestFaultFS(base, false, true, false) }, want: "digest staged artifact"},
		{name: "close", fs: func(base afero.Fs) afero.Fs { return newArtifactDigestFaultFS(base, false, false, true) }, want: "close staged artifact digest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := afero.NewMemMapFs()
			source := filepath.Join("stage", "owned", "movie.nfo")
			require.NoError(t, base.MkdirAll(filepath.Dir(source), 0o755))
			require.NoError(t, afero.WriteFile(base, source, []byte("metadata"), 0o644))
			stage := &artifactStage{
				fs: tc.fs(base), root: filepath.Join("stage", "owned"), finalRoot: filepath.Join("library", "movie"),
				original:   ApplyCmd{ArtifactCoordinator: NewSharedArtifactCoordinator([]string{"part-1"}), ArtifactOwnerKey: "part-1"},
				publishCtx: context.Background(),
			}
			_, err := stage.installPaths([]string{source}, nil, "", "", nil)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestArtifactSharedConsumerSkipsInstallAndResultPaths(t *testing.T) {
	fs := afero.NewMemMapFs()
	root := filepath.Join("stage", "owned")
	finalRoot := filepath.Join("library", "movie")
	source := filepath.Join(root, "movie.nfo")
	target := filepath.Join(finalRoot, "movie.nfo")
	require.NoError(t, fs.MkdirAll(filepath.Dir(source), 0o755))
	require.NoError(t, afero.WriteFile(fs, source, []byte("metadata"), 0o644))

	coordinator := NewSharedArtifactCoordinator([]string{"part-1", "part-2"})
	digest, err := artifactDigest(fs, source)
	require.NoError(t, err)
	claim, err := coordinator.Claim(t.Context(), target, digest, "part-1")
	require.NoError(t, err)
	require.True(t, claim.OwnsPublication())
	coordinator.Complete(claim, SharedArtifactPublished)

	stage := &artifactStage{
		fs: fs, root: root, finalRoot: finalRoot,
		stagedSource: filepath.Join(root, ".source", "movie.mp4"),
		original:     ApplyCmd{Organize: OrganizeOptions{Skip: true}, ArtifactCoordinator: coordinator, ArtifactOwnerKey: "part-2"},
	}
	state := &applyPipelineState{nfoPath: source, downloadPaths: []string{source}}
	err = stage.publishUnderFence(t.Context(), &applyOrchImpl{fs: fs}, OperationID("test"), state, nil)
	require.NoError(t, err)
	require.Empty(t, state.nfoPath)
	require.Empty(t, state.downloadPaths)
	_, err = fs.Stat(source)
	require.NoError(t, err, "consumer leaves its staged duplicate for cleanup")
	_, err = fs.Stat(target)
	require.Error(t, err, "consumer never publishes the shared target")
}

// Round-50 coverage: artifact_staging.go:1589-1590 — when the coordinator
// grants shared ownership of a target the publication marks sharedPublishBegan
// so a later panic reports as postpublication poison rather than prepublication
// safe-to-promote.
func TestArtifactSharedOwnerPublishMarksBegan(t *testing.T) {
	fs := afero.NewMemMapFs()
	root := filepath.Join("stage", "ownerpublish")
	finalRoot := filepath.Join("library", "movie")
	source := filepath.Join(root, "movie.nfo")
	target := filepath.Join(finalRoot, "movie.nfo")
	require.NoError(t, fs.MkdirAll(filepath.Dir(source), 0o755))
	require.NoError(t, afero.WriteFile(fs, source, []byte("metadata"), 0o644))

	coordinator := NewSharedArtifactCoordinator([]string{"part-1"})
	stage := &artifactStage{
		fs: fs, root: root, finalRoot: finalRoot,
		original:   ApplyCmd{Organize: OrganizeOptions{Skip: true}, ArtifactCoordinator: coordinator, ArtifactOwnerKey: "part-1"},
		publishCtx: context.Background(),
	}
	_, err := stage.installPaths([]string{source}, nil, "", "", nil)
	require.NoError(t, err)
	require.True(t, stage.sharedPublishBegan, "owner publication marks the began flag immediately on publish")
	got, readErr := afero.ReadFile(fs, target)
	require.NoError(t, readErr)
	require.Equal(t, "metadata", string(got))
	require.Len(t, stage.sharedClaims, 1, "the shared claim is tracked for completion")
}

func TestArtifactSharedClaimRejectsUnknownContender(t *testing.T) {
	fs := afero.NewMemMapFs()
	source := filepath.Join("stage", "owned", "movie.nfo")
	require.NoError(t, fs.MkdirAll(filepath.Dir(source), 0o755))
	require.NoError(t, afero.WriteFile(fs, source, []byte("metadata"), 0o644))
	stage := &artifactStage{
		fs: fs, root: filepath.Join("stage", "owned"), finalRoot: filepath.Join("library", "movie"),
		original:   ApplyCmd{ArtifactCoordinator: NewSharedArtifactCoordinator([]string{"part-1"}), ArtifactOwnerKey: "unknown"},
		publishCtx: context.Background(),
	}
	_, err := stage.installPaths([]string{source}, nil, "", "", nil)
	require.ErrorContains(t, err, "not registered")
}

type panicArtifactFencer struct{}

func (panicArtifactFencer) WithApplyArtifactPublicationFence(context.Context, string, int64, func(*models.Movie) error) error {
	panic("publication panic")
}

func TestArtifactPublishPanicFailsSharedClaim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.nfo")
	coordinator := NewSharedArtifactCoordinator([]string{"part-1", "part-2"})
	claim, err := coordinator.Claim(t.Context(), path, "same", "part-1")
	require.NoError(t, err)
	require.True(t, claim.OwnsPublication())
	stage := &artifactStage{
		fencer:       panicArtifactFencer{},
		original:     ApplyCmd{Movie: &models.Movie{ContentID: "MOVIE"}, ArtifactCoordinator: coordinator},
		sharedClaims: []SharedArtifactClaim{claim},
	}
	require.PanicsWithValue(t, "publication panic", func() {
		_ = stage.publish(t.Context(), &applyOrchImpl{}, &applyPipelineState{}, nil)
	})
	promoted, err := coordinator.Claim(t.Context(), path, "same", "part-2")
	require.NoError(t, err)
	require.True(t, promoted.OwnsPublication(), "panic must fail the old owner and promote a waiter")
}
