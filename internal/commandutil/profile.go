package commandutil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// ErrProfileNotFound is returned when a requested profile cannot be found.
var ErrProfileNotFound = errors.New("profile not found")

// OpenProfileDB opens the configured database and runs startup migrations.
func OpenProfileDB(ctx context.Context, cfg *config.Config) (*database.DB, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config cannot be nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dsn := strings.TrimSpace(cfg.Database.DSN)
	if dsn != "" && dsn != ":memory:" && !strings.HasPrefix(dsn, "file:") {
		dbDir := filepath.Dir(dsn)
		if err := os.MkdirAll(dbDir, config.DirPerm); err != nil {
			return nil, fmt.Errorf("failed to create database directory: %w", err)
		}
	}
	db, err := database.New(&database.Config{
		Type:     cfg.Database.Type,
		DSN:      cfg.Database.DSN,
		LogLevel: cfg.Database.LogLevel,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to initialize database: %w", err)
	}
	if err := db.RunMigrationsOnStartup(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("failed to run migrations: %w", err)
	}
	return db, nil
}

// OpenDB opens the configured database, runs startup migrations, and seeds
// default word replacements and actress aliases.
func OpenDB(ctx context.Context, cfg *config.Config) (*database.DB, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := OpenProfileDB(ctx, cfg)
	if err != nil {
		return nil, err
	}
	database.SeedDefaultWordReplacements(ctx, database.NewWordReplacementRepository(db))
	database.SeedDefaultActressAliases(ctx, database.NewActressAliasRepository(db))
	return db, nil
}

// OpenCLIDB loads configFile, applies environment overrides, and opens the
// configured database without initializing scrapers.
func OpenCLIDB(ctx context.Context, configFile string) (*config.Config, *database.DB, error) {
	cfg, err := config.LoadOrCreate(configFile)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load config: %w", err)
	}
	config.ApplyEnvironmentOverrides(cfg)

	db, err := OpenDB(ctx, cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to initialize dependencies: %w", err)
	}
	return cfg, db, nil
}

// WithCLIDB opens the CLI database via OpenCLIDB, invokes fn, and closes the database.
func WithCLIDB(ctx context.Context, configFile string, fn func(*database.DB) error) error {
	_, db, err := OpenCLIDB(ctx, configFile)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	return fn(db)
}

// LoadProfileFromRepo loads and decodes a profile by ID, slug, or name.
func LoadProfileFromRepo(ctx context.Context, repo database.ProfileRepositoryInterface, key string) (*profile.Profile, error) {
	if repo == nil {
		return nil, fmt.Errorf("profile repository is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	trimmed := strings.TrimSpace(key)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: empty profile key", ErrProfileNotFound)
	}
	m, err := repo.FindByIDOrSlugOrName(ctx, trimmed)
	if err != nil {
		if database.IsNotFound(err) {
			return nil, fmt.Errorf("%w: %q", ErrProfileNotFound, trimmed)
		}
		return nil, fmt.Errorf("failed to load profile %q: %w", trimmed, err)
	}
	p, err := profile.DecodeModel(m)
	if err != nil {
		return nil, fmt.Errorf("failed to decode profile %q: %w", trimmed, err)
	}
	return p, nil
}

// LoadProfileByKeyWithDB loads a profile from an open database by key.
func LoadProfileByKeyWithDB(ctx context.Context, db *database.DB, key string) (*profile.Profile, error) {
	if db == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	return LoadProfileFromRepo(ctx, database.NewProfileRepository(db), key)
}

// LoadProfileByKey opens the database from config and loads a profile by key.
func LoadProfileByKey(ctx context.Context, cfg *config.Config, key string) (*profile.Profile, error) {
	db, err := OpenProfileDB(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	return LoadProfileByKeyWithDB(ctx, db, key)
}

// ResolveEffectiveConfig turns a base config, an optional profile and optional
// flag overrides into the config that runs, plus the registry it was
// finalized against.
func ResolveEffectiveConfig(base *config.Config, p *profile.Profile, applyFlags func(*config.Config), prepareContext string) (*config.Config, *scraperutil.ScraperRegistry, error) {
	if base == nil {
		return nil, nil, fmt.Errorf("config cannot be nil")
	}
	var target *config.Config
	if p != nil {
		merged, err := profile.ApplyProfile(base, p)
		if err != nil {
			return nil, nil, err
		}
		target = merged
	} else {
		target = base.Clone()
	}
	if applyFlags != nil {
		applyFlags(target)
	}
	if _, err := config.Prepare(target); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", prepareContext, err)
	}
	reg := NewRegisteredScraperRegistry(nil)
	if err := FinalizeAndValidateScrapers(target, reg); err != nil {
		return nil, nil, err
	}
	return target, reg, nil
}

// ResolveCLIConfigWithProfile loads config, applies an optional profile and flags, and prepares it.
func ResolveCLIConfigWithProfile(ctx context.Context, path, prepareContext, profileKey string, applyFlags func(*config.Config)) (*config.Config, *profile.Profile, error) {
	cfg, err := config.LoadOrCreate(path)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load config: %w", err)
	}
	config.ApplyEnvironmentOverrides(cfg)

	trimmedKey := strings.TrimSpace(profileKey)
	var p *profile.Profile
	if trimmedKey != "" {
		loaded, err := LoadProfileByKey(ctx, cfg, trimmedKey)
		if err != nil {
			return nil, nil, err
		}
		p = loaded
	}
	mergedCfg, _, err := ResolveEffectiveConfig(cfg, p, applyFlags, prepareContext)
	if err != nil {
		return nil, nil, err
	}
	return mergedCfg, p, nil
}
