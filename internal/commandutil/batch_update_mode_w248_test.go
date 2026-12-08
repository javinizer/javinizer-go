package commandutil

// Regression pins for #248 codex P2 (F1):
//
// F1 — persisted CLI update jobs misclassified as organize: a non-dry-run
// `update` run must persist the API's update identity on the jobs row
// (update=true + operation_mode=metadata-artwork, the same projection the
// API's leave-in-place plan commits) instead of update=false + empty mode.
//
// Fixtures follow batch_history_w244_test.go conventions: the
// loopback LibreDMM fixture supplies synthetic metadata, and
// all paths are built with filepath.Join/t.TempDir (never POSIX literals) so
// the tests stay Windows-safe.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setupSingleFileBatch writes a one-file fixture: src/<ID>.mp4 matched by the
// loopback fixture. The update run leaves the video in place; the sort control
// copies it into a separate dest root.
func setupSingleFileBatch(t *testing.T, id string) (configPath, src, dest, dbPath string) {
	t.Helper()

	tmpDir := t.TempDir()
	src = filepath.Join(tmpDir, "src")
	dest = filepath.Join(tmpDir, "dest")
	require.NoError(t, os.MkdirAll(src, 0o700))
	require.NoError(t, os.MkdirAll(dest, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(src, id+".mp4"), []byte("fake video"), 0o600))

	dbPath = filepath.Join(tmpDir, "javinizer.db")
	cfg := config.DefaultConfig(nil, nil)
	testutil.ConfigureLocalScraper(t, cfg, false)
	cfg.Database.DSN = dbPath
	cfg.Database.LogLevel = "silent"
	cfg.Matching.Extensions = []string{".mp4"}
	cfg.Matching.MinSizeMB = 0
	cfg.Output.Template.FolderFormat = "<ID>"
	cfg.Output.Template.SubfolderFormat = []string{}
	cfg.Output.Template.FileFormat = "<ID>"
	cfg.Output.Operation.RenameFile = true
	// Media downloads are irrelevant to these metadata/organize regressions.
	cfg.Output.Download.DownloadCover = false
	cfg.Output.Download.DownloadPoster = false
	cfg.Output.Download.DownloadExtrafanart = false
	cfg.Output.Download.DownloadTrailer = false
	cfg.Output.Download.DownloadActress = false

	configPath = filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, config.Save(cfg, configPath))
	return configPath, src, dest, dbPath
}

// ---------------------------------------------------------------------------
// F1: persisted job identity pins
// ---------------------------------------------------------------------------

// TestCLIApplyOptions_ToApplyPhaseConfig_UpdateModeJobIdentity pins the
// ApplyPhaseConfig-side mapping an update-mode apply commits onto the job at
// apply entry: the same identity an API leave-in-place batch carries.
func TestCLIApplyOptions_ToApplyPhaseConfig_UpdateModeJobIdentity(t *testing.T) {
	upd := CLIApplyOptions{SkipOrganize: true}.ToApplyPhaseConfig()
	require.NotNil(t, upd.Update, "update mode must commit an explicit update=true")
	assert.True(t, *upd.Update)
	assert.Equal(t, operationmode.OperationModeMetadataArtwork, upd.OperationModeOverride,
		"CLI update (leave-in-place) must persist the API update path's mode")

	org := CLIApplyOptions{}.ToApplyPhaseConfig()
	require.NotNil(t, org.Update, "organize mode must commit an explicit update=false")
	assert.False(t, *org.Update)
	assert.Equal(t, operationmode.OperationMode(""), org.OperationModeOverride,
		"organize runs keep an empty mode override so the organizer's configured mode still governs planning")
}

// TestRunBatchCommand_UpdateMode_PersistsUpdateJobIdentity is the F1 core
// pin: a live CLI update run must persist a jobs row reading update=true +
// mode metadata-artwork (NOT misclassified as organize), and its eventlog
// audit must carry the update taxonomy (nfo_gen "Updated <id>", zero
// file_move events) with the video left in place.
func TestRunBatchCommand_UpdateMode_PersistsUpdateJobIdentity(t *testing.T) {
	configPath, src, _, dbPath := setupSingleFileBatch(t, "GOOD-701")

	resolved, err := workflow.ResolveSeamStrings(workflow.SeamStringsInput{})
	require.NoError(t, err)

	var buf bytes.Buffer
	runErr := RunBatchCommand(context.Background(), &buf, BatchCommandOptions{
		ConfigFile:   configPath,
		SourcePath:   src,
		Destination:  src, // update mode: files stay in place (mirrors the update command)
		Recursive:    true,
		SkipOrganize: true,
		GenerateNFO:  true,
		CommandLabel: "Javinizer Update",
		ActionVerb:   "Updating metadata",
		Resolved:     resolved,
	})
	require.NoError(t, runErr)
	batchID := batchIDFromOutput(t, buf.String())

	ctx := context.Background()
	db := openAssertionDB(t, dbPath)
	repos := db.Repositories()

	// (i) jobs row: update identity persisted, not organize-misclassified.
	job, err := repos.JobRepo.FindByID(ctx, batchID)
	require.NoError(t, err, "jobs row for the CLI update batch must persist")
	require.NotNil(t, job)
	assert.True(t, job.Update, "update run must persist update=true, not the default false")
	assert.Equal(t, operationmode.OperationModeMetadataArtwork, job.OperationModeOverride,
		"update run must persist the API leave-in-place mode, not the empty/organize default")

	// (ii) eventlog: update taxonomy — an nfo_gen "Updated" info event and
	// NO file_move events (an in-place metadata refresh is not a file move).
	updateEvents, err := repos.EventRepo.FindFiltered(ctx, database.EventFilter{
		EventType: models.EventCategoryOrganize,
		Source:    "nfo_gen",
	}, 50, 0)
	require.NoError(t, err)
	require.NotEmpty(t, updateEvents, "update run must emit nfo_gen audit events")
	assert.Equal(t, "Updated GOOD-701", updateEvents[0].Message)
	assert.Equal(t, models.SeverityInfo, updateEvents[0].Severity)

	fileMoveEvents, err := repos.EventRepo.FindFiltered(ctx, database.EventFilter{
		EventType: models.EventCategoryOrganize,
		Source:    "file_move",
	}, 50, 0)
	require.NoError(t, err)
	assert.Empty(t, fileMoveEvents, "update run must never emit file_move events")

	// (iii) update semantics: the video stayed in place and the metadata
	// refresh still produced its NFO next to the removed-nowhere source.
	assert.FileExists(t, filepath.Join(src, "GOOD-701.mp4"))
	assert.FileExists(t, filepath.Join(src, "GOOD-701.nfo"))
	assert.NoDirExists(t, filepath.Join(src, "GOOD-701"),
		"update mode must not organize the video into a folder")
}

// TestRunBatchCommand_OrganizeMode_PersistsUpdateFalseJobIdentity is the F1
// control: a live sort run keeps update=false so update batches and sort
// batches classify disjointly.
func TestRunBatchCommand_OrganizeMode_PersistsUpdateFalseJobIdentity(t *testing.T) {
	configPath, src, dest, dbPath := setupSingleFileBatch(t, "GOOD-702")

	var buf bytes.Buffer
	err := RunBatchCommand(context.Background(), &buf, BatchCommandOptions{
		ConfigFile:   configPath,
		SourcePath:   src,
		Destination:  dest,
		Recursive:    true,
		GenerateNFO:  true,
		CommandLabel: "Javinizer Sort",
		ActionVerb:   "Processing files",
		Resolved:     &workflow.ResolvedSeamStrings{},
	})
	require.NoError(t, err)
	batchID := batchIDFromOutput(t, buf.String())

	ctx := context.Background()
	db := openAssertionDB(t, dbPath)
	job, err := db.Repositories().JobRepo.FindByID(ctx, batchID)
	require.NoError(t, err)
	require.NotNil(t, job)
	assert.False(t, job.Update, "sort must persist update=false")
	assert.Empty(t, string(job.OperationModeOverride),
		"sort persists no mode override — consumers read it as organize, unchanged")
	assert.Equal(t, models.JobStatusOrganized, job.Status)
}
