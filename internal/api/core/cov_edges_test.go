package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type statOnlyFS struct {
	afero.Fs
	statFn func(string) (os.FileInfo, error)
}

func (s *statOnlyFS) Stat(name string) (os.FileInfo, error) {
	if s.statFn != nil {
		return s.statFn(name)
	}
	return s.Fs.Stat(name)
}

func TestAPICore_CoverageEdges(t *testing.T) {
	t.Run("deleted cwd fails filepath.Abs", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows does not allow removing active working directory")
		}
		root := t.TempDir()
		t.Chdir(root)
		require.NoError(t, os.Remove(root))
		v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{os.TempDir()}, nil, false, nil)
		_, err := v.ValidateDir("relative")
		require.Error(t, err)
	})

	t.Run("canonicalizePath non-Lstater stat fallback and non-ENOENT", func(t *testing.T) {
		dir := t.TempDir()
		v := NewPathValidatorWithUNC(&statOnlyFS{Fs: afero.NewOsFs()}, []string{dir}, nil, false, nil)
		got, err := v.canonicalizePath(filepath.Join(dir, "missing", "child"))
		require.NoError(t, err)
		assert.Contains(t, got, "child")

		boom := errors.New("stat wedged")
		vErr := NewPathValidatorWithUNC(&statOnlyFS{
			Fs:     afero.NewOsFs(),
			statFn: func(string) (os.FileInfo, error) { return nil, boom },
		}, []string{dir}, nil, false, nil)
		_, err = vErr.canonicalizePath(filepath.Join(dir, "missing", "child"))
		require.ErrorIs(t, err, apperrors.ErrPathUnresolvable)
	})

	t.Run("cross-package edges", func(t *testing.T) {
		ctx := context.Background()
		m := &models.Movie{ID: "IPX-001", Title: "IPX-001"}
		nfo.RemapParsedNFOTitleForMerge(m, "Scraped Title")
		assert.Equal(t, "IPX-001", m.Title)

		diffs := workflow.IdentifyDifferences(
			&models.Movie{Director: "Dir A", Runtime: 100},
			&models.Movie{Director: "Dir B", Runtime: 120},
			&models.Movie{Director: "Dir M", Runtime: 110},
		)
		assert.Len(t, diffs, 2)

		db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		require.NoError(t, db.RunMigrationsOnStartup(ctx))

		jobRepo := database.NewJobRepository(db)
		histRepo := database.NewHistoryRepository(db)
		js1 := worker.NewJobStore(jobRepo, nil, nil, "", nil, nil, worker.WithHistoryRepo(histRepo))
		require.NotNil(t, js1.CreateJob([]string{"/a.mp4"}))
		js2 := worker.NewJobStore(jobRepo, nil, nil, "", nil, nil, worker.WithHistoryRepo(histRepo))
		require.NotEmpty(t, js2.ListJobs())

		actressRepo := database.NewActressRepository(db)
		actress := &models.Actress{FirstName: "Old", LastName: "Name", JapaneseName: "旧名"}
		require.NoError(t, actressRepo.Create(ctx, actress))
		require.NoError(t, db.DB.Exec("DROP TABLE credit_collisions").Error)
		actress.JapaneseName = "新名"
		require.Error(t, actressRepo.Update(ctx, actress))
	})
}
