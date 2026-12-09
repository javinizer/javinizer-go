package movie

import (
	"context"

	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
)

const scrapeCancelledMessage = "scrape cancelled or timed out"

// beginEvidence admits an offline-evidence read before workflow access.
// Default-off callers strip inherited sessions and never reach the admission seam.
func (d MovieDeps) beginEvidence(ctx context.Context, requested bool) (context.Context, func(), error) {
	if requested && d.BeginOfflineEvidence != nil {
		return d.BeginOfflineEvidence(ctx, true)
	}
	var reader *scrapeevidence.Service
	clean, release := reader.Begin(ctx, requested)
	return clean, release, nil
}

func evidenceAuditContext(ctx context.Context, requested bool) context.Context {
	if requested {
		return ctx
	}
	return context.Background()
}
func evidencePosterContext(request, operation context.Context, requested bool) context.Context {
	if requested {
		return operation
	}
	return request
}
