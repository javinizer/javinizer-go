package fsutil

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestKeyedLockRegistry_DefaultFoldAndKeepsEmpty(t *testing.T) {
	r := NewKeyedLockRegistry()

	rel := r.AcquireMany([]string{""})
	r.mu.Lock()
	_, hasEmpty := r.locks[foldKeyedLock("")]
	lockCount := len(r.locks)
	r.mu.Unlock()
	require.True(t, hasEmpty)
	require.Equal(t, 1, lockCount)

	done := make(chan struct{})
	go func() {
		r.Acquire(".")()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("default registry must keep empty key folded to '.' and contend with Acquire('.')")
	case <-time.After(30 * time.Millisecond):
	}
	rel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("blocked Acquire('.') never released")
	}

	relPath := r.Acquire("a//b")
	pathDone := make(chan struct{})
	go func() {
		r.Acquire("A/B")()
		close(pathDone)
	}()
	select {
	case <-pathDone:
		t.Fatal("default registry must normalize path separators and case-fold")
	case <-time.After(30 * time.Millisecond):
	}
	relPath()
	select {
	case <-pathDone:
	case <-time.After(time.Second):
		t.Fatal("blocked Acquire('A/B') never released")
	}

	nilNorm := NewKeyedLockRegistryWithNormalizer(nil, false)
	relNil := nilNorm.AcquireMany([]string{""})
	nilNorm.mu.Lock()
	_, nilHasEmpty := nilNorm.locks[foldKeyedLock("")]
	nilNorm.mu.Unlock()
	require.True(t, nilHasEmpty)
	relNil()
}

func TestKeyedLockRegistry_CustomNormalizerAndSkipEmpty(t *testing.T) {
	var calls atomic.Int32
	fold := func(s string) string {
		calls.Add(1)
		return strings.ToUpper(strings.TrimSpace(s))
	}
	r := NewKeyedLockRegistryWithNormalizer(fold, true)

	relEmpty := r.AcquireMany([]string{"", "   "})
	r.mu.Lock()
	require.Empty(t, r.locks)
	r.mu.Unlock()
	relEmpty()

	relSingleEmpty := r.Acquire("")
	r.mu.Lock()
	_, hasRawEmpty := r.locks[""]
	r.mu.Unlock()
	require.True(t, hasRawEmpty)
	relSingleEmpty()

	calls.Store(0)
	rel := r.AcquireMany([]string{"abc", " ABC ", ""})
	require.Equal(t, int32(3), calls.Load())
	r.mu.Lock()
	require.Len(t, r.locks, 1)
	_, hasABC := r.locks["ABC"]
	r.mu.Unlock()
	require.True(t, hasABC)

	done := make(chan struct{})
	go func() {
		r.AcquireShared(" abc ")()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("AcquireShared must use custom normalizer and block behind exclusive hold")
	case <-time.After(30 * time.Millisecond):
	}
	rel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("blocked AcquireShared never released")
	}

	relNoPath := r.Acquire("a/b")
	relDoubleSlash := r.Acquire("a//b")
	relDoubleSlash()
	relNoPath()
}

func TestKeyedLockRegistry_CustomNormalizerNonIdempotentFoldedOnce(t *testing.T) {
	fold := func(s string) string {
		if s == "" {
			return ""
		}
		return "PREFIX:" + s
	}
	r := NewKeyedLockRegistryWithNormalizer(fold, true)
	rel := r.AcquireMany([]string{"x", ""})
	r.mu.Lock()
	_, single := r.locks["PREFIX:x"]
	_, double := r.locks["PREFIX:PREFIX:x"]
	r.mu.Unlock()
	require.True(t, single)
	require.False(t, double)
	rel()
}
