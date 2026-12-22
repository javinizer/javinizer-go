package fscase

import (
	"crypto/rand"
	"encoding/hex"
	"io"
	"path/filepath"
	"sync"

	"github.com/spf13/afero"
)

// FSCaseCache caches filesystem case-sensitivity probe results.
type FSCaseCache struct {
	mu        sync.RWMutex
	cache     map[string]bool
	probeLock sync.Map
	fs        afero.Fs
}

// NewFSCaseCache creates an empty FSCaseCache.
func NewFSCaseCache(fs afero.Fs) *FSCaseCache {
	return &FSCaseCache{
		cache: make(map[string]bool),
		fs:    fs,
	}
}

// Reset clears all cached probe results.
func (c *FSCaseCache) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cache = make(map[string]bool)
}

func (c *FSCaseCache) acquireProbeLock(path string) *sync.Mutex {
	if v, ok := c.probeLock.Load(path); ok {
		return v.(*sync.Mutex)
	}
	mu := &sync.Mutex{}
	actual, _ := c.probeLock.LoadOrStore(path, mu)
	return actual.(*sync.Mutex)
}

// IsCaseInsensitive returns whether the filesystem at the given path is case-insensitive, caching the result to avoid repeated probes.
func (c *FSCaseCache) IsCaseInsensitive(path string) bool {
	c.mu.RLock()
	if result, ok := c.cache[path]; ok {
		c.mu.RUnlock()
		return result
	}
	c.mu.RUnlock()

	probeMu := c.acquireProbeLock(path)
	probeMu.Lock()
	defer probeMu.Unlock()

	c.mu.RLock()
	if result, ok := c.cache[path]; ok {
		c.mu.RUnlock()
		return result
	}
	c.mu.RUnlock()

	result := c.isCaseInsensitiveFS(path)

	c.mu.Lock()
	c.cache[path] = result
	c.mu.Unlock()

	return result
}

func (c *FSCaseCache) isCaseInsensitiveFS(path string) bool {
	fs := c.fs
	if fs == nil {
		fs = afero.NewOsFs()
	}

	token := randomProbeToken()
	testFile1 := filepath.Join(path, ".javinizer_case_test_"+token)
	testFile2 := filepath.Join(path, ".JAVINIZER_CASE_TEST_"+token)

	defer func() { _ = fs.Remove(testFile1) }()
	defer func() { _ = fs.Remove(testFile2) }()

	if err := afero.WriteFile(fs, testFile1, []byte("test"), 0644); err != nil {
		return false
	}

	if err := afero.WriteFile(fs, testFile2, []byte("test2"), 0644); err != nil {
		return false
	}

	content, err := afero.ReadFile(fs, testFile1)
	if err != nil {
		return false
	}

	return string(content) == "test2"
}

var randReader io.Reader = rand.Reader

func randomProbeToken() string {
	b := make([]byte, 8)
	if _, err := io.ReadFull(randReader, b); err != nil {
		return "fallback"
	}
	return hex.EncodeToString(b)
}
