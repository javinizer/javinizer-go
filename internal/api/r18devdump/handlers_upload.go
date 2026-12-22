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

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
)

const (
	defaultUploadMaxBytes  int64 = 2 << 30
	defaultUploadMaxMemory int64 = 32 << 20
	sniffSize                    = 16
	kindValidation               = "validation"
	kindImport                   = "import"
	kindStaging                  = "staging"
	kindReload                   = "reload"
)

var sqliteMagic = []byte("SQLite format 3\x00")

func writeStageErr(c *gin.Context, err error) {
	c.JSON(http.StatusInternalServerError, gin.H{errorResponseKey: fmt.Sprintf("stage upload: %v", err)})
}

func (h *dumpHandler) failUpload(failKind *string, failErr *error, kind string, err error) {
	*failKind = kind
	*failErr = err
	h.broadcastProgress(errorResponseKey, 0, 0, err.Error())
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
				c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{errorResponseKey: "internal error during receive"})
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
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{errorResponseKey: fmt.Sprintf("request body exceeds the %d-byte upload limit", maxBytes)})
		return
	}

	rc := http.NewResponseController(c.Writer)
	if rc.SetReadDeadline(time.Time{}) != nil || rc.SetWriteDeadline(time.Time{}) != nil {
		c.JSON(http.StatusInternalServerError, gin.H{errorResponseKey: "response writer does not support deadline control"})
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
		c.JSON(http.StatusServiceUnavailable, gin.H{errorResponseKey: "server is shutting down"})
		return
	}
	switch disposition {
	case dispOversize:
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{errorResponseKey: fmt.Sprintf("request body exceeds the %d-byte upload limit", maxBytes)})
		return
	case dispStalled:
		c.Header("Connection", "close")
		c.JSON(http.StatusRequestTimeout, gin.H{errorResponseKey: ErrReceiveStalled.Error()})
		return
	case dispServerTimeout:
		c.Header("Connection", "close")
		c.JSON(http.StatusRequestTimeout, gin.H{errorResponseKey: ErrReceiveTimeout.Error()})
		return
	case dispSpoolFailure:
		writeStageErr(c, parseErr)
		return
	case dispEnvelope:
		c.JSON(http.StatusBadRequest, gin.H{errorResponseKey: "malformed multipart body: expected exactly one file part"})
		return
	case dispStaging:
	}

	watchdog.Stop()
	files := c.Request.MultipartForm.File["file"]
	if len(files) != 1 {
		c.JSON(http.StatusBadRequest, gin.H{errorResponseKey: "expected exactly one 'file' part"})
		return
	}
	fh := files[0]
	if fh.Size == 0 {
		c.JSON(http.StatusBadRequest, gin.H{errorResponseKey: "uploaded file is empty"})
		return
	}
	prov := captureProvenance(rawFilenameParam(fh))

	src, err := h.openPart(fh)
	if err != nil {
		writeStageErr(c, err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		_ = src.Close()
		writeStageErr(c, err)
		return
	}
	dst, err := os.CreateTemp(filepath.Dir(path), ".r18dev-dump-upload-*")
	if err != nil {
		_ = src.Close()
		writeStageErr(c, err)
		return
	}
	staged = dst.Name()
	_, copyErr := copyUploadStage(h.rt.ServerCtx(), dst, src)
	if err := firstErr(copyErr, src.Close(), dst.Close(), h.rt.ServerCtx().Err()); err != nil {
		writeStageErr(c, err)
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
	failKind, failErr, succeeded := "", error(nil), false
	defer func() {
		removeUploadStage(staged)
		h.mu.Lock()
		h.running = false
		if succeeded {
			h.lastError, h.lastErrorKind = "", ""
		} else if failErr != nil {
			h.lastError, h.lastErrorKind = failErr.Error(), failKind
		}
		h.mu.Unlock()
		if !succeeded && failErr != nil {
			logUploadFailure(failKind, failErr)
		}
		close(done)
	}()

	h.broadcastProgress("importing", 0, 0, "")
	stagedFile, err := os.Open(staged)
	if err != nil {
		h.failUpload(&failKind, &failErr, kindStaging, fmt.Errorf("open staged upload: %w", err))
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
		h.runRawDumpJob(ctx, br, path, prov, &fsFault, &failKind, &failErr, &succeeded)
		_ = stagedFile.Close()
	case isSQLite:
		h.runSidecarJob(ctx, staged, path, &failKind, &failErr, &succeeded)
	default:
		h.failUpload(&failKind, &failErr, kindValidation, errors.New("uploaded file is neither a gzipped r18.dev dump nor a dump sidecar database"))
	}
	if succeeded {
		h.broadcastProgress("done", 0, 0, "")
	}
}

func (h *dumpHandler) runRawDumpJob(ctx context.Context, br *bufio.Reader, path string, prov provenanceCapture, fsFault *atomic.Bool, failKind *string, failErr *error, succeeded *bool) {
	gz, err := gzip.NewReader(br)
	bounded := r18devdump.EnforceDumpSizeLimit(gz, r18devdump.MaxDecompressedDumpBytes)
	if err != nil {
		h.failUpload(failKind, failErr, kindValidation, fmt.Errorf("invalid gzip stream: %w", err))
		return
	}
	token, err := prov.token()
	if err != nil {
		h.failUpload(failKind, failErr, kindValidation, err)
		return
	}

	gzFault := &atomic.Bool{}
	var releaseSwap func()
	swapStarted := false
	_, importErr := r18devdump.Import(ctx, &fsTagReader{inner: bounded, failed: gzFault}, path, r18devdump.ImportOptions{
		RequireAllRows: true, SourceURL: token, SourceDate: r18devdump.ParseFilenameSourceDate(token),
		BeforeSwap: func() error {
			release, err := h.acquireDumpSwapLock(ctx)
			if err != nil {
				return err
			}
			releaseSwap, swapStarted = release, true
			return nil
		},
		AfterSwap: func() {
			defer releaseSwap()
			if reloadErr := h.reloadDumpLocked(path); reloadErr != nil {
				logging.Warnf("r18dev dump upload: hot-swap failed after install: %v", reloadErr)
				h.failUpload(failKind, failErr, kindReload, fmt.Errorf("dump installed but registry reload failed: %v", reloadErr))
			}
		},
	})
	if importErr != nil {
		kind := classifyImportError(importErr, fsFault.Load(), gzFault.Load())
		errOut := importErr
		if kind == kindStaging {
			errOut = fmt.Errorf("staged file read failed: %w", importErr)
		}
		h.failUpload(failKind, failErr, kind, errOut)
		if swapStarted || ctx.Err() == nil {
			if reloadErr := h.reloadDump(path); reloadErr != nil {
				logging.Warnf("r18dev dump upload: failed to restore handle after failed import: %v", reloadErr)
			}
		}
		return
	}
	if *failErr == nil {
		*succeeded = true
	}
}

func (h *dumpHandler) runSidecarJob(ctx context.Context, staged, path string, failKind *string, failErr *error, succeeded *bool) {
	store, err := r18devdump.ValidateSidecar(ctx, staged)
	if err != nil {
		h.failUpload(failKind, failErr, kindValidation, err)
		return
	}
	_ = store.Close()

	releaseSwap, err := h.acquireDumpSwapLock(ctx)
	if err != nil {
		h.failUpload(failKind, failErr, kindStaging, fmt.Errorf("install upload: %w", err))
		return
	}
	renameFn := h.renameFn
	if renameFn == nil {
		renameFn = r18devdump.ReplaceFile
	}
	if renameErr := renameFn(staged, path); renameErr != nil {
		if reloadErr := h.reloadDumpLocked(path); reloadErr != nil {
			logging.Warnf("r18dev dump upload: failed to restore handle after failed rename: %v", reloadErr)
		}
		releaseSwap()
		h.failUpload(failKind, failErr, kindStaging, fmt.Errorf("install upload: %w", renameErr))
		return
	}
	reloadErr := h.reloadDumpLocked(path)
	releaseSwap()
	if reloadErr != nil {
		h.failUpload(failKind, failErr, kindReload, fmt.Errorf("dump installed but registry reload failed: %v", reloadErr))
		return
	}
	*succeeded = true
}
