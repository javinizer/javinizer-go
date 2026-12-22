package genre

import (
	"context"
	"errors"
	"fmt"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/config"
)

const (
	originalKey                  = "original"
	originalRequiredMessage      = "original is required"
	messageResponseKey           = "message"
	genreStoreUnavailableMessage = "genre config store is not configured"
)

// ErrGenreConfigStoreNotConfigured is returned when no runtime/config backs the store (noop store writes, or RuntimeGenreConfigStore before runtime init).
var ErrGenreConfigStoreNotConfigured = errors.New(genreStoreUnavailableMessage)

// GenreConfigStore provides read/write access to the config-backed genre lists managed from the Genres page: ignore_genres (excluded from scraping) and favorite genres (the quick-apply list).
type GenreConfigStore interface {
	GetIgnoreGenres(ctx context.Context) ([]string, error)
	SetIgnoreGenres(ctx context.Context, genres []string) error
	GetFavoriteGenres(ctx context.Context) ([]string, error)
	SetFavoriteGenres(ctx context.Context, genres []string) error

	AddIgnoreGenre(ctx context.Context, genre string) (result []string, changed bool, err error)
	RemoveIgnoreGenre(ctx context.Context, genre string) (result []string, changed bool, err error)
	AddFavoriteGenre(ctx context.Context, genre string) (result []string, changed bool, err error)
	RemoveFavoriteGenre(ctx context.Context, genre string) (result []string, changed bool, err error)
}

type noopGenreConfigStore struct{}

func (noopGenreConfigStore) GetIgnoreGenres(context.Context) ([]string, error) {
	return []string{}, nil
}
func (noopGenreConfigStore) SetIgnoreGenres(context.Context, []string) error {
	return ErrGenreConfigStoreNotConfigured
}
func (noopGenreConfigStore) GetFavoriteGenres(context.Context) ([]string, error) {
	return []string{}, nil
}
func (noopGenreConfigStore) SetFavoriteGenres(context.Context, []string) error {
	return ErrGenreConfigStoreNotConfigured
}
func (noopGenreConfigStore) AddIgnoreGenre(context.Context, string) ([]string, bool, error) {
	return nil, false, ErrGenreConfigStoreNotConfigured
}
func (noopGenreConfigStore) RemoveIgnoreGenre(context.Context, string) ([]string, bool, error) {
	return nil, false, ErrGenreConfigStoreNotConfigured
}
func (noopGenreConfigStore) AddFavoriteGenre(context.Context, string) ([]string, bool, error) {
	return nil, false, ErrGenreConfigStoreNotConfigured
}
func (noopGenreConfigStore) RemoveFavoriteGenre(context.Context, string) ([]string, bool, error) {
	return nil, false, ErrGenreConfigStoreNotConfigured
}

// RuntimeGenreConfigStore is the production GenreConfigStore.
type RuntimeGenreConfigStore struct {
	rt         *core.APIRuntime
	configFile string
}

// NewRuntimeGenreConfigStore binds a store to the given runtime and config file.
func NewRuntimeGenreConfigStore(rt *core.APIRuntime, configFile string) *RuntimeGenreConfigStore {
	return &RuntimeGenreConfigStore{rt: rt, configFile: configFile}
}

func (s *RuntimeGenreConfigStore) requireRuntime() error {
	if s.rt == nil {
		return fmt.Errorf("%w: runtime is not initialized", ErrGenreConfigStoreNotConfigured)
	}
	if s.rt.GetRuntime() == nil {
		return fmt.Errorf("%w: runtime state is not initialized", ErrGenreConfigStoreNotConfigured)
	}
	return nil
}

func (s *RuntimeGenreConfigStore) getList(selectList func(*config.Config) *[]string) ([]string, error) {
	if err := s.requireRuntime(); err != nil {
		return nil, err
	}
	return cloneStrings(*selectList(s.rt.Deps().CoreDeps.GetConfig())), nil
}

func (s *RuntimeGenreConfigStore) mutateListItem(selectList func(*config.Config) *[]string, genre string, add bool) ([]string, bool, error) {
	var result []string
	var changed bool
	err := s.persist(func(cfg *config.Config) {
		target := selectList(cfg)
		has := containsString(*target, genre)
		if (add && has) || (!add && !has) {
			result = cloneStrings(*target)
			return
		}
		if add {
			result = append(cloneStrings(*target), genre)
		} else {
			result = removeString(*target, genre)
		}
		changed = true
		*target = result
	})
	return result, changed, err
}

// GetIgnoreGenres returns the current ignore_genres list from the live config.
func (s *RuntimeGenreConfigStore) GetIgnoreGenres(_ context.Context) ([]string, error) {
	return s.getList(func(cfg *config.Config) *[]string { return &cfg.Metadata.IgnoreGenres })
}

// SetIgnoreGenres persists a new ignore_genres list and publishes it to the live config.
func (s *RuntimeGenreConfigStore) SetIgnoreGenres(_ context.Context, genres []string) error {
	return s.persist(func(cfg *config.Config) { cfg.Metadata.IgnoreGenres = genres })
}

// GetFavoriteGenres returns the current favorite genres list from the live config.
func (s *RuntimeGenreConfigStore) GetFavoriteGenres(_ context.Context) ([]string, error) {
	return s.getList(func(cfg *config.Config) *[]string { return &cfg.WebUI.Favorites.Genre })
}

// SetFavoriteGenres persists a new favorites list and publishes it to the live config.
func (s *RuntimeGenreConfigStore) SetFavoriteGenres(_ context.Context, genres []string) error {
	return s.persist(func(cfg *config.Config) { cfg.WebUI.Favorites.Genre = genres })
}

// AddIgnoreGenre atomically appends genre to ignore_genres.
func (s *RuntimeGenreConfigStore) AddIgnoreGenre(_ context.Context, genre string) ([]string, bool, error) {
	return s.mutateListItem(func(cfg *config.Config) *[]string { return &cfg.Metadata.IgnoreGenres }, genre, true)
}

// RemoveIgnoreGenre atomically removes genre from ignore_genres.
func (s *RuntimeGenreConfigStore) RemoveIgnoreGenre(_ context.Context, genre string) ([]string, bool, error) {
	return s.mutateListItem(func(cfg *config.Config) *[]string { return &cfg.Metadata.IgnoreGenres }, genre, false)
}

// AddFavoriteGenre atomically appends genre to the favorites list.
func (s *RuntimeGenreConfigStore) AddFavoriteGenre(_ context.Context, genre string) ([]string, bool, error) {
	return s.mutateListItem(func(cfg *config.Config) *[]string { return &cfg.WebUI.Favorites.Genre }, genre, true)
}

// RemoveFavoriteGenre atomically removes genre from the favorites list.
func (s *RuntimeGenreConfigStore) RemoveFavoriteGenre(_ context.Context, genre string) ([]string, bool, error) {
	return s.mutateListItem(func(cfg *config.Config) *[]string { return &cfg.WebUI.Favorites.Genre }, genre, false)
}

func (s *RuntimeGenreConfigStore) persist(mutate func(*config.Config)) error {
	if err := s.requireRuntime(); err != nil {
		return err
	}
	var persistErr error
	s.rt.GetRuntime().WithConfigUpdateLock(func() {
		base := s.rt.DiskConfigSnapshot()
		if base == nil {
			base = s.rt.Deps().CoreDeps.GetConfig()
		}
		persistedCfg := base.Clone()
		mutate(persistedCfg)

		sparseCtx, err := s.rt.SparseSaveContext()
		if err != nil {
			persistErr = fmt.Errorf("failed to prepare genre config save: %w", err)
			return
		}
		if err := config.NewConfigStorage(nil, nil).SaveSparse(persistedCfg, s.configFile, sparseCtx); err != nil {
			persistErr = fmt.Errorf("failed to save genre config: %w", err)
			return
		}

		runtimeCfg := persistedCfg.Clone()
		config.ApplyEnvironmentOverrides(runtimeCfg)
		s.rt.PublishPersistedConfig(runtimeCfg, persistedCfg)
	})
	return persistErr
}

func cloneStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return append([]string{}, s...)
}
