package worker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type downloadAndOrganizeWorkflow struct {
	org *organizer.Organizer
	dl  *downloader.Downloader
}

func (w *downloadAndOrganizeWorkflow) Scrape(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	return nil, nil, nil
}

func (w *downloadAndOrganizeWorkflow) Preview(context.Context, workflow.PreviewCmd) (*workflow.PreviewResult, error) {
	return nil, nil
}

func (w *downloadAndOrganizeWorkflow) Compare(context.Context, workflow.CompareCmd) (*workflow.CompareResult, error) {
	return nil, nil
}

func (w *downloadAndOrganizeWorkflow) ScanAndMatch(context.Context, workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	return nil, nil
}

func (w *downloadAndOrganizeWorkflow) PlanDuplicatePriming(ctx context.Context, cmd workflow.ApplyCmd) (organizer.DuplicatePriming, error) {
	plan, err := w.org.PlanOrganize(ctx, organizer.OrganizeCmd{
		Match:            cmd.Match,
		Movie:            cmd.Movie,
		DestDir:          cmd.DestPath,
		ForceUpdate:      cmd.Organize.ForceUpdate,
		MoveFiles:        cmd.Organize.MoveFiles,
		OperationMode:    cmd.OperationMode,
		DuplicateTracker: cmd.Organize.DuplicateTracker,
	})
	if err != nil {
		return organizer.DuplicatePriming{}, err
	}
	return organizer.DuplicatePriming{
		SourcePath: plan.SourcePath,
		TargetPath: plan.TargetPath,
		WillMove:   plan.WillMove,
	}, nil
}

func (w *downloadAndOrganizeWorkflow) Apply(ctx context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	res, err := w.org.Organize(ctx, organizer.OrganizeCmd{
		Match:            cmd.Match,
		Movie:            cmd.Movie,
		DestDir:          cmd.DestPath,
		ForceUpdate:      cmd.Organize.ForceUpdate,
		MoveFiles:        cmd.Organize.MoveFiles,
		OperationMode:    cmd.OperationMode,
		DuplicateTracker: cmd.Organize.DuplicateTracker,
	})
	if err != nil {
		return nil, err
	}
	_, dlErr := w.dl.Download(ctx, downloader.DownloadCmd{
		Movie:                  cmd.Movie,
		DestDir:                res.FolderPath,
		OverwriteExistingMedia: cmd.OverwriteExistingMedia,
		Dedup:                  cmd.Dedup,
		DedupOwnerKey:          cmd.DedupOwnerKey,
		DedupLogicalKey:        cmd.DedupLogicalKey,
	})
	if dlErr != nil {
		return nil, dlErr
	}
	return &workflow.ApplyResult{Movie: cmd.Movie, OrganizeResult: res}, nil
}

func TestApplyPhase_StationaryResidentAndEarlierMover_NoDownloadOwnerDeadlock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0xFF, 0xD9})
	}))
	defer srv.Close()

	for _, maxWorkers := range []int{1, 2} {
		name := "single-worker"
		if maxWorkers > 1 {
			name = "multi-worker"
		}
		t.Run(name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			dest := "/zzz/dest"
			moverPath := "/aaa/ABC-123.mkv"
			residentPath := filepath.Join(dest, "ABC-123", "ABC-123.mkv")
			require.NoError(t, fs.MkdirAll(filepath.Dir(moverPath), 0o755))
			require.NoError(t, fs.MkdirAll(filepath.Dir(residentPath), 0o755))
			require.NoError(t, afero.WriteFile(fs, moverPath, []byte("mover"), 0o644))
			require.NoError(t, afero.WriteFile(fs, residentPath, []byte("resident"), 0o644))

			org := organizer.NewOrganizer(fs, &organizer.Config{
				FolderFormat:  "<ID>",
				FileFormat:    "<ID>",
				RenameFile:    true,
				OperationMode: operationmode.OperationModeOrganize,
			}, nil, nil)
			dlCfg := &downloader.Config{
				DownloadPoster: true,
				PosterFormat:   "<ID>-poster.jpg",
			}
			dl := downloader.NewDownloader(srv.Client(), fs, dlCfg, nil)
			wf := &downloadAndOrganizeWorkflow{org: org, dl: dl}

			inputs := makeApplyInputs(wf)
			inputs.Concurrency = concurrencyConfig{MaxWorkers: maxWorkers, WorkerTimeout: 2 * time.Second}
			inputs.Destination = dest
			for _, p := range []string{moverPath, residentPath} {
				m := &models.Movie{
					ID:    "ABC-123",
					Title: "Test",
				}
				m.Poster.PosterURL = srv.URL + "/poster.jpg"
				inputs.Results[p] = &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: p, Name: filepath.Base(p), Extension: ".mkv", MovieID: "ABC-123"},
					Status:        models.JobStatusCompleted,
					Movie:         m,
				}
			}
			var failed sync.Map
			cfg := ApplyPhaseConfig{
				OrganizeOptions:        workflow.OrganizeOptions{MoveFiles: true},
				Download:               true,
				OverwriteExistingMedia: true,
				Destination:            dest,
				OnFileFailed:           func(filePath, errMsg string) { failed.Store(filePath, errMsg) },
			}

			done := make(chan struct{})
			go func() {
				defer close(done)
				NewApplyPhase().Run(context.Background(), inputs, cfg)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("apply phase deadlocked with MaxWorkers=%d", maxWorkers)
			}

			_, residentFailed := failed.Load(residentPath)
			assert.False(t, residentFailed, "stationary resident must succeed without deadlocking on mover's download claim")
		})
	}
}

type failingOwnerDownloadWorkflow struct {
	failPath string
	dl       *downloader.Downloader
}

func (w *failingOwnerDownloadWorkflow) Scrape(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	return nil, nil, nil
}

func (w *failingOwnerDownloadWorkflow) Preview(context.Context, workflow.PreviewCmd) (*workflow.PreviewResult, error) {
	return nil, nil
}

func (w *failingOwnerDownloadWorkflow) Compare(context.Context, workflow.CompareCmd) (*workflow.CompareResult, error) {
	return nil, nil
}

func (w *failingOwnerDownloadWorkflow) ScanAndMatch(context.Context, workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	return nil, nil
}

func (w *failingOwnerDownloadWorkflow) Apply(ctx context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	if cmd.Match.Path == w.failPath {
		return nil, errors.New("organize failed before download")
	}
	_, dlErr := w.dl.Download(ctx, downloader.DownloadCmd{
		Movie:                  cmd.Movie,
		DestDir:                cmd.DestPath,
		OverwriteExistingMedia: cmd.OverwriteExistingMedia,
		Dedup:                  cmd.Dedup,
		DedupOwnerKey:          cmd.DedupOwnerKey,
		DedupLogicalKey:        cmd.DedupLogicalKey,
	})
	if dlErr != nil {
		return nil, dlErr
	}
	return &workflow.ApplyResult{Movie: cmd.Movie}, nil
}

func TestApplyPhase_PreApplyRekeyOwnerFailureReleasesPostHookClaim(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0xFF, 0xD9})
	}))
	defer srv.Close()

	fs := afero.NewMemMapFs()
	dest := "/dest"
	require.NoError(t, fs.MkdirAll(dest, 0o755))

	dl := downloader.NewDownloader(srv.Client(), fs, &downloader.Config{
		DownloadPoster: true,
		PosterFormat:   "<ID>-poster.jpg",
	}, nil)

	ownerPath := "/src/a-part1.mkv"
	siblingPath := "/src/b-part2.mkv"
	wf := &failingOwnerDownloadWorkflow{failPath: ownerPath, dl: dl}

	inputs := makeApplyInputs(wf)
	inputs.Concurrency = concurrencyConfig{MaxWorkers: 2, WorkerTimeout: 2 * time.Second}
	inputs.Destination = dest
	for _, p := range []string{ownerPath, siblingPath} {
		m := &models.Movie{ID: "OLD-100", Title: "Test"}
		m.Poster.PosterURL = srv.URL + "/poster.jpg"
		inputs.Results[p] = &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: p, Name: filepath.Base(p), Extension: ".mkv", MovieID: "OLD-100"},
			Status:        models.JobStatusCompleted,
			Movie:         m,
		}
	}

	var failed sync.Map
	cfg := ApplyPhaseConfig{
		Download:               true,
		OverwriteExistingMedia: true,
		Destination:            dest,
		PreApplyFunc: func(_ context.Context, afc *ApplyFileContext) error {
			rekeyed := afc.Movie.Clone()
			rekeyed.ID = "NEW-200"
			afc.Movie = rekeyed
			afc.Match.MovieID = "NEW-200"
			return nil
		},
		OnFileFailed: func(filePath, errMsg string) { failed.Store(filePath, errMsg) },
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		NewApplyPhase().Run(context.Background(), inputs, cfg)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("apply phase deadlocked waiting for rekeyed owner download claim")
	}

	_, ownerFailed := failed.Load(ownerPath)
	_, siblingFailed := failed.Load(siblingPath)
	assert.True(t, ownerFailed)
	assert.False(t, siblingFailed)
	exists, err := afero.Exists(fs, filepath.Join(dest, "NEW-200-poster.jpg"))
	require.NoError(t, err)
	assert.True(t, exists)
}
