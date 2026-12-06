package profile

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/testutil"
)

type faultProfileRepo struct {
	database.ProfileRepositoryInterface
	findBySlugErr error
	createErr     error
}

func (f *faultProfileRepo) FindBySlug(ctx context.Context, slug string) (*models.Profile, error) {
	if f.findBySlugErr != nil {
		return nil, f.findBySlugErr
	}
	return f.ProfileRepositoryInterface.FindBySlug(ctx, slug)
}

func (f *faultProfileRepo) Create(ctx context.Context, m *models.Profile) error {
	if f.createErr != nil {
		return f.createErr
	}
	return f.ProfileRepositoryInterface.Create(ctx, m)
}

func TestPersistNewProfile_RepoErrors(t *testing.T) {
	t.Setenv("JAVINIZER_DB", "")
	t.Setenv("JAVINIZER_HOME", t.TempDir())
	_, baseCfg := testutil.CreateTestConfig(t, func(c *config.Config) {
		c.Database.DSN = filepath.Join(t.TempDir(), "profiles.db")
		c.Database.LogLevel = "silent"
	})

	db, err := database.New(&database.Config{Type: "sqlite", DSN: baseCfg.Database.DSN, LogLevel: "silent"})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	baseRepo := database.NewProfileRepository(db)

	newProf := func(slug string) *profile.Profile {
		return &profile.Profile{
			ID:      "id-" + slug,
			Slug:    slug,
			Name:    "Profile " + slug,
			Version: 1,
		}
	}

	t.Run("FindBySlug unexpected error", func(t *testing.T) {
		repo := &faultProfileRepo{
			ProfileRepositoryInterface: baseRepo,
			findBySlugErr:              errors.New("db offline"),
		}
		err := persistNewProfile(context.Background(), baseCfg, repo, newProf("find-err"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to check existing profile slug")
	})

	for _, tc := range []struct {
		name      string
		createErr error
		wantMsg   string
	}{
		{name: "ErrDuplicateKey", createErr: database.ErrDuplicateKey, wantMsg: "already exists"},
		{name: "gorm ErrDuplicatedKey", createErr: gorm.ErrDuplicatedKey, wantMsg: "already exists"},
		{name: "sqlite unique constraint", createErr: sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintUnique}, wantMsg: "already exists"},
		{name: "generic create error", createErr: errors.New("disk full"), wantMsg: "failed to save profile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &faultProfileRepo{
				ProfileRepositoryInterface: baseRepo,
				createErr:                  tc.createErr,
			}
			err := persistNewProfile(context.Background(), baseCfg, repo, newProf("create-err"))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantMsg)
		})
	}
}
