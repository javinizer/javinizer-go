package history

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/database"
	historypkg "github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/spf13/cobra"
)

var preRevertSweepTimeout = 30 * time.Second

var (
	preRevertScopedSweep = historypkg.SweepRootsOnStartupWithContext
	preRevertFullSweep   = historypkg.SweepOnStartupWithContext
	preRevertFindOps     = func(ctx context.Context, repo database.BatchFileOperationRepositoryInterface, batchID string) ([]models.BatchFileOperation, error) {
		return repo.FindByBatchJobID(ctx, batchID)
	}
)

func runPreRevertReplacementSweep(ctx context.Context, repo database.BatchFileOperationRepositoryInterface, batchID string) {
	sweepCtx, cancel := context.WithTimeout(ctx, preRevertSweepTimeout)
	done := make(chan struct{}, 1)
	go func() {
		defer func() { done <- struct{}{} }()
		ops, err := preRevertFindOps(sweepCtx, repo, batchID)
		if err != nil {
			logging.Warnf("pre-revert sweep: root resolution for batch %s failed (%v) — sweeping all journaled roots", batchID, err)
			preRevertFullSweep(sweepCtx, afero.NewOsFs(), repo)
		} else {
			preRevertScopedSweep(sweepCtx, afero.NewOsFs(), repo, historypkg.OperationSweepRoots(ops))
		}
	}()
	select {
	case <-done:
	case <-sweepCtx.Done():
		logging.Warnf("pre-revert sweep for batch %s: sweep exceeded %s budget; continuing with revert", batchID, preRevertSweepTimeout)
	}
	cancel()
}

// NewRevertCommand creates the revert subcommand for history.
func NewRevertCommand() *cobra.Command {
	revertCmd := &cobra.Command{
		Use:   "revert [batch-id]",
		Short: "Revert an organize batch job",
		Long:  `Revert file organization operations for a batch job, moving files back to their original paths and deleting generated NFO/images.`,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			configFile, _ := cmd.Flags().GetString("config")
			return runHistoryRevert(cmd, args, configFile)
		},
	}
	revertCmd.Flags().String("scrape-ids", "", "Comma-separated movie IDs to revert individually (e.g., ABC-123,DEF-456)")
	return revertCmd
}

func runHistoryRevert(cmd *cobra.Command, args []string, configFile string) error {
	batchID := args[0]

	scrapeIDsStr, _ := cmd.Flags().GetString("scrape-ids")
	var scrapeIDs []string
	if scrapeIDsStr != "" {
		for _, id := range strings.Split(scrapeIDsStr, ",") {
			trimmed := strings.TrimSpace(id)
			if trimmed != "" {
				scrapeIDs = append(scrapeIDs, trimmed)
			}
		}
	}

	return commandutil.WithCLIDB(context.Background(), configFile, func(db *database.DB) error {
		jobRepo := database.NewJobRepository(db)
		batchFileOpRepo := database.NewBatchFileOperationRepository(db)

		ctx := commandutil.CommandContext(cmd.Context())

		job, err := jobRepo.FindByID(ctx, batchID)
		if err != nil {
			return fmt.Errorf("batch job not found: %s", batchID)
		}

		if job.Status != models.JobStatusOrganized {
			return fmt.Errorf("job is not in organized status (current: %s). Only organized jobs can be reverted", job.Status)
		}

		runPreRevertReplacementSweep(ctx, batchFileOpRepo, batchID)

		reverter := historypkg.NewReverter(afero.NewOsFs(), batchFileOpRepo)

		var totalSucceeded, totalFailed, totalSkipped int
		var allOutcomes []historypkg.RevertFileResult
		var scrapeErrs []error

		if len(scrapeIDs) > 0 {
			for _, movieID := range scrapeIDs {
				result, err := reverter.RevertScrape(ctx, batchID, movieID)
				if err != nil {
					if errors.Is(err, historypkg.ErrBatchAlreadyReverted) {
						fmt.Printf("⚠️  Movie %s in batch %s is already reverted\n", movieID, batchID)
						continue
					}
					totalFailed++
					scrapeErrs = append(scrapeErrs, fmt.Errorf("movie %s: %w", movieID, err))
					fmt.Printf("❌ Failed to revert movie %s: %v\n", movieID, err)
					continue
				}

				fmt.Printf("Reverting %s: %d succeeded, %d failed\n", movieID, result.Succeeded, result.Failed)
				totalSucceeded += result.Succeeded
				totalSkipped += result.Skipped
				totalFailed += result.Failed
				allOutcomes = append(allOutcomes, result.Outcomes...)
			}

			hasPending, err := historypkg.HasPendingRevertOperations(ctx, batchFileOpRepo, batchID)
			if err != nil {
				fmt.Printf("⚠️  Failed to verify revert completion: %v\n", err)
			} else if !hasPending {
				if err := historypkg.MarkJobReverted(ctx, jobRepo, job); err != nil {
					fmt.Printf("⚠️  Failed to update job status: %v\n", err)
				}
			}
		} else {
			result, err := reverter.RevertBatch(ctx, batchID)
			if err != nil {
				if errors.Is(err, historypkg.ErrBatchAlreadyReverted) {
					fmt.Printf("⚠️  Batch %s is already reverted\n", batchID)
					return nil
				}
				if errors.Is(err, historypkg.ErrNoOperationsFound) {
					fmt.Printf("❌ No operations found for batch %s\n", batchID)
					return nil
				}
				return fmt.Errorf("failed to revert batch: %w", err)
			}

			totalSucceeded = result.Succeeded
			totalSkipped = result.Skipped
			totalFailed = result.Failed
			allOutcomes = result.Outcomes

			if totalFailed == 0 && totalSkipped == 0 {
				if err := historypkg.MarkJobReverted(ctx, jobRepo, job); err != nil {
					fmt.Printf("⚠️  Failed to update job status: %v\n", err)
				}
			}
		}

		if totalFailed == 0 && totalSkipped == 0 {
			fmt.Printf("✅ Reverted batch %s: %d file(s) reverted successfully\n", batchID, totalSucceeded)
		} else if totalFailed == 0 {
			fmt.Printf("⚠️  Reverted batch %s: %d succeeded, %d skipped\n", batchID, totalSucceeded, totalSkipped)
		} else {
			fmt.Printf("⚠️  Reverted batch %s: %d succeeded, %d skipped, %d failed\n", batchID, totalSucceeded, totalSkipped, totalFailed)
			for _, o := range allOutcomes {
				if o.Outcome == models.RevertOutcomeFailed || o.Error != "" {
					fmt.Printf("  ❌ Movie %s: %s\n", o.MovieID, o.Error)
				} else if o.Outcome == models.RevertOutcomeSkipped {
					fmt.Printf("  ⏭️  Movie %s: skipped (%s)\n", o.MovieID, o.Reason)
				}
			}
		}

		if len(scrapeErrs) > 0 {
			return fmt.Errorf("failed to revert %d movie(s): %w", len(scrapeErrs), errors.Join(scrapeErrs...))
		}

		return nil
	})
}
