package desktop

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

const windowStateFile = "window-state.json"

const (
	windowStateMinWidth  = 900
	windowStateMinHeight = 600
	windowStateMaxWidth  = 8192
	windowStateMaxHeight = 8192
)

// WindowState holds the persisted geometry of the desktop window.
type WindowState struct {
	Width     int  `json:"width"`
	Height    int  `json:"height"`
	Maximised bool `json:"maximised"`
}

func windowStatePath() (string, error) {
	dir, err := UserDataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, windowStateFile), nil
}

// LoadWindowState reads the persisted window state from disk.
func LoadWindowState() (WindowState, error) {
	path, err := windowStatePath()
	if err != nil {
		return WindowState{}, fmt.Errorf("desktop: cannot resolve window state path: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return WindowState{}, nil
		}
		return WindowState{}, fmt.Errorf("desktop: cannot read window state: %w", err)
	}
	var s WindowState
	if err := json.Unmarshal(data, &s); err != nil {
		//nolint:nilerr // intentional fallback: an unparseable file is treated as missing.
		return WindowState{}, nil
	}
	return clampWindowState(s), nil
}

// SaveWindowState persists the window geometry atomically.
func SaveWindowState(s WindowState) error {
	s = clampWindowState(s)
	path, err := windowStatePath()
	if err != nil {
		return fmt.Errorf("desktop: cannot resolve window state path: %w", err)
	}
	data, _ := json.MarshalIndent(s, "", "  ")
	return persistWindowState(path, data, func(dir, pattern string) (windowStateTempFile, error) {
		return os.CreateTemp(dir, pattern)
	})
}

type windowStateTempFile interface {
	Name() string
	Write([]byte) (int, error)
	Close() error
}

func persistWindowState(path string, data []byte, createTemp func(string, string) (windowStateTempFile, error)) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("desktop: cannot create window state dir %s: %w", dir, err)
	}
	tmp, err := createTemp(dir, ".window-state-*.json")
	if err != nil {
		return fmt.Errorf("desktop: cannot create temp window state file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("desktop: cannot write window state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("desktop: cannot close temp window state: %w", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return fmt.Errorf("desktop: cannot chmod window state: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("desktop: cannot commit window state: %w", err)
	}
	return nil
}

func clampWindowState(s WindowState) WindowState {
	if s.Width == 0 || s.Height == 0 {
		return WindowState{}
	}
	if s.Width < windowStateMinWidth {
		s.Width = windowStateMinWidth
	}
	if s.Height < windowStateMinHeight {
		s.Height = windowStateMinHeight
	}
	if s.Width > windowStateMaxWidth {
		s.Width = windowStateMaxWidth
	}
	if s.Height > windowStateMaxHeight {
		s.Height = windowStateMaxHeight
	}
	return s
}
