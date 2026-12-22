package downloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

type mockReadCloser struct {
	data   []byte
	pos    int
	closed atomic.Bool
	delay  time.Duration
	done   chan struct{}
}

func newMockReadCloser(data []byte, delay time.Duration) *mockReadCloser {
	return &mockReadCloser{data: data, delay: delay, done: make(chan struct{})}
}

func (m *mockReadCloser) Read(p []byte) (int, error) {
	if m.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	if m.delay > 0 {
		select {
		case <-time.After(m.delay):
		case <-m.done:
			return 0, io.ErrClosedPipe
		}
	}
	if m.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	if m.pos >= len(m.data) {
		return 0, io.EOF
	}
	n := copy(p, m.data[m.pos:])
	m.pos += n
	return n, nil
}

func (m *mockReadCloser) Close() error {
	if m.closed.CompareAndSwap(false, true) {
		close(m.done)
	}
	return nil
}

func (m *mockReadCloser) isClosed() bool {
	return m.closed.Load()
}

func TestStallReader_IdleTimeoutZeroDisables(t *testing.T) {
	body := newMockReadCloser([]byte("hello"), 0)
	ctx := context.Background()
	r := NewStallReader(body, 0, ctx)
	buf := make([]byte, 10)
	n, err := r.Read(buf)
	if err != nil && err != io.EOF {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != 5 {
		t.Errorf("expected 5 bytes, got %d", n)
	}
	_ = r.Close()
}

func TestStallReader_WorkerContextCancellation(t *testing.T) {
	body := newMockReadCloser(nil, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	r := NewStallReader(body, 10*time.Second, ctx)
	cancel()

	buf := make([]byte, 100)
	_, err := r.Read(buf)

	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got: %v", err)
	}
	if IsDownloadStalled(err) {
		t.Error("should not be reported as stall")
	}
	_ = r.Close()
}

type zeroByteReadCloser struct {
	closed atomic.Bool
	done   chan struct{}
}

func (z *zeroByteReadCloser) Read(p []byte) (int, error) {
	if z.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	select {
	case <-time.After(1 * time.Millisecond):
		return 0, nil
	case <-z.done:
		return 0, io.ErrClosedPipe
	}
}

func (z *zeroByteReadCloser) Close() error {
	if z.closed.CompareAndSwap(false, true) {
		close(z.done)
	}
	return nil
}

func TestStallReader_RepeatedZeroByteReadsTriggerStall(t *testing.T) {
	body := &zeroByteReadCloser{done: make(chan struct{})}
	ctx := context.Background()
	r := NewStallReader(body, 100*time.Millisecond, ctx)

	buf := make([]byte, 10)
	start := time.Now()
	var err error
	for {
		_, err = r.Read(buf)
		if err != nil {
			break
		}
	}
	elapsed := time.Since(start)

	if !IsDownloadStalled(err) {
		t.Errorf("expected errDownloadStalled from repeated zero-byte reads, got: %v", err)
	}
	if elapsed > 500*time.Millisecond {
		t.Errorf("stall took too long: %v", elapsed)
	}
	_ = r.Close()
}

func TestDownloadStalled_ImplementsNetError(t *testing.T) {
	var err net.Error
	if !errors.As(downloadStalledError{}, &err) {
		t.Error("errDownloadStalled does not satisfy net.Error")
	}
	if !err.Timeout() {
		t.Error("errDownloadStalled.Timeout() should return true")
	}
	if !err.Temporary() {
		t.Error("errDownloadStalled.Temporary() should return true")
	}
}

func TestDownloadTruncated_ImplementsNetError(t *testing.T) {
	var err net.Error
	if !errors.As(downloadTruncatedError{}, &err) {
		t.Error("errDownloadTruncated does not satisfy net.Error")
	}
	if !err.Timeout() {
		t.Error("errDownloadTruncated.Timeout() should return true")
	}
}

func TestDownloadEmpty_ImplementsNetError(t *testing.T) {
	var err net.Error
	if !errors.As(downloadEmptyError{}, &err) {
		t.Error("errDownloadEmpty does not satisfy net.Error")
	}
	if !err.Timeout() {
		t.Error("errDownloadEmpty.Timeout() should return true")
	}
}

func TestDownloadTruncated_Temporary(t *testing.T) {
	var e downloadTruncatedError
	if !e.Temporary() {
		t.Error("downloadTruncatedError.Temporary() should return true")
	}
}

func TestDownloadEmpty_Temporary(t *testing.T) {
	var e downloadEmptyError
	if !e.Temporary() {
		t.Error("downloadEmptyError.Temporary() should return true")
	}
}

func TestIsDownloadTruncated_Wrapped(t *testing.T) {
	wrapped := fmt.Errorf("%w: downloaded 5 of 10 bytes", errDownloadTruncated)
	if !IsDownloadTruncated(wrapped) {
		t.Error("wrapped truncation should be detected")
	}
	if IsDownloadTruncated(errDownloadStalled) {
		t.Error("stalled error should not be detected as truncated")
	}
}

func TestIsDownloadEmpty_Wrapped(t *testing.T) {
	wrapped := fmt.Errorf("%w: downloaded 0 bytes", errDownloadEmpty)
	if !IsDownloadEmpty(wrapped) {
		t.Error("wrapped empty should be detected")
	}
	if IsDownloadEmpty(errDownloadStalled) {
		t.Error("stalled error should not be detected as empty")
	}
}

func TestRedactURL_InvalidURL(t *testing.T) {
	result := redactURL("://invalid")
	if result != "://invalid" {
		t.Errorf("expected original URL for invalid input, got: %s", result)
	}
}

func TestUnwrapClient_NonHTTPClient(t *testing.T) {
	client := &adaptiveDownloaderHTTPClient{}
	_, ok := unwrapClient(client)
	if ok {
		t.Error("expected non-*http.Client to return false")
	}
}
