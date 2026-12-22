package batch

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func validateRescrapeRequest(req *contracts.BatchRescrapeRequest) (int, string) {
	if req.ManualSearchInput != "" {
		cleaned := strings.Map(func(r rune) rune {
			if r == '\u200B' || r == '\u200C' || r == '\u200D' || r == '\uFEFF' {
				return -1
			}
			return r
		}, req.ManualSearchInput)

		cleaned = strings.TrimSpace(cleaned)

		if cleaned == "" {
			return http.StatusBadRequest, "Manual search input cannot be empty"
		}

		req.ManualSearchInput = cleaned
	}

	if _, err := workflow.ResolveSeamStrings(workflow.SeamStringsInput{
		Preset:         req.Preset,
		ScalarStrategy: req.ScalarStrategy,
		ArrayStrategy:  req.ArrayStrategy,
	}); err != nil {
		return http.StatusBadRequest, err.Error()
	}

	if len(req.SelectedScrapers) == 0 && req.ManualSearchInput == "" {
		return http.StatusBadRequest, "either selected_scrapers or manual_search_input must be provided"
	}

	return 0, ""
}

func resolveRescrapeMergeOptions(req *contracts.BatchRescrapeRequest) (workflow.MergeOptions, bool, error) {
	supplied := req.Preset != "" || req.ScalarStrategy != "" || req.ArrayStrategy != ""
	if !supplied {
		return workflow.MergeOptions{}, false, nil
	}
	resolved, err := workflow.ResolveSeamStrings(workflow.SeamStringsInput{
		Preset:         req.Preset,
		ScalarStrategy: req.ScalarStrategy,
		ArrayStrategy:  req.ArrayStrategy,
	})
	if err != nil {
		return workflow.MergeOptions{}, false, err
	}
	return workflow.MergeOptions{
		ScalarStrategy: resolved.ScalarStrategy,
		ArrayStrategy:  resolved.ArrayStrategy,
	}, true, nil
}

func writeErrorResponse(c *gin.Context, status int, isGone bool, errMsg string) {
	if isGone {
		c.JSON(status, gin.H{
			errorResponseKey: errMsg,
			"skipped":        true,
		})
		return
	}
	c.JSON(status, contracts.ErrorResponse{Error: errMsg})
}

func rescrapeNotAllowed(snap *worker.BatchJobStatus) bool {
	if snap.IsDeleted {
		return true
	}
	return snap.Status != models.JobStatusPending && snap.Status != models.JobStatusCompleted
}
