package update

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/spf13/afero"
)

// UpdateSource represents the source of an update check result.
type UpdateSource string

const (
	// UpdateSourceCached indicates the result came from a cached check.
	UpdateSourceCached UpdateSource = "cached"
	// UpdateSourceFresh indicates the result came from a fresh check.
	UpdateSourceFresh UpdateSource = "fresh"
	// UpdateSourceDisabled indicates update checking is disabled.
	UpdateSourceDisabled UpdateSource = "disabled"
	// UpdateSourceNone indicates no update information is available.
	UpdateSourceNone UpdateSource = "none"
	// UpdateSourceError indicates the update check failed.
	UpdateSourceError UpdateSource = "error"
)

type updateState struct {
	Version        string       `json:"version"`
	CheckedAt      string       `json:"checked_at"`
	Available      bool         `json:"available"`
	Prerelease     bool         `json:"prerelease"`
	Source         UpdateSource `json:"source"`
	Error          string       `json:"error,omitempty"`
	ETag           string       `json:"etag,omitempty"`
	NoStableLatest bool         `json:"no_stable_latest,omitempty"`
}

type stateStore struct {
	mu       sync.RWMutex
	state    *updateState
	path     string
	interval time.Duration
	fs       afero.Fs
}

func newStateStore(path string, interval time.Duration) *stateStore {
	return newStateStoreWithFs(path, interval, afero.NewOsFs())
}

func newStateStoreWithFs(path string, interval time.Duration, fs afero.Fs) *stateStore {
	return &stateStore{
		path:     path,
		interval: interval,
		fs:       fs,
	}
}

func (s *stateStore) LoadState() (*updateState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.state != nil {
		copy := *s.state
		return &copy, nil
	}

	dir := filepath.Dir(s.path)
	if err := s.fs.MkdirAll(dir, config.DirPerm); err != nil {
		return nil, err
	}

	state, err := loadStateFromFile(s.fs, s.path)
	if err != nil || state == nil {
		return nil, err
	}

	s.state = state
	copy := *state
	return &copy, nil
}

func (s *stateStore) SaveState(state *updateState) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := saveStateToFile(s.fs, s.path, state); err != nil {
		return err
	}

	s.state = state
	if state == nil {
		s.state = nil
		return nil
	}
	cached := *state
	s.state = &cached
	return nil
}

func (s *stateStore) ShouldCheck() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.state == nil || s.state.CheckedAt == "" {
		return true
	}

	checkedAt, err := time.Parse(time.RFC3339, s.state.CheckedAt)
	if err != nil {
		return true
	}

	return time.Since(checkedAt) >= s.interval
}

func loadStateFromFile(fs afero.Fs, path string) (*updateState, error) {
	data, err := afero.ReadFile(fs, path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var state updateState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, err
	}

	return &state, nil
}

func saveStateToFile(fs afero.Fs, path string, state *updateState) error {
	dir := filepath.Dir(path)
	if err := fs.MkdirAll(dir, config.DirPerm); err != nil {
		return err
	}

	tmpPath := path + ".tmp"
	data, err := json.Marshal(state)
	if err == nil {
		err = afero.WriteFile(fs, tmpPath, data, config.FilePerm)
	}
	if err != nil {
		return err
	}

	if err := fs.Rename(tmpPath, path); err != nil {
		_ = fs.Remove(tmpPath)
		return err
	}

	return nil
}

const defaultCheckInterval = 24 * time.Hour

func nowISO8601() string {
	return time.Now().UTC().Format(time.RFC3339)
}
