//go:build desktop

package desktop

import (
	"context"
	"errors"
	"fmt"
	"sync"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

type wailsFileDialogs struct {
	mu  sync.RWMutex
	ctx context.Context
}

func (d *wailsFileDialogs) setContext(ctx context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ctx = ctx
}

func (d *wailsFileDialogs) context() (context.Context, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.ctx == nil {
		return nil, errors.New("desktop: wails startup context not captured")
	}
	return d.ctx, nil
}

func (d *wailsFileDialogs) ChooseSavePath(_ context.Context, filename string) (string, error) {
	wctx, err := d.context()
	if err != nil {
		return "", err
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

func (d *wailsFileDialogs) ChooseDumpPath(context.Context) (string, error) {
	wctx, err := d.context()
	if err != nil {
		return "", err
	}
	path, err := wailsruntime.OpenFileDialog(wctx, wailsruntime.OpenDialogOptions{
		Title: "Upload r18.dev dump",
		Filters: []wailsruntime.FileFilter{
			{DisplayName: "r18.dev dump (*.gz, *.db)", Pattern: "*.gz;*.db"},
		},
	})
	if err != nil {
		return "", fmt.Errorf("desktop: open dialog failed: %w", err)
	}
	return path, nil
}
