package workflow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func TestCrossPackageCoverageEdges(t *testing.T) {
	ctx := context.Background()

	var nilReg *scraperutil.ScraperRegistry
	assert.Nil(t, nilReg.CollectDownloadProxyResolvers(nil))

	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(ctx))

	assert.Error(t, database.NewActressRepository(db).RenameIdentityFields(ctx, 0, "A", "B", "C", ""))

	memfs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(memfs, "/test.nfo", []byte("<movie><title>T</title><thumb>https://example.com/fallback.jpg</thumb></movie>"), 0o644))
	parsed, err := nfo.ParseNFO(memfs, "/test.nfo")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/fallback.jpg", parsed.Movie.Poster.CoverURL)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	dl := downloader.NewDownloader(srv.Client(), afero.NewMemMapFs(), &downloader.Config{
		DownloadTrailer: true,
		DownloadActress: true,
		ActressFolder:   ".actors",
	}, nil)
	movie := &models.Movie{
		ID:         "IPX-001",
		TrailerURL: srv.URL + "/trailer.mp4",
		Actresses:  []models.Actress{{FirstName: "Jane", LastName: "Doe", ThumbURL: srv.URL + "/a.jpg"}},
	}
	_, _ = dl.Download(ctx, downloader.DownloadCmd{Movie: movie, DestDir: "/out"})

	cancelledCtx, cancel := context.WithCancel(ctx)
	cancel()
	_, _ = dl.Download(cancelledCtx, downloader.DownloadCmd{Movie: movie, DestDir: "/out2"})

	opRepo := database.NewBatchFileOperationRepository(db)
	fs := afero.NewOsFs()
	dir := t.TempDir()

	disabled := false
	disabledLedger, err := json.Marshal(models.GeneratedFilesJSON{
		UndoRetention: &disabled,
		ApplyTerminal: &models.ApplyTerminal{Outcome: "success"},
	})
	require.NoError(t, err)
	require.NoError(t, opRepo.Create(ctx, &models.BatchFileOperation{
		BatchJobID:     "job-disabled",
		MovieID:        "IPX-001",
		OriginalPath:   filepath.Join(dir, "orig.mp4"),
		NewPath:        filepath.Join(dir, "new.mp4"),
		OperationType:  models.OperationTypeMove,
		GeneratedFiles: string(disabledLedger),
		RevertStatus:   models.RevertStatusApplied,
	}))
	rev := history.NewReverter(fs, opRepo)
	res, err := rev.RevertBatch(ctx, "job-disabled")
	require.NoError(t, err)
	assert.Equal(t, 1, res.Failed)

	destPath := filepath.Join(dir, "poster.jpg")
	backupPath := filepath.Join(dir, "poster.jpg.bak")
	require.NoError(t, afero.WriteFile(fs, destPath, []byte("foreign-bytes"), 0o644))
	require.NoError(t, afero.WriteFile(fs, backupPath, []byte("backup-bytes"), 0o644))
	replLedger, err := json.Marshal(models.GeneratedFilesJSON{
		Replacements: []models.ReplacementEntry{{
			Destination:     destPath,
			Backup:          backupPath,
			DestSeq:         1,
			Installed:       true,
			InstalledSHA256: "0000000000000000000000000000000000000000000000000000000000000000",
		}},
	})
	require.NoError(t, err)
	require.NoError(t, opRepo.Create(ctx, &models.BatchFileOperation{
		BatchJobID:     "job-foreign",
		MovieID:        "IPX-002",
		OriginalPath:   filepath.Join(dir, "orig2.mp4"),
		NewPath:        filepath.Join(dir, "new2.mp4"),
		OperationType:  models.OperationTypeMove,
		GeneratedFiles: string(replLedger),
		RevertStatus:   models.RevertStatusApplied,
	}))
	res2, err := rev.RevertBatch(ctx, "job-foreign")
	require.NoError(t, err)
	assert.Equal(t, 1, res2.Failed)
}
