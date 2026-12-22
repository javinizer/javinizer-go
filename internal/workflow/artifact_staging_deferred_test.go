package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

// In-place still stages a real video copy: a denied staged create must clean
// up the staging root and retain every input.
func TestPrepareArtifactInPlaceStagedCopyFailureRetainsInputs(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "inplace-copy-fault")
	fs := &pr260FiniteCopyFS{Fs: base, op: "staged create", source: source}
	cmd := ApplyCmd{
		Movie:            &models.Movie{ContentID: "inplace-copy-fault"},
		PublicationFence: pr260FailureArtifactFencer{},
		Match:            match,
		Organize:         OrganizeOptions{MoveFiles: false},
		Download:         true,
		OperationMode:    operationmode.OperationModeInPlace,
	}
	stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
	require.ErrorContains(t, err, "create staged source")
	require.Nil(t, stage)
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
	pr260AssertStageGone(t, base, root)
}

// A fence that finalizes post-publication as stale drives the completedBatch
// compensation path: the deferred video must roll back onto its source and
// the armed markers reset (the failure is pre-publication again).
type staleFinalizeFencer struct{}

func (staleFinalizeFencer) WithApplyPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(&models.Movie{})
}

func (staleFinalizeFencer) WithApplyArtifactPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	if err := fn(&models.Movie{}); err != nil {
		return err
	}
	return database.ErrApplyPublicationStale
}

func TestDeferredPublishStaleFinalizeRollsBackAndResetsMarkers(t *testing.T) {
	db, _ := pr260ArtifactDB(t)
	movie := pr260FencedMovie(t, db, "deferred-stale-finalize", "")
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-stale-finalize")
	dest := filepath.Join(root, "library")
	real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: real}
	cmd := pr260ArtifactFailureCommand(&movie, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.Download = false
	cmd.PublicationFence = staleFinalizeFencer{}
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()

	plan, planErr := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: stage.root, MoveFiles: true, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: plan.TargetPath, FolderPath: plan.TargetDir}}

	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorIs(t, publishErr, database.ErrApplyPublicationStale)
	assert.False(t, stage.sourceCleanupArmed, "rollback restored the source: marker resets")
	assert.False(t, stage.directOriginArmed)
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
	regularFiles := 0
	_ = afero.Walk(base, dest, func(_ string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.Mode().IsRegular() {
			regularFiles++
		}
		return nil
	})
	assert.Zero(t, regularFiles, "compensation removes every published file")
}

// completeCallFaultLog fails the failAt-th Complete; intentErr fails the
// pending move-intent write, letting tests target each durable-journal leg in
// the deferred publish separately.
type completeCallFaultLog struct {
	RevertLog
	failAt       int32
	calls        int32
	intentErr    error
	intentFailAt int32
	intents      int32
	deleteErr    error
	deleteFailAt int32
	deletes      int32
	deletePaths  []models.DeleteEntry
	reconcileErr error
	reconciles   int32
	keepCaptured []models.FileMove

	movesCaptured []models.FileMove

	deleteReconcileErr error
	deleteReconciles   int32
	deleteKeepCaptured []string

	sealErr       error
	seals         int32
	sealsCaptured []sealedCopyDigest

	completed *ApplyResult
}

func (l *completeCallFaultLog) Complete(_ context.Context, _ OperationID, result *ApplyResult) error {
	l.completed = result
	if atomic.AddInt32(&l.calls, 1) == l.failAt {
		return errors.New("journal unavailable")
	}
	return nil
}

func (l *completeCallFaultLog) RecordMoveIntent(_ context.Context, _ OperationID, originalPath, newPath string) error {
	if atomic.AddInt32(&l.intents, 1) == l.intentFailAt {
		return errors.New("intent journal unavailable")
	}
	l.movesCaptured = append(l.movesCaptured, models.FileMove{OriginalPath: originalPath, NewPath: newPath})
	return l.intentErr
}

func (l *completeCallFaultLog) RecordDeleteIntent(_ context.Context, _ OperationID, entries []models.DeleteEntry) error {
	call := atomic.AddInt32(&l.deletes, 1)
	l.deletePaths = append(l.deletePaths, entries...)
	if l.deleteFailAt > 0 {
		if call == l.deleteFailAt {
			return l.deleteErr
		}
		return nil
	}
	return l.deleteErr
}

func (l *completeCallFaultLog) ReconcileMoveIntents(_ context.Context, _ OperationID, keep []models.FileMove) error {
	atomic.AddInt32(&l.reconciles, 1)
	l.keepCaptured = append([]models.FileMove(nil), keep...)
	return l.reconcileErr
}

func (l *completeCallFaultLog) ReconcileDeleteIntents(_ context.Context, _ OperationID, keep []string) error {
	atomic.AddInt32(&l.deleteReconciles, 1)
	l.deleteKeepCaptured = append([]string(nil), keep...)
	return l.deleteReconcileErr
}

// sealedCopyDigest captures one FinalizeDeleteIntentCopyDigest call (the
// copy lane's interim-pin seal after the publish stream returns its teed
// digest).
type sealedCopyDigest struct {
	path   string
	sha256 string
}

func (l *completeCallFaultLog) FinalizeDeleteIntentCopyDigest(_ context.Context, _ OperationID, path, sha256 string) error {
	atomic.AddInt32(&l.seals, 1)
	l.sealsCaptured = append(l.sealsCaptured, sealedCopyDigest{path: path, sha256: sha256})
	return l.sealErr
}

// A deferred move whose intended inverse cannot be journaled must NOT consume
// the real source: fail before ExecuteOrganizePlan ever runs.
func TestDeferredMoveAbortsWhenIntentCannotPersist(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-intent-fault")
	dest := filepath.Join(root, "library")
	real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	ledger := &completeCallFaultLog{intentErr: errors.New("intent unavailable")}
	orch := &applyOrchImpl{fs: base, organizer: real, revertLog: ledger}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-intent-fault"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.Download = false
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()

	plan, planErr := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: stage.root, MoveFiles: true, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: plan.TargetPath, FolderPath: plan.TargetDir}}

	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "persist inverse before direct video publication")
	require.Equal(t, int32(1), atomic.LoadInt32(&ledger.intents), "aborted at the pre-consume intent write")
	require.Zero(t, atomic.LoadInt32(&ledger.calls), "no completion journal before the intent succeeded")
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
	pr260AssertNoFinals(t, base, dest)
}

// The intent journal lands, the move consumes the source, then the post-move
// inverse record fails: rollback must restore the video and reset markers.
func TestDeferredMovePostPublishInverseFaultRollsBack(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-postinverse-fault")
	dest := filepath.Join(root, "library")
	real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: real, revertLog: &completeCallFaultLog{failAt: 1}}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-postinverse-fault"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.Download = false
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()

	plan, planErr := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: stage.root, MoveFiles: true, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: plan.TargetPath, FolderPath: plan.TargetDir}}

	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "persist inverse after direct video publication")
	assert.False(t, stage.sourceCleanupArmed)
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

// MoveSubtitles enabled + a post-publish journal fault: rollback must restore
// BOTH the video and the moved subtitle onto their original paths, and the
// armed markers reset.
func TestDeferredMoveRollbackRestoresMovedSubtitle(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-sub-restore")
	dest := filepath.Join(root, "library")
	real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: real, revertLog: &completeCallFaultLog{failAt: 1}}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-sub-restore"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.Download = false
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()

	plan, planErr := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: stage.root, MoveFiles: true, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: plan.TargetPath, FolderPath: plan.TargetDir}}

	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "persist inverse after direct video publication")
	assert.False(t, stage.sourceCleanupArmed)
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
	regularFiles := 0
	_ = afero.Walk(base, dest, func(_ string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.Mode().IsRegular() {
			regularFiles++
		}
		return nil
	})
	assert.Zero(t, regularFiles, "rollback removes video and subtitle copies from the destination")
}

// RecordMoveIntent writes a pending move-back journal entry without touching
// the row's completion columns: recovery can tell the intent apart from an
// executed move.
func TestRecordMoveIntentJournalsPendingMoveOnly(t *testing.T) {
	db, _ := pr260ArtifactDB(t)
	movie := pr260FencedMovie(t, db, "move-intent", "")
	fs, root, source, _, _, _, match := pr260FencedFiles(t, "move-intent")
	repo := database.NewBatchFileOperationRepository(db)
	log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "move-intent", fs, nil, nil)
	dest := filepath.Join(root, "library")
	opID, err := log.Begin(context.Background(), ApplyCmd{Movie: &movie, Match: match, DestPath: dest})
	require.NoError(t, err)
	require.NotEmpty(t, opID)

	target := filepath.Join(dest, "movie.mp4")
	require.NoError(t, log.RecordMoveIntent(context.Background(), opID, source, target))

	row, rowErr := repo.FindByID(context.Background(), mustParseOpID(t, opID))
	require.NoError(t, rowErr)
	require.NotNil(t, row)
	assert.Empty(t, row.NewPath, "intent write never touches completion columns")
	gf, parseErr := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, parseErr)
	require.Len(t, gf.MoveBack, 1)
	assert.Equal(t, source, gf.MoveBack[0].OriginalPath)
	assert.Equal(t, target, gf.MoveBack[0].NewPath)
	assert.NotEmpty(t, gf.Roots, "begin-seeded discovery root survives the intent merge")

	require.NoError(t, log.RecordMoveIntent(context.Background(), "", source, target), "empty op id is a no-op")
	require.Error(t, log.RecordMoveIntent(context.Background(), "abc", source, target), "unparsable id")
	require.Error(t, log.RecordMoveIntent(context.Background(), "99999999", source, target), "missing row")
	require.Error(t, log.RecordMoveIntent(context.Background(), opID, "", target), "empty endpoint")
}

func mustParseOpID(t *testing.T, opID OperationID) uint {
	t.Helper()
	id, err := strconv.ParseUint(opID, 10, 64)
	require.NoError(t, err)
	return uint(id)
}

// Sidecar leg faults in the deferred publish: an unarmable subtitle move and a
// failing subtitle intent journal both fail closed; non-moved subtitle entries
// are skipped.
func TestDeferredMoveSubtitleLegFaults(t *testing.T) {
	type variant string
	const (
		armFailure     variant = "arm"
		intentFailure  variant = "intent"
		skippedEntries variant = "skipped"
	)
	for _, v := range []variant{armFailure, intentFailure, skippedEntries} {
		t.Run(string(v), func(t *testing.T) {
			base, root, source, subtitle, _, unrelated, match := pr260FencedFiles(t, "deferred-subfault-"+string(v))
			dest := filepath.Join(root, "library")
			real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
			var fs = base
			_ = fs
			var org organizer.OrganizerInterface = real
			var log RevertLog
			switch v {
			case armFailure:
				org = &pr260PublicationFaultOrganizer{Organizer: real, afterExecute: func(_ *organizer.OrganizePlan, result *organizer.OrganizeResult) {
					for i := range result.Subtitles {
						result.Subtitles[i].NewPath = filepath.Join(root, "missing-parent", filepath.Base(result.Subtitles[i].NewPath))
					}
				}}
			case intentFailure:
				log = &completeCallFaultLog{failAt: 1}
			case skippedEntries:
				org = &pr260PublicationFaultOrganizer{Organizer: real, afterExecute: func(_ *organizer.OrganizePlan, result *organizer.OrganizeResult) {
					result.Subtitles = append(result.Subtitles, organizer.SubtitleResult{SubtitleMove: models.SubtitleMove{OriginalPath: subtitle, NewPath: "", Copied: true}})
				}}
				log = &completeCallFaultLog{failAt: 1}
			}
			orch := &applyOrchImpl{fs: fs, organizer: org, revertLog: log}
			cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-subfault-" + string(v)}, match, dest)
			cmd.Organize.Skip = false
			cmd.Organize.MoveFiles = true
			cmd.Download = false
			stage, _, err := orch.prepareArtifact(context.Background(), cmd)
			require.NoError(t, err)
			defer stage.cleanup()
			plan, planErr := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: stage.root, MoveFiles: true, OperationMode: stage.original.OperationMode})
			require.NoError(t, planErr)
			state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: plan.TargetPath, FolderPath: plan.TargetDir}}
			publishErr := stage.publish(context.Background(), orch, state, nil)
			switch v {
			case armFailure:
				require.ErrorContains(t, publishErr, "arm subtitle rollback")
			case intentFailure:
				require.ErrorContains(t, publishErr, "persist inverse after direct video publication")
			case skippedEntries:
				require.ErrorContains(t, publishErr, "persist inverse after direct video publication")
			}
			exists, statErr := afero.Exists(base, source)
			require.NoError(t, statErr)
			require.True(t, exists, "video restored or never consumed")
			exists3, statErr3 := afero.Exists(base, unrelated)
			require.NoError(t, statErr3)
			require.True(t, exists3)
			if v != armFailure {
				// arm failure faults the subtitle target path itself (nothing to
				// recover there); the other legs restore the moved subtitle.
				exists2, statErr2 := afero.Exists(base, subtitle)
				require.NoError(t, statErr2)
				require.True(t, exists2, "original subtitle restored")
			}
		})
	}
}

// A failed artifact-destination intent journal aborts the publication before
// any filesystem mutation: source and staged tree intact, destination absent.
func TestDeferredPublishAbortsWhenArtifactIntentFails(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-delintent-fault")
	dest := filepath.Join(root, "library")
	real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	ledger := &completeCallFaultLog{deleteErr: errors.New("destination journal unavailable")}
	orch := &applyOrchImpl{fs: base, organizer: real, revertLog: ledger}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-delintent-fault"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.Download = false
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()

	plan, planErr := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: stage.root, MoveFiles: true, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	require.NoError(t, base.MkdirAll(plan.TargetDir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(plan.TargetDir, "generated.nfo"), []byte("metadata"), 0o644))
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: plan.TargetPath, FolderPath: plan.TargetDir}}

	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "journal artifact destination intent")
	require.Equal(t, int32(1), atomic.LoadInt32(&ledger.deletes))
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
	targetVideo := filepath.Join(dest, "movie", filepath.Base(state.organizeResult.NewPath))
	exists, statErr := afero.Exists(base, targetVideo)
	require.NoError(t, statErr)
	require.False(t, exists, "rollback removes the published video")
}

// The publish flow must journal pending subtitle intents BEFORE the execute
// step runs: faulting the subtitle intent proves nothing mutated yet.
func TestDeferredMoveJournalsSubtitleIntentsBeforeExecute(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-subintent-order")
	dest := filepath.Join(root, "library")
	org := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	ledger := &completeCallFaultLog{intentFailAt: 2} // video=1, subtitle=2
	orch := &applyOrchImpl{fs: base, organizer: org, revertLog: ledger}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-subintent-order"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.Download = false
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	plan, planErr := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: stage.root, MoveFiles: true, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: plan.TargetPath, FolderPath: plan.TargetDir}}

	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "persist inverse before subtitle publication")
	require.Equal(t, int32(2), atomic.LoadInt32(&ledger.intents))
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
	pr260AssertNoFinals(t, base, dest)
}

// Outcome reconciliation publishes exactly the executed moves: the pending
// journal contains the video intent and the sidecar that actually moved.
func TestDeferredMoveReconcilesOutcomesIntoJournal(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-reconcile-outcomes")
	dest := filepath.Join(root, "library")
	db, _ := pr260ArtifactDB(t)
	movie := pr260FencedMovie(t, db, "deferred-reconcile-outcomes", "")
	org := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: org, revertLog: &completeCallFaultLog{}}
	cmd := pr260ArtifactFailureCommand(&movie, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.Download = false
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()

	finalPlan, planErr := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: dest, MoveFiles: true, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	subMoves := org.PlanSubtitleMoves(finalPlan)
	require.Len(t, subMoves, 1)

	stagedPlan, planErr2 := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, MoveFiles: true, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr2)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}

	require.NoError(t, stage.publish(context.Background(), orch, state, nil))
	ledger := orch.revertLog.(*completeCallFaultLog)
	require.Equal(t, int32(1), atomic.LoadInt32(&ledger.reconciles), "outcome reconciliation ran once")
	require.NotNil(t, ledger.keepCaptured)
	assert.Contains(t, ledger.keepCaptured, models.FileMove{OriginalPath: source, NewPath: finalPlan.TargetPath})
	assert.Contains(t, ledger.keepCaptured, models.FileMove{OriginalPath: subMoves[0].OriginalPath, NewPath: subMoves[0].NewPath}, "the executed subtitle move stays armed")
	assert.Len(t, ledger.keepCaptured, 2)
	existsSub, _ := afero.Exists(base, subtitle)
	assert.False(t, existsSub, "moved subtitle left the source")
	existsMulti, _ := afero.Exists(base, multipart)
	assert.False(t, existsMulti, "the staged sibling video also moves in move mode")
	existsUnrelated, _ := afero.Exists(base, unrelated)
	assert.True(t, existsUnrelated)
}

// A failing outcome reconciliation surfaces and the rollback restores the moved
// video (armed origin) — the row keeps no stale intents.
func TestDeferredMoveReconcileFailureRollsBack(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-reconcile-fault")
	dest := filepath.Join(root, "library")
	org := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: org, revertLog: &completeCallFaultLog{reconcileErr: errors.New("reconcile down")}}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-reconcile-fault"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.Download = false
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, planErr := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, MoveFiles: true, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}

	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "reconcile move intents")
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
	assert.False(t, stage.sourceCleanupArmed)
}

// Deferred COPY mode still rehomes staged sidecar copies into the tree; a
// staged-sidecar stat fault inside that leg fails closed.
func TestDeferredCopyRehomeStatFaultRollsBack(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-copy-rehome-fault")
	dest := filepath.Join(root, "library")
	fs := &pr260PublishFinalFS{Fs: base, op: "stat"}
	org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: fs, organizer: org}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-copy-rehome-fault"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Download = false
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, planErr := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, MoveFiles: false, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	fs.path = stage.siblings[0].stagedPath
	state := &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}

	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "preflight staged artifacts")
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

// ReconcileMoveIntents replaces pending intents wholesale: skipped planned
// moves are retracted; nothing else in the ledger is disturbed.
func TestReconcileMoveIntentsReplacesPending(t *testing.T) {
	db, _ := pr260ArtifactDB(t)
	movie := pr260FencedMovie(t, db, "reconcile-settle", "")
	fs, root, source, _, _, _, match := pr260FencedFiles(t, "reconcile-settle")
	repo := database.NewBatchFileOperationRepository(db)
	log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "reconcile-settle", fs, nil, nil)
	dest := filepath.Join(root, "library")
	opID, err := log.Begin(context.Background(), ApplyCmd{Movie: &movie, Match: match, DestPath: dest})
	require.NoError(t, err)

	video := models.FileMove{OriginalPath: source, NewPath: filepath.Join(dest, "movie.mp4")}
	subA := models.FileMove{OriginalPath: source + ".srt", NewPath: filepath.Join(dest, "movie.srt")}
	subB := models.FileMove{OriginalPath: source + "-cd2.mp4", NewPath: filepath.Join(dest, "movie-cd2.mp4")}
	for _, mv := range []models.FileMove{video, subA, subB} {
		require.NoError(t, log.RecordMoveIntent(context.Background(), opID, mv.OriginalPath, mv.NewPath))
	}
	require.NoError(t, log.ReconcileMoveIntents(context.Background(), opID, []models.FileMove{video, subB}))

	row, rowErr := repo.FindByID(context.Background(), mustParseOpID(t, opID))
	require.NoError(t, rowErr)
	gf, parseErr := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, parseErr)
	assert.ElementsMatch(t, []models.FileMove{video, subB}, gf.MoveBack, "skipped plan retracted")
	assert.Empty(t, row.NewPath, "completion columns remain untouched")

	require.NoError(t, log.ReconcileMoveIntents(context.Background(), opID, []models.FileMove{video, subB}))
	require.NoError(t, log.ReconcileMoveIntents(context.Background(), "", nil), "empty op is a no-op")
	require.Error(t, log.ReconcileMoveIntents(context.Background(), "abc", nil), "unparsable id")
	require.Error(t, log.ReconcileMoveIntents(context.Background(), "99999999", nil), "missing row")
}

// Deferred copy: a faulted rehome rename of a staged sidecar fails closed.
func TestDeferredCopyRehomeRenameFaultRollsBack(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-copy-rehome-rename-fault")
	dest := filepath.Join(root, "library")
	fss := &pr260PublishFinalFS{Fs: base, op: "rename"}
	orgDef := organizer.NewOrganizer(fss, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-copy-rehome-rename-fault"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Download = false
	orch := &applyOrchImpl{fs: fss, organizer: orgDef}
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, planErr := orgDef.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, MoveFiles: false, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	fss.path = stage.siblings[0].stagedPath
	state := &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}
	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "stage sidecar")
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

func newDenyOpenAfterPrepareFS(base afero.Fs, path string) afero.Fs {
	return &hookFS{
		Fs: base,
		onOpen: func(name string) (afero.File, error) {
			if name == path {
				return nil, errors.New("digest read denied")
			}
			return base.Open(name)
		},
	}
}

func TestInstallPathsDigestFaultAbortsInstall(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/stage", 0o755))
	require.NoError(t, afero.WriteFile(base, "/stage/new.txt", []byte("new"), 0o644))
	fs := &hookFS{
		Fs: base,
		onOpen: func(name string) (afero.File, error) {
			if name == "/stage/new.txt" {
				return nil, errors.New("staged read denied")
			}
			return base.Open(name)
		},
	}
	stage := &artifactStage{fs: fs, root: "/stage", finalRoot: "/final", original: ApplyCmd{}}
	_, err := stage.installPaths([]string{"/stage/new.txt"}, nil, "", "", func([]models.DeleteEntry) error { return nil })
	require.ErrorContains(t, err, "digest")
	exists, _ := afero.Exists(base, "/final/new.txt")
	require.False(t, exists)
}

// A subtitle skipped because its destination is occupied keeps its source:
// the publish flow records no inverse for it, so a deletion here would be
// unrecoverable. The source-cleanup loop skips it entirely.
func TestDeferredMoveRetainSkippedSubtitleSource(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-skip-retain")
	dest := filepath.Join(root, "library")
	db, _ := pr260ArtifactDB(t)
	movie := pr260FencedMovie(t, db, "deferred-skip-retain", "")
	org := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: org, revertLog: &completeCallFaultLog{}}
	cmd := pr260ArtifactFailureCommand(&movie, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.Download = false
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()

	finalPlan, planErr := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: dest, MoveFiles: true, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	subTarget := filepath.Join(filepath.Dir(finalPlan.TargetPath), stagedArtifactSiblingName(filepath.Base(source), filepath.Base(finalPlan.TargetPath), filepath.Base(subtitle)))
	require.NoError(t, base.MkdirAll(filepath.Dir(subTarget), 0o755))
	require.NoError(t, afero.WriteFile(base, subTarget, []byte("foreign"), 0o644))

	stagedPlan, planErr2 := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, MoveFiles: true, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr2)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}

	require.NoError(t, stage.publish(context.Background(), orch, state, nil))
	existsSrc, _ := afero.Exists(base, subtitle)
	assert.True(t, existsSrc, "skipped subtitle never loses its source")
	got, _ := afero.ReadFile(base, subTarget)
	assert.Equal(t, "foreign", string(got), "foreign destination never touched")
	existsMulti, _ := afero.Exists(base, multipart)
	assert.False(t, existsMulti, "staged sibling move consumed the part")
	existsUnrelated, _ := afero.Exists(base, unrelated)
	assert.True(t, existsUnrelated)
	existsVideoSrc, _ := afero.Exists(base, source)
	assert.False(t, existsVideoSrc, "video move consumed its original")
}

// Move mode with confirmation failing after the real source was renamed: the
// early-armed rollback origin must restore the video to its original path.
func TestDeferredMoveConfirmFaultRollsBackViaEarlyArm(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-confirm-fault")
	dest := filepath.Join(root, "library")
	org := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: org}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-confirm-fault"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.Download = false
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()

	finalPlan, planErr := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: dest, MoveFiles: true, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	stagedPlan, planErr2 := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, MoveFiles: true, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr2)

	fsWithFault := &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			if name == finalPlan.TargetPath {
				return nil, false, errors.New("confirmation inspect denied")
			}
			if l, ok := base.(afero.Lstater); ok {
				return l.LstatIfPossible(name)
			}
			info, err := base.Stat(name)
			return info, false, err
		},
	}
	stage.fs = fsWithFault
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}
	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.Error(t, publishErr)
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
	assert.False(t, stage.directOriginArmed, "reset after rollback")
	exists, _ := afero.Exists(base, finalPlan.TargetPath)
	assert.False(t, exists, "destination folder cleaned by rollback")
}

// When a subtitle's rollback arm fails (busy-marker creation denied), the
// already-moved sidecar is reversed directly onto its vacated source path so
// nothing strands outside the batch.
func TestDeferredMoveSubtitleArmFaultCompensates(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-sub-arm-fault")
	dest := filepath.Join(root, "library")
	org := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: org}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-sub-arm-fault"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.Download = false
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()

	finalPlan, planErr := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: dest, MoveFiles: true, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	subMoves := org.PlanSubtitleMoves(finalPlan)
	require.NotEmpty(t, subMoves)
	fsWithFault := &pr260PublishFinalFS{Fs: base, op: "write", path: subMoves[0].NewPath + fsutil.ReplacementBusySuffix}
	stage.fs = fsWithFault
	stagedPlan, planErr2 := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, MoveFiles: true, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr2)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}
	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "arm subtitle rollback")
	existsSub, _ := afero.Exists(base, subtitle)
	assert.True(t, existsSub, "compensation moved the sidecar back onto its source")
	existsSubDest, _ := afero.Exists(base, subMoves[0].NewPath)
	assert.False(t, existsSubDest, "the failed-arm destination copy did not linger")
	existsMulti, _ := afero.Exists(base, multipart)
	assert.True(t, existsMulti)
	existsUnrelated, _ := afero.Exists(base, unrelated)
	assert.True(t, existsUnrelated)
}

// Copy-mode: a faulted arm for a copy-installed sidecar fails the publication
// with the tracked error.
func TestDeferredCopySidecarArmStatFaultAborts(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-copy-arm-fault")
	dest := filepath.Join(root, "library")
	org := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: org}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-copy-arm-fault"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Download = false
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()

	finalPlan, planErr := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: dest, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	subMoves := org.PlanSubtitleMoves(finalPlan)
	require.NotEmpty(t, subMoves)
	fsWithFault := &pr260PublishFinalFS{Fs: base, op: "stat", path: subMoves[0].NewPath}
	stage.fs = fsWithFault
	orch.fs = fsWithFault
	stagedPlan, planErr2 := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr2)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}
	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "arm copy-installed sidecar")
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

// A faulted confirm of the armed copy-installed sidecar fails closed.
func TestDeferredCopySidecarConfirmFaultAborts(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-copy-confirm-fault")
	dest := filepath.Join(root, "library")
	org := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: org}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-copy-confirm-fault"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Download = false
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()

	finalPlan, planErr := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: dest, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	subMoves := org.PlanSubtitleMoves(finalPlan)
	require.NotEmpty(t, subMoves)
	seen := false
	fsWithFault := &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			if name == subMoves[0].NewPath && seen {
				return nil, false, errors.New("confirm probe denied")
			}
			if name == subMoves[0].NewPath {
				seen = true
			}
			if l, ok := base.(afero.Lstater); ok {
				return l.LstatIfPossible(name)
			}
			info, err := base.Stat(name)
			return info, false, err
		},
	}
	stage.fs = fsWithFault
	stagedPlan, planErr2 := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr2)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}
	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.Error(t, publishErr)
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

// Copy mode with MoveSubtitles: the sidecar participates in the batch
// arm→install→confirm discipline, and a clean publish keeps sources and
// installs the correct copies.
func TestDeferredCopySidecarArmedAndConfirmed(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-copy-armed")
	dest := filepath.Join(root, "library")
	org := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: org}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-copy-armed"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Download = false
	cmd.PublicationFence = pr260FailureArtifactFencer{}
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()

	finalPlan, planErr := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: dest, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	subMoves := org.PlanSubtitleMoves(finalPlan)
	require.NotEmpty(t, subMoves)
	stagedPlan, planErr2 := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr2)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}
	require.NoError(t, stage.publish(context.Background(), orch, state, nil))

	require.FileExists(t, finalPlan.TargetPath, "video copy installed")
	require.FileExists(t, subMoves[0].NewPath, "sidecar copy installed")
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

// Swapping a copy-installed sidecar target for a directory between the
// organizer's execute and the batch observation refuses that seat (codex P1,
// PRRT_kwDORn9KaM6qKbdT): a non-regular occupant after a proven regular-file
// install is an unproven successor — the record is released with the refusal
// nonfatal, the confirmation never runs, and the directory occupant is
// retained byte-intact. The swap triggers on the first probe-while-present so
// the arm probe (made before anything is staged there) stays untouched.
func TestDeferredCopySidecarConfirmDirSwapFails(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-copy-confirm-swap")
	dest := filepath.Join(root, "library")
	org := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: org}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-copy-confirm-swap"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Download = false
	cmd.PublicationFence = pr260FailureArtifactFencer{}
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()

	finalPlan, planErr := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: dest, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	subMoves := org.PlanSubtitleMoves(finalPlan)
	require.NotEmpty(t, subMoves)
	stagedPlan, planErr2 := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr2)
	swapped := false
	fsWithFault := &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			if name == subMoves[0].NewPath && !swapped {
				if info, err := base.Stat(name); err == nil && info.Mode().IsRegular() {
					swapped = true
					_ = base.Remove(name)
					_ = base.Mkdir(name, 0o755)
				}
			}
			if l, ok := base.(afero.Lstater); ok {
				return l.LstatIfPossible(name)
			}
			info, err := base.Stat(name)
			return info, false, err
		},
	}
	stage.fs = fsWithFault
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}
	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.NoError(t, publishErr, "the dir-swapped seat is refused nonfatally — never confirmed against the foreign directory")
	info, statErr := base.Stat(subMoves[0].NewPath)
	require.NoError(t, statErr)
	assert.True(t, info.IsDir(), "the directory occupant was never touched")
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

// An armed sidecar target whose execute-leg outcome is anything but Copied
// must NOT be confirmed as ours: keep it out of the batch.
func TestDeferredCopySkipsConfirmForUncopiedSidecars(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-copy-nocopy-skip")
	dest := filepath.Join(root, "library")
	real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	fault := &pr260PublicationFaultOrganizer{Organizer: real, afterExecute: func(_ *organizer.OrganizePlan, result *organizer.OrganizeResult) {
		for i := range result.Subtitles {
			result.Subtitles[i].Copied = false
		}
	}}
	orch := &applyOrchImpl{fs: base, organizer: fault}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-copy-nocopy-skip"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Download = false
	cmd.PublicationFence = pr260FailureArtifactFencer{}
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, planErr := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}
	require.NoError(t, stage.publish(context.Background(), orch, state, nil), "nothing uncopied gets batch-confirmed, but publish still settles")
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

// Deferred copy mode with MoveSubtitles disabled must not let the generic
// staged-sibling lane bypass the organizer's selection policy.
func TestDeferredCopyRetainsDisabledSubtitle(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "deferred-copy-sidecar-publish")
	dest := filepath.Join(root, "library")
	org := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: org, revertLog: &completeCallFaultLog{}}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-copy-sidecar-publish"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Download = false
	cmd.OperationMode = operationmode.OperationModeOrganize
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, planErr := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)

	finalPlan, planErr2 := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: dest, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr2)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}
	require.NoError(t, stage.publish(context.Background(), orch, state, nil))

	require.FileExists(t, finalPlan.TargetPath)
	subTarget := filepath.Join(filepath.Dir(finalPlan.TargetPath), stagedArtifactSiblingName(filepath.Base(source), filepath.Base(finalPlan.TargetPath), filepath.Base(subtitle)))
	require.NoFileExists(t, subTarget, "disabled subtitles never enter the staged fallback")
	ret, _ := afero.Exists(base, source)
	assert.True(t, ret, "copy leaves the video source in place")
	retSub, _ := afero.Exists(base, subtitle)
	assert.True(t, retSub, "copy leaves the subtitle source in place")
	_ = multipart
	_ = unrelated
}

// Ledger-active copy path: the hash-pinned delete intent writes for each
// copy-installed sidecar before execute, and the run lands cleanly.
func TestDeferredCopySidecarIntentJournalHappyPath(t *testing.T) {
	base, root, source, subtitle, _, _, match := pr260FencedFiles(t, "deferred-copy-intent-happy")
	dest := filepath.Join(root, "library")
	org := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: org, revertLog: &completeCallFaultLog{}}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-copy-intent-happy"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Download = false
	cmd.PublicationFence = pr260FailureArtifactFencer{}
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, planErr := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}
	require.NoError(t, stage.publish(context.Background(), orch, state, nil))
	log := orch.revertLog.(*completeCallFaultLog)
	assert.Positive(t, atomic.LoadInt32(&log.deletes), "pinned delete intents journaled for armed copy-installed sidecars")
	assert.NotEmpty(t, log.deletePaths)
	existsSub, _ := afero.Exists(base, subtitle)
	assert.True(t, existsSub, "copy retains source")
}

// Copy-mode arm: unreadable source content at digest time shows the digest
// leg's error (journal never gets a bogus hash to pin).
func TestDeferredCopySidecarDigestFaultAborts(t *testing.T) {
	base, root, source, subtitle, _, _, match := pr260FencedFiles(t, "deferred-copy-digest-fault")
	dest := filepath.Join(root, "library")
	org := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: org, revertLog: &completeCallFaultLog{}}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-copy-digest-fault"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Download = false
	cmd.PublicationFence = pr260FailureArtifactFencer{}
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, planErr := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)

	fsWithFault := newDenyOpenAfterPrepareFS(base, subtitle)
	stage.fs = fsWithFault
	orch.fs = fsWithFault
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}
	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "digest", "digest failure prevents the journal from pinning wrong bytes")
}

// Journal refusal for a copy-installed sidecar also fails closed.
func TestDeferredCopySidecarIntentJournalFaultAborts(t *testing.T) {
	base, root, source, subtitle, _, _, match := pr260FencedFiles(t, "deferred-copy-intent-refusal")
	dest := filepath.Join(root, "library")
	org := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: org, revertLog: &completeCallFaultLog{deleteErr: errors.New("ledger down")}}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "deferred-copy-intent-refusal"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Download = false
	cmd.PublicationFence = pr260FailureArtifactFencer{}
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, planErr := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}
	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "record copy-installed sidecar intent")
	existsSub, serr := afero.Exists(base, subtitle)
	require.NoError(t, serr)
	assert.True(t, existsSub, "the faulted intent never ran execution; the subtitle never left its source")
}

// sameBytes surfaces read failures so the caller classifies them as unequal.
func TestSameBytesFaultLegs(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/x", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/x/a.txt", []byte("same"), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/x/b.txt", []byte("same"), 0o644))
	eq, err := sameBytes(fs, "/x/a.txt", "/x/b.txt")
	require.NoError(t, err)
	assert.True(t, eq)

	denyPath := "/x/a.txt"
	deny := &hookFS{
		Fs: fs,
		onOpen: func(name string) (afero.File, error) {
			if name == denyPath {
				return nil, errors.New("digest read denied")
			}
			return fs.Open(name)
		},
	}
	_, err = sameBytes(deny, "/x/a.txt", "/x/b.txt")
	require.Error(t, err, "first source's digest fail surfaces")
	denyPath = "/x/b.txt"
	_, err = sameBytes(deny, "/x/a.txt", "/x/b.txt")
	require.Error(t, err, "second source's digest fail surfaces")
}

// codex P1 (PRRT_kwDORn9KaM6qLkJ4): the deferred-move rollback arms refuse at
// every doubt point — never armed name-only for a missing identity, never
// silently partial when neither anchor can bind, and a sidecar whose
// confirmation can no longer see its own install fails the publication
// instead of silently graduating an unproven occupant.

type deferredArmEnv struct {
	fs     afero.Fs
	db     *database.DB
	orch   *applyOrchImpl
	movie  models.Movie
	match  models.FileMatchInfo
	dest   string
	source string
}

func buildDeferredArmEnv(t *testing.T, slug string, wrapFs func(afero.Fs) afero.Fs, wrapOrg func(afero.Fs, organizer.OrganizerInterface) organizer.OrganizerInterface) *deferredArmEnv {
	t.Helper()
	db, _ := pr260ArtifactDB(t)
	movie := pr260FencedMovie(t, db, slug, "")
	base, root, source, _, _, _, match := pr260FencedFiles(t, slug)
	if wrapFs != nil {
		base = wrapFs(base)
	}
	engine := template.NewEngine()
	var org organizer.OrganizerInterface = organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "<ACTRESS>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, engine, nil)
	if wrapOrg != nil {
		org = wrapOrg(base, org)
	}
	repo := database.NewBatchFileOperationRepository(db)
	log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), slug, base, nil, nil)
	nameCfg := nfo.NFONameConfig{FilenameTemplate: "<ACTRESS>.nfo", FirstNameOrder: true}
	orch := newApplyOrchestrator(base, org, nil, nil, ApplyConfig{NFONameCfg: nameCfg}, engine, log, nil, nil)
	return &deferredArmEnv{fs: base, db: db, orch: orch, movie: movie, match: match, dest: filepath.Join(root, "library"), source: source}
}

type deferredOrganizerBase struct {
	organizer.OrganizerInterface
}

// nilPrimaryIdentityOrganizer simulates an execution outcome whose move lane
// produced no publish-proven identity — the arm must refuse rather than fall
// back to a name-only re-stat.
type nilPrimaryIdentityOrganizer struct {
	deferredOrganizerBase
}

func (w nilPrimaryIdentityOrganizer) ExecuteOrganizePlan(plan *organizer.OrganizePlan, hardlinkFailure bool, link organizer.LinkMode) (*organizer.OrganizeResult, error) {
	res, err := w.deferredOrganizerBase.ExecuteOrganizePlan(plan, hardlinkFailure, link)
	if err == nil && res != nil {
		res.InstalledIdentity = nil
	}
	return res, err
}

func TestDeferredMoveRollbackArmRefusesMissingPrimaryIdentity(t *testing.T) {
	env := buildDeferredArmEnv(t, "arm-missing-primary", nil, func(_ afero.Fs, o organizer.OrganizerInterface) organizer.OrganizerInterface {
		return nilPrimaryIdentityOrganizer{deferredOrganizerBase{o}}
	})
	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false)
	_, err := env.orch.Execute(t.Context(), cmd)
	require.Error(t, err)
	assert.ErrorContains(t, err, "arm deferred primary rollback")
	assert.ErrorContains(t, err, "missing bound installed identity")
}

// Plant drift immediately after the bound primary observation, instead of
// counting target probes: read-only planning may legitimately probe the final
// path before publication and must not move this safety test's fault window.
func TestDeferredMoveRollbackArmJoinsRefusalsWhenBothAnchorsDrift(t *testing.T) {
	env := buildDeferredArmEnv(t, "arm-drift-joined", nil, nil)
	oldObserve := observeBoundPrimaryPublish
	t.Cleanup(func() { observeBoundPrimaryPublish = oldObserve })
	fired := false
	observeBoundPrimaryPublish = func(batch *downloader.ReplacementBatch, target string, identity *fsutil.BoundInstallIdentity) error {
		if err := oldObserve(batch, target, identity); err != nil {
			return err
		}
		fired = true
		require.NoError(t, afero.WriteFile(env.fs, target, []byte("drifted install bytes"), 0o644))
		return nil
	}
	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false)
	_, err := env.orch.Execute(t.Context(), cmd)
	require.Error(t, err)
	require.True(t, fired, "the drift actually landed inside the arm window")
	assert.ErrorContains(t, err, "no longer names its bound installed output")
	assert.Equal(t, 2, strings.Count(err.Error(), "no longer names its bound installed output"),
		"both the preferred and the alternate anchor refused, joined")
}

// codex P2 (PRRT_kwDORn9KaM6rLI28): every leg of the deferred multipart
// sibling install fails closed — an indeterminate destination probe, a failed
// inverse journal, or a refused move must stop the publication instead of
// quietly skipping the sibling or clobbering what occupies the name.

type armAfterExecOrganizer struct {
	deferredOrganizerBase
	onExec func()
}

func (w armAfterExecOrganizer) ExecuteOrganizePlan(plan *organizer.OrganizePlan, hardlinkFailure bool, link organizer.LinkMode) (*organizer.OrganizeResult, error) {
	res, err := w.deferredOrganizerBase.ExecuteOrganizePlan(plan, hardlinkFailure, link)
	if w.onExec != nil {
		w.onExec()
	}
	return res, err
}

func TestDeferredSiblingInstallRefusesIndeterminateTarget(t *testing.T) {
	armed := false
	env := buildDeferredArmEnv(t, "def-sib-statdeny",
		func(base afero.Fs) afero.Fs {
			return &hookFS{
				Fs: base,
				onStat: func(name string) (os.FileInfo, error) {
					if armed && strings.HasSuffix(name, "-cd2.mp4") {
						dir := filepath.Dir(filepath.Dir(name))
						if filepath.Base(dir) == "library" || strings.Contains(name, string(filepath.Separator)+"library"+string(filepath.Separator)) {
							return nil, errors.New("destination probe indeterminate")
						}
					}
					return base.Stat(name)
				},
			}
		},
		func(_ afero.Fs, o organizer.OrganizerInterface) organizer.OrganizerInterface {
			return armAfterExecOrganizer{deferredOrganizerBase{o}, func() { armed = true }}
		})
	_, err := env.orch.Execute(t.Context(), pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false))
	require.Error(t, err)
	assert.ErrorContains(t, err, "inspect deferred publication sibling")
}

type moveIntentDenyLog struct {
	RevertLog
}

func (l moveIntentDenyLog) RecordMoveIntent(ctx context.Context, opID, source, target string) error {
	if strings.HasSuffix(source, "-cd2.mp4") || strings.HasSuffix(target, "-cd2.mp4") {
		return errors.New("inverse journal unavailable")
	}
	return l.RevertLog.RecordMoveIntent(ctx, opID, source, target)
}

func TestDeferredSiblingInstallRefusesWhenIntentJournalingFails(t *testing.T) {
	env := buildDeferredArmEnv(t, "def-sib-intentdeny", nil, nil)
	env.orch.revertLog = moveIntentDenyLog{env.orch.revertLog}
	_, err := env.orch.Execute(t.Context(), pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false))
	require.Error(t, err)
	assert.ErrorContains(t, err, "journal deferred sibling move intent")
}
