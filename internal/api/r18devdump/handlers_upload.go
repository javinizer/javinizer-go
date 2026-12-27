package r18devdump

import (
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
)

const (
	// The sidecar built from the December 2026 dump is just over 2 GiB; leave room for growth.
	defaultUploadMaxBytes  int64 = 8 << 30
	defaultUploadMaxMemory int64 = 32 << 20
	sniffSize                    = 16
	kindValidation               = "validation"
	kindImport                   = "import"
	kindStaging                  = "staging"
	kindReload                   = "reload"
)

var sqliteMagic = []byte("SQLite format 3\x00")

func logUploadFailure(kind string, err error) {
	entry := logging.WithField("error_kind", kind)
	var batchErr *r18devdump.ImportBatchError
	if errors.As(err, &batchErr) {
		entry.WithField("batch_error", batchErr.Error()).Warn("r18dev dump upload failed")
		return
	}
	entry.Warn("r18dev dump upload failed; see dump status for details")
}

// @Summary Upload the r18.dev dump manually
// @Description Accepts one uploaded file: a pre-built dump sidecar (.db, validated then swapped in) or the raw upstream gzipped pg_dump (.sql.gz, gunzipped and imported through the standard pipeline). The body is received and staged synchronously (deterministic 400/408/409/413/500 failures), then validation/import/install runs asynchronously with progress over the dump WebSocket channel. Returns 409 while any dump operation (download/update/upload/clear) is running.
// @Tags r18dev
// @Accept mpfd
// @Produce json
// @Param file formData file true "dump file (.db sidecar or .sql.gz raw dump)"
// @Success 202 {object} map[string]string
// @Failure 400 {object} map[string]string "malformed multipart envelope or no/multiple/empty file part (incl. empty filename)"
// @Failure 408 {object} map[string]string "receive stall or server read-timer timeout (connection disposed; retry on a fresh connection)"
// @Failure 409 {object} map[string]string
// @Failure 413 {object} map[string]string "body exceeds the upload size limit"
// @Failure 500 {object} map[string]string "deadline lift unsupported, staging failure, or panic"
// @Router /api/v1/r18dev/dump/upload [post]
func (h *dumpHandler) startUpload(c *gin.Context) {
	taskDone, ok := h.beginDumpOp(c)
	if !ok {
		return
	}
	path := resolveDumpPath(h.rt.Deps().CoreDeps.GetConfig())
	staged, handedOff := "", false
	defer func() {
		if handedOff {
			return
		}
		defer taskDone()
		removeUploadStage(staged)
		if rec := recover(); rec != nil {
			logging.Warnf("r18dev dump upload: panic during receive: %v", rec)
			h.releaseDumpOp()
			if !c.Writer.Written() {
				c.AbortWithStatusJSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: "internal error during receive"})
			}
			return
		}
		h.releaseDumpOp()
	}()

	maxBytes, maxMemory := h.uploadMaxBytes, h.uploadMaxMemory
	if maxBytes <= 0 {
		maxBytes = defaultUploadMaxBytes
	}
	if maxMemory <= 0 {
		maxMemory = defaultUploadMaxMemory
	}
	if c.Request.ContentLength > maxBytes {
		core.WriteError(c, http.StatusRequestEntityTooLarge, fmt.Sprintf("request body exceeds the %d-byte upload limit", maxBytes))
		return
	}

	rc := http.NewResponseController(c.Writer)
	if rc.SetReadDeadline(time.Time{}) != nil || rc.SetWriteDeadline(time.Time{}) != nil {
		core.WriteError(c, http.StatusInternalServerError, "response writer does not support deadline control")
		return
	}

	watchdog := newStallWatchdog(h.receiveStallTimeout())
	var bodyBytes atomic.Int64
	throttledBroadcast := newThrottledProgress(500*time.Millisecond, func(bytes, total int64) {
		h.broadcastProgress("downloading", bytes, total, "")
	})
	wrapped := newReceiveWrapper(http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes), watchdog, func(n int64) {
		throttledBroadcast(bodyBytes.Add(n), c.Request.ContentLength)
	})
	c.Request.Body = wrapped
	runCtx, cancelRun := context.WithCancel(h.rt.ServerCtx())
	var receiveWorkers sync.WaitGroup
	defer func() { cancelRun(); receiveWorkers.Wait() }()
	receiveWorkers.Go(func() {
		select {
		case <-h.rt.ServerCtx().Done():
		case <-runCtx.Done():
		}
		if h.rt.ServerCtx().Err() != nil {
			_ = rc.SetReadDeadline(time.Now())
		}
	})
	receiveWorkers.Go(func() {
		watchdog.run(runCtx, func() { wrapped.onStall(func() { _ = rc.SetReadDeadline(time.Now()) }) })
	})
	defer watchdog.Stop()

	parseErr := c.Request.ParseMultipartForm(maxMemory)
	if c.Request.MultipartForm != nil {
		defer func() { _ = c.Request.MultipartForm.RemoveAll() }()
	}

	disposition := wrapped.classify(parseErr)
	if h.rt.ServerCtx().Err() != nil {
		c.Header("Connection", "close")
		core.WriteError(c, http.StatusServiceUnavailable, "server is shutting down")
		return
	}
	switch disposition {
	case dispOversize:
		core.WriteError(c, http.StatusRequestEntityTooLarge, fmt.Sprintf("request body exceeds the %d-byte upload limit", maxBytes))
		return
	case dispStalled:
		c.Header("Connection", "close")
		core.WriteError(c, http.StatusRequestTimeout, ErrReceiveStalled.Error())
		return
	case dispServerTimeout:
		c.Header("Connection", "close")
		core.WriteError(c, http.StatusRequestTimeout, ErrReceiveTimeout.Error())
		return
	case dispSpoolFailure:
		core.WriteError(c, http.StatusInternalServerError, fmt.Sprintf("stage upload: %v", parseErr))
		return
	case dispEnvelope:
		core.WriteError(c, http.StatusBadRequest, "malformed multipart body: expected exactly one file part")
		return
	case dispStaging:
	}

	watchdog.Stop()
	files := c.Request.MultipartForm.File["file"]
	if len(files) != 1 {
		core.WriteError(c, http.StatusBadRequest, "expected exactly one 'file' part")
		return
	}
	fh := files[0]
	if fh.Size == 0 {
		core.WriteError(c, http.StatusBadRequest, "uploaded file is empty")
		return
	}
	prov := captureProvenance(rawFilenameParam(fh))

	src, err := h.openPart(fh)
	if err != nil {
		core.WriteError(c, http.StatusInternalServerError, fmt.Sprintf("stage upload: %v", err))
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		_ = src.Close()
		core.WriteError(c, http.StatusInternalServerError, fmt.Sprintf("stage upload: %v", err))
		return
	}
	dst, err := os.CreateTemp(filepath.Dir(path), ".r18dev-dump-upload-*")
	if err != nil {
		_ = src.Close()
		core.WriteError(c, http.StatusInternalServerError, fmt.Sprintf("stage upload: %v", err))
		return
	}
	staged = dst.Name()
	_, copyErr := copyUploadStage(h.rt.ServerCtx(), dst, src)
	if err := firstErr(copyErr, src.Close(), dst.Close(), h.rt.ServerCtx().Err()); err != nil {
		core.WriteError(c, http.StatusInternalServerError, fmt.Sprintf("stage upload: %v", err))
		return
	}

	h.mu.Lock()
	done := h.resetOpStateLocked()
	h.mu.Unlock()
	cancelRun()
	receiveWorkers.Wait()
	handedOff = true
	go func() {
		defer taskDone()
		h.runUploadJob(h.rt.ServerCtx(), path, staged, prov, done)
	}()
	c.JSON(http.StatusAccepted, gin.H{"message": "upload staged; validation and install running"})
}

func (h *dumpHandler) openPart(fh *multipart.FileHeader) (multipart.File, error) {
	if h.openPartFn != nil {
		return h.openPartFn(fh)
	}
	return fh.Open()
}

func (h *dumpHandler) receiveStallTimeout() time.Duration {
	if h.stallTimeout > 0 {
		return h.stallTimeout
	}
	return dumpStallTimeout
}

func classifyImportError(importErr error, fsFault, gzFault bool) string {
	switch {
	case fsFault || errors.Is(importErr, r18devdump.ErrDumpSwap):
		return kindStaging
	case gzFault ||
		errors.Is(importErr, r18devdump.ErrDumpInvalid) ||
		errors.Is(importErr, r18devdump.ErrDumpNoRows) ||
		errors.Is(importErr, r18devdump.ErrTruncatedDump) ||
		errors.Is(importErr, r18devdump.ErrDumpTypedValue) ||
		errors.Is(importErr, r18devdump.ErrDumpNonCanonicalID) ||
		errors.Is(importErr, r18devdump.ErrDumpTooLarge):
		return kindValidation
	default:
		return kindImport
	}
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

func rawFilenameParam(fh *multipart.FileHeader) string {
	_, params, err := mime.ParseMediaType(fh.Header.Get("Content-Disposition"))
	if err != nil {
		return ""
	}
	return params["filename"]
}

type fsTagReader struct {
	inner  io.Reader
	failed *atomic.Bool
}

func (r *fsTagReader) Read(p []byte) (int, error) {
	n, err := r.inner.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		r.failed.Store(true)
	}
	return n, err
}

func (h *dumpHandler) runUploadJob(ctx context.Context, path, staged string, prov provenanceCapture, done chan struct{}) {
	var failKind string
	var failErr error
	defer func() {
		removeUploadStage(staged)
		h.mu.Lock()
		h.running = false
		if failErr == nil {
			h.lastError, h.lastErrorKind = "", ""
		} else {
			h.lastError, h.lastErrorKind = failErr.Error(), failKind
		}
		h.mu.Unlock()
		if failErr != nil {
			logUploadFailure(failKind, failErr)
		}
		close(done)
	}()

	h.broadcastProgress("importing", 0, 0, "")
	stagedFile, err := os.Open(staged)
	if err != nil {
		failKind, failErr = kindStaging, fmt.Errorf("open staged upload: %w", err)
		h.broadcastProgress("error", 0, 0, failErr.Error())
		return
	}
	var fsFault atomic.Bool
	br := bufio.NewReader(&fsTagReader{inner: stagedFile, failed: &fsFault})
	head, _ := br.Peek(sniffSize)
	isGzip := len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b
	isSQLite := len(head) >= sniffSize && string(head) == string(sqliteMagic)
	if !isGzip {
		_ = stagedFile.Close()
	}

	switch {
	case isGzip:
		var succeeded bool
		h.runRawDumpJob(ctx, br, path, prov, &fsFault, &failKind, &failErr, &succeeded)
		_ = stagedFile.Close()
		if !succeeded {
			return
		}
	case isSQLite:
		failKind, failErr = h.runSidecarJob(ctx, staged, path)
	default:
		failKind, failErr = kindValidation, errors.New("uploaded file is neither a gzipped r18.dev dump nor a dump sidecar database")
	}
	if failErr != nil {
		h.broadcastProgress("error", 0, 0, failErr.Error())
		return
	}
	h.broadcastProgress("done", 0, 0, "")
}

func (h *dumpHandler) runRawDumpJob(ctx context.Context, br *bufio.Reader, path string, prov provenanceCapture, fsFault *atomic.Bool, failKind *string, failErr *error, succeeded *bool) {
	kind, err := h.runRawDump(ctx, br, path, prov, fsFault)
	if err != nil {
		*failKind, *failErr = kind, err
		h.broadcastProgress("error", 0, 0, err.Error())
		return
	}
	*succeeded = true
}

func (h *dumpHandler) runRawDump(ctx context.Context, br *bufio.Reader, path string, prov provenanceCapture, fsFault *atomic.Bool) (string, error) {
	gz, err := gzip.NewReader(br)
	bounded := r18devdump.EnforceDumpSizeLimit(gz, r18devdump.MaxDecompressedDumpBytes)
	if err != nil {
		return kindValidation, fmt.Errorf("invalid gzip stream: %w", err)
	}
	token, err := prov.token()
	if err != nil {
		return kindValidation, err
	}

	gzFault := &atomic.Bool{}
	swapStarted, reloadErr, importErr := h.importWithSwapLock(ctx, &fsTagReader{inner: bounded, failed: gzFault}, path, r18devdump.ImportOptions{
		RequireAllRows: true, SourceURL: token, SourceDate: r18devdump.ParseFilenameSourceDate(token),
	})
	if reloadErr != nil {
		logging.Warnf("r18dev dump upload: hot-swap failed after install: %v", reloadErr)
	}
	if importErr != nil {
		kind := classifyImportError(importErr, fsFault.Load(), gzFault.Load())
		errOut := importErr
		if kind == kindStaging {
			errOut = fmt.Errorf("staged file read failed: %w", importErr)
		}
		if swapStarted || ctx.Err() == nil {
			if restoreErr := h.reloadDumpWith(path, false); restoreErr != nil {
				logging.Warnf("r18dev dump upload: failed to restore handle after failed import: %v", restoreErr)
			}
		}
		return kind, errOut
	}
	if reloadErr != nil {
		return kindReload, fmt.Errorf("dump installed but registry reload failed: %v", reloadErr)
	}
	return "", nil
}

func (h *dumpHandler) runSidecarJob(ctx context.Context, staged, path string) (string, error) {
	store, err := r18devdump.ValidateSidecar(ctx, staged)
	if err != nil {
		return kindValidation, err
	}
	_ = store.Close()

	releaseSwap, err := h.acquireDumpSwapLock(ctx)
	if err != nil {
		return kindStaging, fmt.Errorf("install upload: %w", err)
	}
	renameFn := h.renameFn
	if renameFn == nil {
		renameFn = r18devdump.ReplaceFile
	}
	if renameErr := renameFn(staged, path); renameErr != nil {
		if reloadErr := h.reloadDumpWith(path, true); reloadErr != nil {
			logging.Warnf("r18dev dump upload: failed to restore handle after failed rename: %v", reloadErr)
		}
		releaseSwap()
		return kindStaging, fmt.Errorf("install upload: %w", renameErr)
	}
	reloadErr := h.reloadDumpWith(path, true)
	releaseSwap()
	if reloadErr != nil {
		return kindReload, fmt.Errorf("dump installed but registry reload failed: %v", reloadErr)
	}
	return "", nil
}
