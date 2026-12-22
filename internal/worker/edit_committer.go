package worker

import (
	"context"
	"fmt"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

// EditTransactor is the composite SQLite transaction seam for review edits (POSTER-WRITE-HARDENING D4).
type EditTransactor interface {
	WithEditTx(ctx context.Context, fn func(u database.EditUnit) error) error
}

// ActressRenamePlan describes one actress name-field rename by primary key.
type ActressRenamePlan struct {
	ID           uint
	FirstName    string
	LastName     string
	JapaneseName string
	ThumbURL     string
	ThumbEdited  bool
}

// EditCommitPlan is the complete atomic unit of a review-edit commit.
type EditCommitPlan struct {
	UpsertMovie        *models.Movie
	RenderDisplayTitle database.DisplayTitleRenderer

	MutateMovieID string
	MutateMovie   func(m *models.Movie)

	Renames []ActressRenamePlan

	EnvelopeFn func() (*models.Job, error)

	EnvelopeGenerationCommitted func(uint64)

	Validate func(context.Context, database.EditUnit) error

	Publish func() error
}

func commitOrUpsertEnvelope(ctx context.Context, repo database.JobRepositoryInterface, row *models.Job) (uint64, bool, error) {
	if committer, ok := repo.(database.EnvelopeCommitter); ok {
		accepted, err := committer.CommitEnvelope(ctx, row, row.EnvelopeGeneration)
		return accepted, err == nil, err
	}
	return row.EnvelopeGeneration, false, repo.Upsert(ctx, row)
}

func upsertPlanMovie(ctx context.Context, repo database.MovieRepositoryInterface, plan *EditCommitPlan) (*models.Movie, error) {
	var saved *models.Movie
	var err error
	if plan.RenderDisplayTitle != nil {
		saved, err = database.UpsertWithDisplayTitle(ctx, repo, plan.UpsertMovie, nil, nil, plan.RenderDisplayTitle)
	} else {
		saved, err = repo.Upsert(ctx, plan.UpsertMovie)
	}
	if err != nil {
		return nil, fmt.Errorf("persist movie update: %w", err)
	}
	return saved, nil
}

// HasDBLegs reports whether the plan carries any database writes.
func (p *EditCommitPlan) HasDBLegs() bool {
	if p == nil {
		return false
	}
	return p.UpsertMovie != nil || p.MutateMovie != nil || len(p.Renames) > 0 || p.EnvelopeFn != nil
}

// EditCommitter executes EditCommitPlans inside one composite transaction.
type EditCommitter struct {
	tx       EditTransactor
	locks    *keyedMutexRegistry
	jobKey   string
	famLocks *keyedMutexRegistry
}

// NewEditCommitter binds the tx seam to one job's envelope lock key; famLocks gates the actress-rename leg per actress ID.
func NewEditCommitter(tx EditTransactor, locks *keyedMutexRegistry, jobKey string, famLocks *keyedMutexRegistry) *EditCommitter {
	return &EditCommitter{tx: tx, locks: locks, jobKey: jobKey, famLocks: famLocks}
}

// Commit runs the plan atomically.
func (c *EditCommitter) Commit(ctx context.Context, plan *EditCommitPlan) error {
	if c == nil || c.tx == nil {
		return fmt.Errorf("edit committer requires a transaction seam")
	}
	if c.locks != nil && c.jobKey != "" {
		release := c.locks.Acquire(c.jobKey)
		defer release()
	}
	if plan == nil || !plan.HasDBLegs() {
		if plan != nil && plan.Publish != nil {
			return plan.Publish()
		}
		return nil
	}
	if c.famLocks != nil && len(plan.Renames) > 0 {
		keys := make([]string, 0, len(plan.Renames))
		for _, rn := range plan.Renames {
			keys = append(keys, fmt.Sprintf("actress:%d", rn.ID))
		}
		release := c.famLocks.AcquireMany(keys)
		defer release()
	}

	var acceptedGeneration uint64
	generationCommitted := false
	if err := c.tx.WithEditTx(ctx, func(u database.EditUnit) error {
		if plan.Validate != nil {
			if err := plan.Validate(ctx, u); err != nil {
				return err
			}
		}
		if err := ApplyActressRenames(ctx, u.Actresses, plan.Renames); err != nil {
			return err
		}
		if plan.UpsertMovie != nil {
			saved, err := upsertPlanMovie(ctx, u.Movies, plan)
			if err != nil {
				return err
			}
			if saved != nil {
				plan.UpsertMovie.Credits = saved.Clone().Credits
			}
		}
		if plan.MutateMovie != nil && plan.MutateMovieID != "" {
			existing, err := u.Movies.FindByID(ctx, plan.MutateMovieID)
			switch {
			case err != nil && !database.IsNotFound(err):
				return fmt.Errorf("find movie %s: %w", plan.MutateMovieID, err)
			case err != nil || existing == nil:
				logging.Warnf("movie %s not found for in-tx mutation; skipping", plan.MutateMovieID)
			default:
				plan.MutateMovie(existing)
				if _, err := u.Movies.Upsert(ctx, existing); err != nil {
					return fmt.Errorf("persist mutated movie %s: %w", plan.MutateMovieID, err)
				}
			}
		}
		if plan.EnvelopeFn != nil {
			row, err := plan.EnvelopeFn()
			if err != nil {
				return fmt.Errorf("encode envelope: %w", err)
			}
			if row != nil {
				accepted, committed, err := commitOrUpsertEnvelope(ctx, u.Jobs, row)
				if err != nil {
					return fmt.Errorf("persist job envelope: %w", err)
				}
				if committed {
					acceptedGeneration = accepted
					generationCommitted = true
					row.EnvelopeGeneration = accepted
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if plan.Publish != nil {
		if err := plan.Publish(); err != nil {
			return fmt.Errorf("publish committed edit: %w", err)
		}
	}
	if generationCommitted && plan.EnvelopeGenerationCommitted != nil {
		plan.EnvelopeGenerationCommitted(acceptedGeneration)
	}
	return nil
}
