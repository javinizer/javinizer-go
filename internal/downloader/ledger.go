package downloader

import (
	"context"
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
)

// ReplacementInstalledFactsRecorder is an optional recorder extension used by staged publication to persist the exact installed output identity.
type ReplacementInstalledFactsRecorder interface {
	ConfirmReplacementInstalled(ctx context.Context, opID, replacedPath, backupPath string, facts models.ReplacementBackupFacts) error
}

// ReplacementRecorder is owned by the downloader and implemented by the workflow's RevertLog.
type ReplacementRecorder interface {
	RecordReplacement(ctx context.Context, opID, replacedPath, backupPath string, backupFacts ...models.ReplacementBackupFacts) error
	ConfirmReplacement(ctx context.Context, opID, replacedPath, backupPath string) error
	ReleaseReplacement(ctx context.Context, opID, replacedPath, backupPath string) error
	MarkReplacementRestorePendingKind(ctx context.Context, opID, replacedPath, backupPath, kind string) error
}

type downloadLedger struct {
	opID     string
	recorder ReplacementRecorder
}

func resolveDownloadLedger(options []any) downloadLedger {
	var d downloadLedger
	for _, option := range options {
		if value, ok := option.(downloadLedger); ok {
			d = value
		}
	}
	return d
}

func (d downloadLedger) armed() bool {
	return d.recorder != nil && strings.TrimSpace(d.opID) != ""
}
