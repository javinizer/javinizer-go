package r18devdump

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/r18devdump"

	ws "github.com/javinizer/javinizer-go/internal/websocket"
)

const importHeartbeatInterval = 1500 * time.Millisecond

const (
	dumpJobID = "r18dev-dump-download"
)

type dumpHandler struct {
	rt                    *core.APIRuntime
	mu                    sync.Mutex
	dumpMu                sync.RWMutex
	running               bool
	lastError             string
	lastErrorKind         string
	httpClient            *http.Client
	stallTimeout          time.Duration
	eofProbeHeaderTimeout time.Duration
	uploadMaxBytes        int64
	uploadMaxMemory       int64
	renameFn              func(oldpath, newpath string) error
	openPartFn            func(fh *multipart.FileHeader) (multipart.File, error)
	reloadFn              func(cfg *config.Config, lockHeld bool) error
	removeFn              func(string) error
	broadcastProgressFn   func(phase string, bytes, total int64, errText string)
	done                  chan struct{}
}

func newDumpHandler(rt *core.APIRuntime) *dumpHandler {
	h := &dumpHandler{rt: rt, httpClient: &http.Client{}, stallTimeout: dumpStallTimeout, renameFn: r18devdump.ReplaceFile, removeFn: os.Remove}
	h.reloadFn = func(cfg *config.Config, lockHeld bool) error {
		if lockHeld {
			return h.rt.ReloadConfigLocked(cfg)
		}
		return h.rt.ReloadConfig(cfg)
	}
	return h
}

type dumpStatusResponse struct {
	Present       bool   `json:"present"`
	Running       bool   `json:"running"`
	LastError     string `json:"last_error,omitempty"`
	LastErrorKind string `json:"last_error_kind,omitempty"`
	RowCount      int64  `json:"row_count,omitempty"`
	SourceURL     string `json:"source_url,omitempty"`
	SourceDate    string `json:"source_date,omitempty"`
	ImportedAt    string `json:"imported_at,omitempty"`
	Path          string `json:"path"`
	SizeBytes     int64  `json:"size_bytes,omitempty"`
	Enabled       bool   `json:"enabled"`
}

// @Summary Get r18.dev dump status
// @Description Check whether the local r18.dev dump sidecar is present and return its stats (rows, source date, size).
// @Tags r18dev
// @Produce json
// @Success 200 {object} dumpStatusResponse
// @Router /api/v1/r18dev/dump/status [get]
func (h *dumpHandler) getStatus(c *gin.Context) {
	cfg := h.rt.Deps().CoreDeps.GetConfig()
	path := resolveDumpPath(cfg)

	resp := dumpStatusResponse{
		Path:    path,
		Enabled: cfg.Metadata.R18DevDump.Enabled,
	}

	h.mu.Lock()
	running := h.running
	lastErr := h.lastError
	lastKind := h.lastErrorKind
	h.mu.Unlock()
	resp.Running = running
	resp.LastError = lastErr
	resp.LastErrorKind = lastKind
	if running {
		c.JSON(http.StatusOK, resp)
		return
	}

	h.dumpMu.RLock()
	defer h.dumpMu.RUnlock()
	store, err := r18devdump.Open(path)
	if err != nil {
		c.JSON(http.StatusOK, resp)
		return
	}
	defer func() { _ = store.Close() }()

	stats, err := store.Stats(c.Request.Context())
	if err != nil {
		logging.Warnf("r18dev dump status: failed to read stats from %s: %v", path, err)
		c.JSON(http.StatusOK, resp)
		return
	}

	resp.Present = true
	resp.RowCount = stats.RowCount
	resp.SourceURL = stats.SourceURL
	resp.SourceDate = stats.SourceDate
	resp.ImportedAt = stats.ImportedAt
	if size, err := fileSize(path); err == nil {
		resp.SizeBytes = size
	}

	c.JSON(http.StatusOK, resp)
}

// @Summary Download the r18.dev dump
// @Description Start a full download of the r18.dev database dump and build the local lookup database. Progress is streamed via WebSocket. Returns 409 if a download is already running.
// @Tags r18dev
// @Accept json
// @Produce json
// @Success 202 {object} map[string]string
// @Failure 409 {object} map[string]string
// @Router /api/v1/r18dev/dump/download [post]
func (h *dumpHandler) startDownload(c *gin.Context) {
	h.startDownloadOrUpdate(c, false)
}

// @Summary Update the r18.dev dump
// @Description Re-download the dump only if a newer version is available. Progress is streamed via WebSocket. Returns 409 if a download is already running.
// @Tags r18dev
// @Accept json
// @Produce json
// @Success 202 {object} map[string]string
// @Failure 409 {object} map[string]string
// @Router /api/v1/r18dev/dump/update [post]
func (h *dumpHandler) startUpdate(c *gin.Context) {
	h.startDownloadOrUpdate(c, true)
}

func (h *dumpHandler) startDownloadOrUpdate(c *gin.Context, updateOnly bool) {
	taskDone, ok := h.beginDumpOp(c)
	if !ok {
		return
	}
	h.mu.Lock()
	h.lastError = ""
	h.lastErrorKind = ""
	h.done = make(chan struct{})
	h.mu.Unlock()

	cfg := h.rt.Deps().CoreDeps.GetConfig()
	path := resolveDumpPath(cfg)
	ctx, cancel := context.WithCancel(h.rt.ServerCtx())

	stallTimeout := h.stallTimeout
	if stallTimeout <= 0 {
		stallTimeout = dumpStallTimeout
	}

	var currentSourceURL, currentSourceDate string
	if updateOnly {
		h.dumpMu.RLock()
		if store, err := r18devdump.Open(path); err == nil {
			stats, err := store.Stats(ctx)
			_ = store.Close()
			if err == nil {
				currentSourceURL = stats.SourceURL
				currentSourceDate = stats.SourceDate
			}
		}
		h.dumpMu.RUnlock()
	}

	watchdog := newStallWatchdog(stallTimeout)

	throttledBroadcast := newThrottledProgress(500*time.Millisecond, func(bytes, total int64) {
		h.broadcastProgress("downloading", bytes, total, "")
	})
	progress := func(bytes, total int64) {
		watchdog.Ping()
		throttledBroadcast(bytes, total)
	}

	client := h.httpClient
	if client == nil {
		client = &http.Client{}
	}

	done := h.done
	go func() {
		defer taskDone()
		defer close(done)
		var helpers sync.WaitGroup
		defer helpers.Wait()
		defer cancel()
		defer watchdog.Stop()
		helpers.Go(func() {
			watchdog.run(ctx, func() {
				logging.Warnf("r18dev dump download stalled: no data received for %s, aborting", stallTimeout)
				cancel()
			})
		})
		var succeeded bool
		var failErr error
		defer func() {
			h.finishDownload(succeeded, failErr)
		}()
		res, err := r18devdump.DownloadWithOptions(ctx, client, currentSourceURL, progress, func(r io.Reader, d r18devdump.DownloadResult) error {
			r = watchdog.reader(r)
			importDone := make(chan struct{})
			streamConsumed := make(chan struct{})
			helpers.Go(func() { h.runImportHeartbeat(streamConsumed, importDone, importHeartbeatInterval) })
			defer close(importDone)
			r = &eofDetectReader{r: r, onEOF: sync.OnceFunc(func() {
				watchdog.Stop()
				close(streamConsumed)
			})}
			var releaseSwap func()
			swapStarted := false
			impRes, importErr := r18devdump.Import(ctx, r, path, r18devdump.ImportOptions{
				SourceURL:  d.FinalURL,
				SourceDate: d.SourceDate,
				BeforeSwap: func() error {
					release, err := h.acquireDumpSwapLock(ctx)
					if err != nil {
						return err
					}
					releaseSwap = release
					swapStarted = true
					return nil
				},
				AfterSwap: func() {
					defer releaseSwap()
					releaseSwap = nil
					if reloadErr := h.reloadDumpLocked(path); reloadErr != nil {
						logging.Warnf("r18dev dump downloaded but hot-swap failed: %v", reloadErr)
					}
				},
			})
			_ = impRes
			if importErr != nil {
				if swapStarted || ctx.Err() == nil {
					if _, statErr := os.Stat(path); statErr == nil {
						if reloadErr := h.reloadDump(path); reloadErr != nil {
							logging.Warnf("r18dev dump: failed to restore handle after import error: %v", reloadErr)
						}
					}
				}
				return importErr
			}
			return nil
		}, r18devdump.DownloadOptions{
			CurrentSourceDate:     currentSourceDate,
			OnEOFProbeStart:       watchdog.Pause,
			OnEOFProbeDone:        watchdog.Resume,
			EOFProbeHeaderTimeout: h.eofProbeHeaderTimeout,
		})
		if err != nil {
			if watchdog.Fired() {
				err = fmt.Errorf("download stalled (no data received for %s): %w", stallTimeout, err)
			}
			logging.Warnf("r18dev dump download failed: %v", err)
			failErr = err
			for _, p := range []string{path + ".tmp", path + ".tmp-wal", path + ".tmp-shm"} {
				_ = os.Remove(p)
			}
			if _, statErr := os.Stat(path); statErr == nil {
				if reloadErr := h.reloadDump(path); reloadErr != nil {
					logging.Warnf("r18dev dump: failed to restore handle after failed download: %v", reloadErr)
				}
			}
			h.broadcastProgress(errorResponseKey, 0, 0, err.Error())
			return
		}
		if res.Unchanged {
			logging.Infof("r18dev dump unchanged (%s), no update needed", res.SourceDate)
			if reloadErr := h.reloadDump(path); reloadErr != nil {
				logging.Warnf("r18dev dump unchanged but hot-swap failed: %v", reloadErr)
			}
			succeeded = true
			return
		}
		succeeded = true
	}()

	c.JSON(http.StatusAccepted, gin.H{"message": "download started", "update_only": updateOnly})
}

func (h *dumpHandler) finishDownload(succeeded bool, failErr error) {
	h.mu.Lock()
	h.running = false
	if !succeeded {
		if failErr != nil {
			h.lastError = failErr.Error()
		} else {
			h.lastError = "dump operation failed unexpectedly"
		}
		h.lastErrorKind = ""
	} else {
		h.lastError = ""
		h.lastErrorKind = ""
	}
	h.mu.Unlock()
	if succeeded {
		h.broadcastProgress("done", 0, 0, "")
	}
}

func (h *dumpHandler) reloadDump(path string) error {
	return h.reloadDumpWith(path, false)
}

func (h *dumpHandler) reloadDumpLocked(path string) error {
	return h.reloadDumpWith(path, true)
}

func (h *dumpHandler) reloadDumpWith(path string, lockHeld bool) error {
	cfg := h.rt.Deps().CoreDeps.GetConfig().Clone()
	if err := h.reloadFn(cfg, lockHeld); err != nil {
		return fmt.Errorf("reload config after dump download: %w", err)
	}
	logging.Infof("r18dev dump hot-swapped: %s", path)
	return nil
}

type searchResponse struct {
	Query     string          `json:"query"`
	ContentID *string         `json:"content_id"`
	DVDID     *string         `json:"dvd_id"`
	State     string          `json:"state"`
	Matches   []dumpMatchView `json:"matches"`
}

type dumpMatchView struct {
	ContentID   string `json:"content_id"`
	DVDID       string `json:"dvd_id,omitempty"`
	ReleaseDate string `json:"release_date,omitempty"`
	ServiceCode string `json:"service_code,omitempty"`
}

// @Summary Search the r18.dev dump
// @Description Look up a dvd_id or content_id in the local r18.dev dump. Tries dvd_id first, then content_id.
// @Tags r18dev
// @Param q query string true "dvd_id or content_id to look up"
// @Produce json
// @Success 200 {object} searchResponse
// @Failure 404 {object} map[string]string
// @Failure 503 {object} map[string]string
// @Router /api/v1/r18dev/dump/search [get]
func (h *dumpHandler) search(c *gin.Context) {
	query := c.Query("q")
	if query == "" {
		c.JSON(http.StatusBadRequest, gin.H{errorResponseKey: "query parameter 'q' is required"})
		return
	}

	cfg := h.rt.Deps().CoreDeps.GetConfig()
	path := resolveDumpPath(cfg)

	h.mu.Lock()
	running := h.running
	h.mu.Unlock()
	if running {
		c.JSON(http.StatusServiceUnavailable, gin.H{errorResponseKey: "dump import in progress"})
		return
	}

	h.dumpMu.RLock()
	defer h.dumpMu.RUnlock()
	store, err := r18devdump.Open(path)
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{errorResponseKey: "dump not downloaded"})
		return
	}
	defer func() { _ = store.Close() }()

	ctx := c.Request.Context()
	matches, err := store.MatchByDisplayID(ctx, query)
	if err != nil {
		if !errors.Is(err, models.ErrDumpMiss) {
			logging.Warnf("r18dev dump search: lookup failed for %s: %v", query, err)
		}
		c.JSON(http.StatusNotFound, gin.H{errorResponseKey: "not found in dump"})
		return
	}

	resp := searchResponse{Query: query, Matches: make([]dumpMatchView, 0, len(matches))}
	first := matches[0]
	resp.State = "mapped"
	if first.DVDID == "" {
		resp.State = "no_dvd_id"
	} else if strings.EqualFold(strings.TrimSpace(query), first.ContentID) {
		resp.DVDID = &first.DVDID
	} else {
		resp.ContentID = &first.ContentID
	}
	for _, m := range matches {
		resp.Matches = append(resp.Matches, dumpMatchView{
			ContentID:   m.ContentID,
			DVDID:       m.DVDID,
			ReleaseDate: m.ReleaseDate,
			ServiceCode: m.ServiceCode,
		})
	}
	c.JSON(http.StatusOK, resp)
}

// @Summary Clear the r18.dev dump
// @Description Delete the local r18.dev dump sidecar database. After clearing, the scraper falls back to HTTP content_id resolution until the dump is re-downloaded.
// @Tags r18dev
// @Produce json
// @Success 200 {object} map[string]string
// @Failure 404 {object} map[string]string
// @Failure 409 {object} map[string]string
// @Router /api/v1/r18dev/dump [delete]
func (h *dumpHandler) clearDump(c *gin.Context) {
	if !h.tryAcquireDumpOp() {
		c.JSON(http.StatusConflict, gin.H{errorResponseKey: "another dump operation is already in progress"})
		return
	}
	defer h.releaseDumpOp()
	h.dumpMu.Lock()
	defer h.dumpMu.Unlock()

	cfg := h.rt.Deps().CoreDeps.GetConfig()
	path := resolveDumpPath(cfg)

	if _, err := os.Stat(path); err != nil {
		c.JSON(http.StatusNotFound, gin.H{errorResponseKey: "dump not present"})
		return
	}

	store, err := r18devdump.Open(path)
	if err == nil {
		_, err = store.Stats(c.Request.Context())
		_ = store.Close()
	}
	if err != nil {
		logging.Warnf("r18dev dump clear: refusing to delete invalid dump database %s: %v", path, err)
		c.JSON(http.StatusBadRequest, gin.H{errorResponseKey: "file is not a valid r18.dev dump database"})
		return
	}

	unlockReload := h.detachActiveDumpLocked()
	defer unlockReload()

	var removeErr error
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := h.removeFn(p); err != nil && !os.IsNotExist(err) && p == path {
			removeErr = err
		}
	}
	if removeErr != nil {
		logging.Warnf("r18dev dump clear: failed to delete %s: %v", path, removeErr)
		if reloadErr := h.reloadDumpLocked(path); reloadErr != nil {
			logging.Warnf("r18dev dump clear: failed to restore handle after delete error: %v", reloadErr)
		}
		c.JSON(http.StatusInternalServerError, gin.H{errorResponseKey: fmt.Sprintf("failed to delete dump file: %v", removeErr)})
		return
	}

	if reloadErr := h.reloadDumpLocked(path); reloadErr != nil {
		logging.Warnf("r18dev dump cleared but hot-swap failed: %v", reloadErr)
	}

	h.mu.Lock()
	h.lastError = ""
	h.lastErrorKind = ""
	h.mu.Unlock()

	logging.Infof("r18dev dump cleared: %s", path)
	c.JSON(http.StatusOK, gin.H{"message": "dump cleared"})
}

func (h *dumpHandler) broadcastProgress(phase string, bytes, total int64, errText string) {
	if h.broadcastProgressFn != nil {
		h.broadcastProgressFn(phase, bytes, total, errText)
		return
	}
	rt := h.rt.GetRuntime()
	if rt == nil {
		return
	}
	hub := rt.WebSocketHub()
	if hub == nil {
		return
	}
	msg := &ws.ProgressMessage{
		JobID:    dumpJobID,
		Status:   ws.ProgressStatusPending,
		Progress: progressPercent(bytes, total),
		Message:  phase,
	}
	if phase == "done" {
		msg.Status = ws.ProgressStatusSuccess
		msg.Progress = 100
	}
	if phase == errorResponseKey {
		msg.Status = ws.ProgressStatusError
		if errText == "" {
			errText = "dump operation failed"
		}
		msg.Error = errText
	}
	_ = hub.BroadcastProgress(msg)
}

func progressPercent(bytes, total int64) float64 {
	if total <= 0 {
		return -1
	}
	pct := float64(bytes) / float64(total) * 100
	if pct > 100 {
		return 100
	}
	return pct
}

type eofDetectReader struct {
	r     io.Reader
	onEOF func()
	once  sync.Once
}

func (e *eofDetectReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err == io.EOF {
		e.once.Do(e.onEOF)
	}
	return n, err
}

func (h *dumpHandler) runImportHeartbeat(streamConsumed, importDone <-chan struct{}, interval time.Duration) {
	select {
	case <-streamConsumed:
	case <-importDone:
		return
	}
	select {
	case <-importDone:
		return
	default:
	}
	h.broadcastProgress("importing", 0, 0, "")
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			h.broadcastProgress("importing", 0, 0, "")
		case <-importDone:
			return
		}
	}
}

func resolveDumpPath(cfg *config.Config) string {
	path := cfg.Metadata.R18DevDump.Path
	if path == "" {
		path = commandutil.DefaultR18DevDumpPath
	}
	return path
}

func fileSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}
