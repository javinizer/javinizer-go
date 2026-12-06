package movie

import (
	"context"
	"time"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// WorkflowFunc returns a workflow instance for handling scrape and compare operations.
// This function type allows handlers to obtain a workflow without depending on
// *core.APIDeps directly — callers inject the factory at construction time.
type WorkflowFunc func() workflow.WorkflowInterface

// MovieDeps holds the dependencies that movie handlers need.
// Replaces the removed MovieService — handlers take this directly,
// matching the ActressDeps pattern used in the actress package.
type MovieDeps struct {
	MovieRepo            database.MovieRepositoryInterface
	HistoryRepo          database.HistoryRepositoryInterface
	WorkflowFn           WorkflowFunc
	PosterGen            poster.PosterGenerator
	PosterGenFn          func() poster.PosterGenerator
	AllowedDirs          []string
	AllowedDirsFn        func() []string
	SecurityCfg          *core.SecurityNarrowConfig
	SecurityCfgFn        func() *core.SecurityNarrowConfig
	RequestTimeoutFn     func() time.Duration
	BeginOfflineEvidence func(context.Context, bool) (context.Context, func(), error)
}

// NewMovieDeps creates a MovieDeps from the given repository and options.
func NewMovieDeps(movieRepo database.MovieRepositoryInterface, opts ...MovieDepsOption) MovieDeps {
	d := MovieDeps{MovieRepo: movieRepo}
	for _, opt := range opts {
		opt(&d)
	}
	return d
}

// MovieDepsOption configures a MovieDeps instance.
type MovieDepsOption func(*MovieDeps)

// WithHistoryRepo sets the history repository for recording scrape operations.
func WithHistoryRepo(r database.HistoryRepositoryInterface) MovieDepsOption {
	return func(d *MovieDeps) { d.HistoryRepo = r }
}

// WithWorkflow sets the workflow factory function for scrape and compare operations.
func WithWorkflow(fn WorkflowFunc) MovieDepsOption {
	return func(d *MovieDeps) { d.WorkflowFn = fn }
}

// WithAllowedDirs sets the allowed directories for NFO path validation.
func WithAllowedDirs(dirs []string) MovieDepsOption {
	return func(d *MovieDeps) { d.AllowedDirs = dirs }
}

// WithAllowedDirsFn sets a live getter for allowed directories so config reloads take effect immediately.
func WithAllowedDirsFn(fn func() []string) MovieDepsOption {
	return func(d *MovieDeps) { d.AllowedDirsFn = fn }
}

// WithSecurityConfig sets the full security configuration for NFO path validation.
func WithSecurityConfig(cfg *core.SecurityNarrowConfig) MovieDepsOption {
	return func(d *MovieDeps) { d.SecurityCfg = cfg }
}

// WithSecurityConfigFn sets a live getter for the full security configuration so config reloads take effect immediately.
func WithSecurityConfigFn(fn func() *core.SecurityNarrowConfig) MovieDepsOption {
	return func(d *MovieDeps) { d.SecurityCfgFn = fn }
}

// WithPosterGen sets the poster generator for temp poster creation during scrape/rescrape.
func WithPosterGen(pg poster.PosterGenerator) MovieDepsOption {
	return func(d *MovieDeps) { d.PosterGen = pg }
}

// WithPosterGenFn sets a live getter for the poster generator so config reloads take effect immediately.
func WithPosterGenFn(fn func() poster.PosterGenerator) MovieDepsOption {
	return func(d *MovieDeps) { d.PosterGenFn = fn }
}

// WithRequestTimeoutFn sets a getter that returns the live request timeout,
// so config reloads are reflected without re-registering routes.
func WithRequestTimeoutFn(fn func() time.Duration) MovieDepsOption {
	return func(d *MovieDeps) { d.RequestTimeoutFn = fn }
}

// getWorkflow returns a workflow instance or nil if unavailable.
func (d MovieDeps) getWorkflow() workflow.WorkflowInterface {
	if d.WorkflowFn == nil {
		return nil
	}
	return d.WorkflowFn()
}

func (d MovieDeps) getAllowedDirs() []string {
	if d.AllowedDirsFn != nil {
		return d.AllowedDirsFn()
	}
	return d.AllowedDirs
}

func (d MovieDeps) getSecurityConfig() *core.SecurityNarrowConfig {
	if d.SecurityCfgFn != nil {
		if cfg := d.SecurityCfgFn(); cfg != nil {
			return cfg
		}
	}
	if d.SecurityCfg != nil {
		return d.SecurityCfg
	}
	return &core.SecurityNarrowConfig{
		AllowedDirectories: d.getAllowedDirs(),
	}
}

func (d MovieDeps) getPosterGen() poster.PosterGenerator {
	if d.PosterGenFn != nil {
		return d.PosterGenFn()
	}
	return d.PosterGen
}

// FindByID returns a movie by ID.
func (d MovieDeps) FindByID(ctx context.Context, id string) (*models.Movie, error) {
	return d.MovieRepo.FindByID(ctx, id)
}

// List returns a paginated list of movies.
func (d MovieDeps) List(ctx context.Context, limit, offset int) ([]models.Movie, error) {
	return d.MovieRepo.List(ctx, limit, offset)
}

// WithOfflineEvidence supplies the independent read-only operation admission seam.
func WithOfflineEvidence(fn func(context.Context, bool) (context.Context, func(), error)) MovieDepsOption {
	return func(d *MovieDeps) { d.BeginOfflineEvidence = fn }
}
