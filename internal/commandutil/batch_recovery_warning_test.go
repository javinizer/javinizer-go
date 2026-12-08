package commandutil

import (
	"bytes"
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/stretchr/testify/require"
)

func TestCLICommittedRecoveryWarningVisible(t *testing.T) {
	const warning = "Output committed; backup cleanup pending. Do not reapply."
	var buf bytes.Buffer
	hook := cliBatchPostApply(&buf, &atomic.Int64{}, &sync.Mutex{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	hook(ctx, &worker.ApplyFileContext{FilePath: "/f.mp4", Movie: &models.Movie{ID: "TEST-001"}}, &worker.ApplyFileResult{Result: &workflow.ApplyResult{RecoveryWarning: warning, PublicationFinalized: true}})
	require.Contains(t, buf.String(), warning)
}
