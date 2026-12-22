//go:build desktop

package desktop

import (
	"context"
	"errors"
	"sync"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/updater"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

type wailsRelauncher struct {
	mu  sync.RWMutex
	ctx context.Context
}

func (r *wailsRelauncher) setContext(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ctx = ctx
}

func (r *wailsRelauncher) Relaunch(_ context.Context) error {
	r.mu.RLock()
	wctx := r.ctx
	r.mu.RUnlock()
	if wctx == nil {
		logging.Errorf("desktop: relaunch requested before wails startup context was captured")
		return errors.New("desktop: wails startup context not captured")
	}
	wailsruntime.Quit(wctx)
	return nil
}

var _ updater.Relauncher = (*wailsRelauncher)(nil)
