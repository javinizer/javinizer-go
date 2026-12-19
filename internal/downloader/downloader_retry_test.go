package downloader

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestIsRetryableError tests the internal isRetryableError helper function
func TestRetryableOperation_ExecuteWithRetry_EdgeCases(t *testing.T) {
	t.Run("negative maxRetries runs once", func(t *testing.T) {
		op := &retryableOperation{initialDelay: time.Millisecond, maxDelay: 2 * time.Millisecond}
		calls := 0
		err := op.ExecuteWithRetry(context.Background(), func() error {
			calls++
			return &statusError{statusCode: 503}
		}, -1, "https://example.com/a.jpg")
		assert.Error(t, err)
		assert.Equal(t, 1, calls)
	})

	t.Run("already canceled context returns immediately", func(t *testing.T) {
		op := &retryableOperation{initialDelay: time.Millisecond, maxDelay: 2 * time.Millisecond}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := op.ExecuteWithRetry(ctx, func() error { return nil }, 2, "https://example.com/a.jpg")
		assert.ErrorIs(t, err, context.Canceled)
	})

	t.Run("delay is capped at maxDelay", func(t *testing.T) {
		op := &retryableOperation{initialDelay: 2 * time.Millisecond, maxDelay: time.Millisecond}
		calls := 0
		err := op.ExecuteWithRetry(context.Background(), func() error {
			calls++
			if calls < 2 {
				return &statusError{statusCode: 503}
			}
			return nil
		}, 2, "https://example.com/a.jpg")
		assert.NoError(t, err)
		assert.Equal(t, 2, calls)
	})

	t.Run("context canceled during backoff returns ctx error", func(t *testing.T) {
		op := &retryableOperation{initialDelay: time.Second, maxDelay: time.Second}
		ctx, cancel := context.WithCancel(context.Background())
		err := op.ExecuteWithRetry(ctx, func() error {
			cancel()
			return &statusError{statusCode: 503}
		}, 2, "https://example.com/a.jpg")
		assert.ErrorIs(t, err, context.Canceled)
	})
}

func TestIsRetryableError(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		wantRetry bool
	}{
		{
			name:      "503 service unavailable - retryable",
			err:       &statusError{statusCode: 503},
			wantRetry: true,
		},
		{
			name:      "500 internal server error - retryable",
			err:       &statusError{statusCode: 500},
			wantRetry: true,
		},
		{
			name:      "429 too many requests - retryable",
			err:       &statusError{statusCode: 429},
			wantRetry: true,
		},
		{
			name:      "404 not found - non-retryable",
			err:       &statusError{statusCode: 404},
			wantRetry: false,
		},
		{
			name:      "403 forbidden - non-retryable",
			err:       &statusError{statusCode: 403},
			wantRetry: false,
		},
		{
			name:      "401 unauthorized - non-retryable",
			err:       &statusError{statusCode: 401},
			wantRetry: false,
		},
		{
			name:      "400 bad request - non-retryable",
			err:       &statusError{statusCode: 400},
			wantRetry: false,
		},
		{
			name:      "connection refused - retryable",
			err:       &net.OpError{Op: "dial", Net: "tcp", Err: fmt.Errorf("connection refused")},
			wantRetry: true,
		},
		{
			name:      "connection reset - retryable",
			err:       &net.OpError{Op: "read", Net: "tcp", Err: fmt.Errorf("connection reset by peer")},
			wantRetry: true,
		},
		{
			name:      "no such host - retryable",
			err:       &net.DNSError{Err: "no such host", Name: "example.invalid"},
			wantRetry: true,
		},
		{
			name:      "i/o timeout - retryable",
			err:       &net.OpError{Op: "read", Net: "tcp", Err: newTimeoutError()},
			wantRetry: true,
		},
		{
			name:      "wrapped net.Error - retryable",
			err:       fmt.Errorf("download failed: %w", &net.OpError{Op: "dial", Net: "tcp", Err: fmt.Errorf("connection refused")}),
			wantRetry: true,
		},
		{
			name:      "wrapped net.DNSError - retryable",
			err:       fmt.Errorf("download failed: %w", &net.DNSError{Err: "no such host", Name: "example.invalid"}),
			wantRetry: true,
		},
		{
			name:      "wrapped net.OpError - retryable",
			err:       fmt.Errorf("download failed: %w", &net.OpError{Op: "read", Net: "tcp", Err: fmt.Errorf("connection reset by peer")}),
			wantRetry: true,
		},
		{
			name:      "wrapped statusError 503 - retryable",
			err:       fmt.Errorf("download failed: %w", &statusError{statusCode: 503}),
			wantRetry: true,
		},
		{
			name:      "wrapped statusError 404 - non-retryable",
			err:       fmt.Errorf("download failed: %w", &statusError{statusCode: 404}),
			wantRetry: false,
		},
		{
			name:      "nil error - non-retryable",
			err:       nil,
			wantRetry: false,
		},
		{
			name:      "unknown error - non-retryable",
			err:       fmt.Errorf("unknown error"),
			wantRetry: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isRetryableError(tt.err)
			assert.Equal(t, tt.wantRetry, got)
		})
	}
}

type timeoutError struct{}

func (e *timeoutError) Error() string   { return "i/o timeout" }
func (e *timeoutError) Timeout() bool   { return true }
func (e *timeoutError) Temporary() bool { return true }

func newTimeoutError() *timeoutError { return &timeoutError{} }
