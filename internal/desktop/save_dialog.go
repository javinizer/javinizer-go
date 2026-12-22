//go:build desktop

package desktop

import (
	"context"
	"errors"
	"fmt"
	"sync"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

type wailsSaveFileDialog struct {
	mu  sync.RWMutex
	ctx context.Context
}

func (s *wailsSaveFileDialog) setContext(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctx = ctx
}

func (s *wailsSaveFileDialog) ChooseSavePath(_ context.Context, filename string) (string, error) {
	s.mu.RLock()
	wctx := s.ctx
	s.mu.RUnlock()
	if wctx == nil {
		return "", errors.New("desktop: wails startup context not captured")
	}
	path, err := wailsruntime.SaveFileDialog(wctx, wailsruntime.SaveDialogOptions{
		Title:           "Save export",
		DefaultFilename: filename,
		Filters: []wailsruntime.FileFilter{
			{DisplayName: "JSON (*.json)", Pattern: "*.json"},
		},
	})
	if err != nil {
		return "", fmt.Errorf("desktop: save dialog failed: %w", err)
	}
	return path, nil
}
