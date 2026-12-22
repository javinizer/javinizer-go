package r18devdump

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
)

const uploadOneRowDump = "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n"

func gzBytes(t *testing.T, dump string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	_, err := gw.Write([]byte(dump))
	require.NoError(t, err)
	require.NoError(t, gw.Close())
	return buf.Bytes()
}

type uploadReq struct {
	body          []byte
	contentType   string
	contentLength int64
}

// buildUploadBody constructs a multipart body with the given RAW filename
// parameter — the raw Content-Disposition value the handler must inspect.
func buildUploadBody(t *testing.T, data []byte, rawFilename string) uploadReq {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	hdr := textproto.MIMEHeader{}
	hdr.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, rawFilename))
	hdr.Set("Content-Type", "application/octet-stream")
	pw, err := mw.CreatePart(hdr)
	require.NoError(t, err)
	_, err = pw.Write(data)
	require.NoError(t, err)
	require.NoError(t, mw.Close())
	return uploadReq{body: buf.Bytes(), contentType: mw.FormDataContentType(), contentLength: int64(buf.Len())}
}

type uploadTestServer struct {
	srv    *httptest.Server
	client *http.Client
}

// newUploadTestServer serves startUpload/clearDump over a real listener so
// ResponseController deadline operations behave exactly as in production.
func newUploadTestServer(t *testing.T, h *dumpHandler) *uploadTestServer {
	t.Helper()
	router := gin.New()
	router.POST("/api/v1/r18dev/dump/upload", h.startUpload)
	router.POST("/api/v1/r18dev/dump/update", h.startUpdate)
	router.POST("/api/v1/r18dev/dump/download", h.startDownload)
	router.DELETE("/api/v1/r18dev/dump", h.clearDump)
	srv := httptest.NewServer(router)
	t.Cleanup(func() {
		h.rt.Shutdown()
		srv.Close()
		shutdownTestHandler(h)
	})
	return &uploadTestServer{srv: srv, client: srv.Client()}
}

// newUploadTestServerH2 serves the same routes over TLS HTTP/2.
func newUploadTestServerH2(t *testing.T, h *dumpHandler) *uploadTestServer {
	t.Helper()
	router := gin.New()
	router.POST("/api/v1/r18dev/dump/upload", h.startUpload)
	router.POST("/api/v1/r18dev/dump/update", h.startUpdate)
	router.POST("/api/v1/r18dev/dump/download", h.startDownload)
	srv := httptest.NewUnstartedServer(router)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(func() {
		h.rt.Shutdown()
		srv.Close()
		shutdownTestHandler(h)
	})
	return &uploadTestServer{srv: srv, client: srv.Client()}
}

func (s *uploadTestServer) doUpload(t *testing.T, r uploadReq) (status int, body string, connHeader string) {
	t.Helper()
	var rdr io.Reader = bytes.NewReader(r.body)
	req, err := http.NewRequest(http.MethodPost, s.srv.URL+"/api/v1/r18dev/dump/upload", rdr)
	require.NoError(t, err)
	req.Header.Set("Content-Type", r.contentType)
	req.ContentLength = r.contentLength
	if r.contentLength < 0 {
		req.TransferEncoding = []string{"chunked"}
	}
	resp, err := s.client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(b), resp.Header.Get("Connection")
}

func (s *uploadTestServer) doClear(t *testing.T) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodDelete, s.srv.URL+"/api/v1/r18dev/dump", nil)
	require.NoError(t, err)
	resp, err := s.client.Do(req)
	require.NoError(t, err)
	return resp
}

func validSidecarFixture(t *testing.T, sourceURL string) []byte {
	t.Helper()
	dir := t.TempDir()
	src := dir + "/sidecar.db"
	_, err := r18devdump.Import(context.Background(), strings.NewReader(uploadOneRowDump), src, r18devdump.ImportOptions{SourceURL: sourceURL, SourceDate: "2026-09-20"})
	require.NoError(t, err)
	data, err := os.ReadFile(src)
	require.NoError(t, err)
	return data
}

func awaitDone(t *testing.T, h *dumpHandler, d time.Duration) {
	t.Helper()
	h.mu.Lock()
	done := h.done
	h.mu.Unlock()
	require.NotNil(t, done, "accepted operation should have a done channel")
	if err := waitDumpDone(done, d); err != nil {
		t.Fatalf("operation did not finish in %s\n%s", d, dumpTimeoutDiagnostics(h))
	}
}

func handlerState(h *dumpHandler) (lastErr, kind string, running bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastError, h.lastErrorKind, h.running
}

func seedStatusError(h *dumpHandler, kind string) {
	h.mu.Lock()
	h.lastError = "previous failure"
	h.lastErrorKind = kind
	h.mu.Unlock()
}

func newUploadHandler(t *testing.T) (*dumpHandler, string, *uploadTestServer) {
	t.Helper()
	h, dumpPath, _ := newTestHandlerWithHub(t)
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }
	return h, dumpPath, newUploadTestServer(t, h)
}

func TestUpload_RawDump_HappyPath_HTTP2(t *testing.T) {
	h, dumpPath, _ := newTestHandlerWithHub(t)
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }
	srv := newUploadTestServerH2(t, h)

	status, body, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
	require.Equal(t, http.StatusAccepted, status, "h2 upload must not fail closed on deadline control: %s", body)
	awaitFixtureDone(t, h)
	lastErr, kind, _ := handlerState(h)
	assert.Empty(t, lastErr)
	assert.Empty(t, kind)
	store, err := r18devdump.Open(dumpPath)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	_, err = store.Stats(context.Background())
	require.NoError(t, err)
}

func TestUpload_EnvelopeFailures(t *testing.T) {
	mk := func(mods func(mw *multipart.Writer)) uploadReq {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		mods(mw)
		_ = mw.Close()
		return uploadReq{body: buf.Bytes(), contentType: mw.FormDataContentType(), contentLength: int64(buf.Len())}
	}

	cases := []struct {
		name string
		mk   func(mw *multipart.Writer)
	}{
		{"no file part", func(mw *multipart.Writer) {
			_ = mw.WriteField("other", "x")
		}},
		{"two file parts", func(mw *multipart.Writer) {
			for _, n := range []string{"a.gz", "b.gz"} {
				pw, _ := mw.CreateFormFile("file", n)
				_, _ = pw.Write([]byte("data"))
			}
		}},
		{"empty file part", func(mw *multipart.Writer) {
			pw, _ := mw.CreateFormFile("file", "empty.gz")
			_, _ = pw.Write([]byte{})
		}},
		{"wrong field name", func(mw *multipart.Writer) {
			pw, _ := mw.CreateFormFile("notfile", "dump.gz")
			_, _ = pw.Write([]byte("data"))
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, dumpPath, srv := newUploadHandler(t)
			seedStatusError(h, "import")
			status, _, _ := srv.doUpload(t, mk(tc.mk))
			assert.Equal(t, http.StatusBadRequest, status)
			lastErr, kind, running := handlerState(h)
			assert.Equal(t, "previous failure", lastErr, "sync failures must not touch status")
			assert.Equal(t, "import", kind)
			assert.False(t, running)
			_, err := os.Stat(dumpPath + ".upload")
			assert.True(t, os.IsNotExist(err), "nothing may be staged")
		})
	}

	t.Run("malformed boundary", func(t *testing.T) {
		_, _, srv := newUploadHandler(t)
		req := mk(func(mw *multipart.Writer) {
			pw, _ := mw.CreateFormFile("file", "x.gz")
			_, _ = pw.Write([]byte("data"))
		})
		req.contentType = strings.Replace(req.contentType, "boundary=", "boundary=broken-", 1)
		status, _, _ := srv.doUpload(t, req)
		assert.Equal(t, http.StatusBadRequest, status)
	})

	t.Run("empty filename is envelope 400 not provenance", func(t *testing.T) {
		_, _, srv := newUploadHandler(t)
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		hdr := textproto.MIMEHeader{}
		hdr.Set("Content-Disposition", `form-data; name="file"`) // no filename ⇒ value part
		hdr.Set("Content-Type", "application/octet-stream")
		pw, _ := mw.CreatePart(hdr)
		_, _ = pw.Write([]byte("data"))
		_ = mw.Close()
		status, _, _ := srv.doUpload(t, uploadReq{body: buf.Bytes(), contentType: mw.FormDataContentType(), contentLength: int64(buf.Len())})
		assert.Equal(t, http.StatusBadRequest, status)
	})
}

func TestUpload_ChunkedOverflow_MaxBytesReader(t *testing.T) {
	h, _, srv := newUploadHandler(t)
	h.uploadMaxBytes = 100

	req := buildUploadBody(t, []byte(strings.Repeat("x", 5000)), "big.gz")
	req.contentLength = -1 // chunked / unknown length
	status, _, _ := srv.doUpload(t, req)
	assert.Equal(t, http.StatusRequestEntityTooLarge, status, "crossed cap must give 413 even with unknown length")
	_, _, running := handlerState(h)
	assert.False(t, running)
}

func TestUpload_InboundStall_408ThenFreshRetrySucceeds(t *testing.T) {
	h, _, srv := newUploadHandler(t)
	h.stallTimeout = 100 * time.Millisecond
	seedStatusError(h, "import")

	// Craft the multipart prefix manually and stall mid-part.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	hdr := textproto.MIMEHeader{}
	hdr.Set("Content-Disposition", `form-data; name="file"; filename="slow.gz"`)
	hdr.Set("Content-Type", "application/octet-stream")
	pw, err := mw.CreatePart(hdr)
	require.NoError(t, err)
	_, _ = pw.Write([]byte("partial"))
	prefix := buf.Bytes()

	pr, pipeW := io.Pipe()
	req, err := http.NewRequest(http.MethodPost, srv.srv.URL+"/api/v1/r18dev/dump/upload", pr)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.ContentLength = -1
	req.TransferEncoding = []string{"chunked"}

	go func() {
		_, _ = pipeW.Write(prefix)
		time.Sleep(400 * time.Millisecond) // stall past the watchdog timeout, then resume
		_, _ = pipeW.Write([]byte("more"))
		_ = pipeW.Close()
	}()

	resp, err := srv.client.Do(req)
	require.NoError(t, err)
	bodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusRequestTimeout, resp.StatusCode)
	assert.True(t, resp.Close, "the handler must dispose of the connection (Go parses Connection: close into resp.Close and strips the header)")
	assert.Contains(t, string(bodyBytes), ErrReceiveStalled.Error())

	lastErr, kind, running := handlerState(h)
	assert.Equal(t, "previous failure", lastErr, "408 receive failures must not touch status")
	assert.Equal(t, "import", kind)
	assert.False(t, running, "lock must be released after a 408")

	// Fresh retry on a NEW connection succeeds (fresh watchdog/lock).
	status, _, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
	require.Equal(t, http.StatusAccepted, status)
	awaitFixtureDone(t, h)
	lastErr, kind, _ = handlerState(h)
	assert.Empty(t, lastErr)
	assert.Empty(t, kind)
}

func TestUpload_InvalidSidecar_ValidationAndPreservesExisting(t *testing.T) {
	h, dumpPath, srv := newUploadHandler(t)
	buildTestDump(t, dumpPath, "118ipx00535", "IPX-535")

	bad := validSidecarFixture(t, "https://example/x.sql.gz")
	bad = bad[:len(bad)/2]
	status, _, _ := srv.doUpload(t, buildUploadBody(t, bad, "dump.db"))
	require.Equal(t, http.StatusAccepted, status)
	awaitFixtureDone(t, h)
	_, kind, _ := handlerState(h)
	assert.Equal(t, "validation", kind)
	_, statErr := os.Stat(dumpPath)
	require.NoError(t, statErr, "previous dump must remain installed")
}

func TestUpload_RawDump_URLFilenameRejectedValidation(t *testing.T) {
	h, _, srv := newUploadHandler(t)
	status, _, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "https://x/dumps/r18dotdev_dump_2026-09-20.sql.gz"))
	require.Equal(t, http.StatusAccepted, status)
	awaitFixtureDone(t, h)
	lastErr, kind, _ := handlerState(h)
	assert.Equal(t, "validation", kind, "URL-shaped provenance rejected for gzip payloads")
	assert.Contains(t, lastErr, "URL")
}

func TestUpload_RawDump_TraversalFilenameReducedToBasename(t *testing.T) {
	h, dumpPath, srv := newUploadHandler(t)
	status, _, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), `..\evil_r18dotdev_dump_2026-09-20.sql.gz`))
	require.Equal(t, http.StatusAccepted, status)
	awaitFixtureDone(t, h)
	lastErr, _, _ := handlerState(h)
	assert.Empty(t, lastErr)
	store, err := r18devdump.Open(dumpPath)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	stats, err := store.Stats(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "evil_r18dotdev_dump_2026-09-20.sql.gz", stats.SourceURL)
	assert.Equal(t, "2026-09-20", stats.SourceDate)
}

func TestUpload_RawDump_MalformedDateInstallsWithEmptyDate(t *testing.T) {
	h, dumpPath, srv := newUploadHandler(t)
	status, _, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-13-99.sql.gz"))
	require.Equal(t, http.StatusAccepted, status)
	awaitFixtureDone(t, h)
	lastErr, kind, _ := handlerState(h)
	assert.Empty(t, lastErr, "malformed embedded date must not reject the upload")
	assert.Empty(t, kind)
	store, err := r18devdump.Open(dumpPath)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	stats, err := store.Stats(context.Background())
	require.NoError(t, err)
	assert.Empty(t, stats.SourceDate)
}

func TestUpload_Sidecar_ReloadFailureAfterRename_FileKept(t *testing.T) {
	h, dumpPath, srv := newUploadHandler(t)
	h.reloadFn = func(_ *config.Config, _ bool) error { return fmt.Errorf("simulated reload failure") }

	status, _, _ := srv.doUpload(t, buildUploadBody(t, validSidecarFixture(t, "https://example/new.sql.gz"), "new.db"))
	require.Equal(t, http.StatusAccepted, status)
	awaitFixtureDone(t, h)
	lastErr, kind, _ := handlerState(h)
	assert.Equal(t, "reload", kind)
	assert.Contains(t, lastErr, "reload")
	_, err := os.Stat(dumpPath)
	require.NoError(t, err, "a reload failure must never delete the installed (valid) dump")
}

func TestClear_AcquiresGuard_UploadDuringClear409(t *testing.T) {
	h, dumpPath, srv := newUploadHandler(t)
	buildTestDump(t, dumpPath, "118ipx00535", "IPX-535")

	release := make(chan struct{})
	entered := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var once sync.Once
	h.reloadFn = func(_ *config.Config, _ bool) error {
		once.Do(func() { close(entered) })
		<-release
		return nil
	}

	clearDone := make(chan *http.Response, 1)
	go func() { clearDone <- srv.doClear(t) }()

	<-entered
	status, _, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
	assert.Equal(t, http.StatusConflict, status, "clear must hold the shared guard for its whole duration")

	unblock()
	resp := <-clearDone
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }
	status, _, _ = srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
	assert.Equal(t, http.StatusAccepted, status)
	awaitFixtureDone(t, h)
}

func TestClear_DuringUploadJob409(t *testing.T) {
	h, dumpPath, srv := newUploadHandler(t)
	buildTestDump(t, dumpPath, "118ipx00535", "IPX-535")

	// Hold the job in progress via reloadFn gate.
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	h.reloadFn = func(_ *config.Config, _ bool) error { <-release; return nil }
	status, _, _ := srv.doUpload(t, buildUploadBody(t, validSidecarFixture(t, "https://example/x.sql.gz"), "new.db"))
	require.Equal(t, http.StatusAccepted, status)

	// Poll until job is running (reloadFn may not have fired yet; the guard is
	// held by the job regardless).
	require.Eventually(t, func() bool {
		_, _, running := handlerState(h)
		return running
	}, 2*time.Second, 10*time.Millisecond)

	resp := srv.doClear(t)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusConflict, resp.StatusCode, "clear during an upload job must 409")

	unblock()
	awaitFixtureDone(t, h)
}

func TestUpload_UnsupportedDeadlineWriter_FailsClosed(t *testing.T) {
	// A bare gin test context wraps httptest.ResponseRecorder, which cannot
	// honor ResponseController deadlines — exactly the unsupported-writer case.
	h, _, _ := newTestHandlerWithHub(t)
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }
	seedStatusError(h, "import")

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz")
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/upload", bytes.NewReader(req.body))
	c.Request.Header.Set("Content-Type", req.contentType)
	c.Request.ContentLength = req.contentLength

	h.startUpload(c)
	assert.Equal(t, http.StatusInternalServerError, w.Code, "unsupported writer fails closed with 500 before receiving the body")
	assert.Contains(t, w.Body.String(), "deadline control")
	lastErr, kind, running := handlerState(h)
	assert.Equal(t, "previous failure", lastErr, "sync failures never touch status")
	assert.Equal(t, "import", kind)
	assert.False(t, running, "guard fully released")
}

func TestUpload_DesktopDeadlineServer_SlowBodySucceeds(t *testing.T) {
	// Mirrors the desktop server policy (30s read/write deadlines, scaled
	// down 100x): without the per-request lift this body would be cut off.
	h, dumpPath, _ := newTestHandlerWithHub(t)
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }

	router := gin.New()
	router.POST("/api/v1/r18dev/dump/upload", h.startUpload)
	srv := &http.Server{
		Handler:      router,
		ReadTimeout:  300 * time.Millisecond,
		WriteTimeout: 300 * time.Millisecond,
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	data := buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz")
	pr, pw := io.Pipe()
	req, err := http.NewRequest(http.MethodPost, "http://"+ln.Addr().String()+"/api/v1/r18dev/dump/upload", pr)
	require.NoError(t, err)
	req.Header.Set("Content-Type", data.contentType)
	req.ContentLength = -1
	req.TransferEncoding = []string{"chunked"}

	// Trickle the body at 10% every 80ms => total ~800ms >> 300ms deadlines.
	go func() {
		chunk := len(data.body) / 10
		for i := 0; i < len(data.body); i += chunk {
			end := i + chunk
			if end > len(data.body) {
				end = len(data.body)
			}
			if _, err := pw.Write(data.body[i:end]); err != nil {
				return
			}
			time.Sleep(80 * time.Millisecond)
		}
		_ = pw.Close()
	}()

	resp, err := (&http.Client{}).Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusAccepted, resp.StatusCode, "per-request deadline lift must let slow bodies past desktop server timeouts")
	awaitFixtureDone(t, h)
	store, err := r18devdump.Open(dumpPath)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	_, err = store.Stats(context.Background())
	require.NoError(t, err)
}

func TestUpload_InboundStall_408_HTTP2(t *testing.T) {
	// Same stall semantics over HTTP/2: the expired deadline closes the body
	// pipe and the response is a GOAWAY'd-stall. Go strips Connection headers
	// on h2; assert the 408 + cleanup and a fresh-retry success.
	h, _, _ := newTestHandlerWithHub(t)
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }
	h.stallTimeout = 100 * time.Millisecond
	srv := newUploadTestServerH2(t, h)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	hdr := textproto.MIMEHeader{}
	hdr.Set("Content-Disposition", `form-data; name="file"; filename="slow.gz"`)
	hdr.Set("Content-Type", "application/octet-stream")
	pw, err := mw.CreatePart(hdr)
	require.NoError(t, err)
	_, _ = pw.Write([]byte("partial"))
	prefix := buf.Bytes()

	pr, pipeW := io.Pipe()
	defer func() { _ = pr.Close() }()
	req, err := http.NewRequest(http.MethodPost, srv.srv.URL+"/api/v1/r18dev/dump/upload", pr)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.ContentLength = -1

	go func() {
		_, _ = pipeW.Write(prefix)
		time.Sleep(400 * time.Millisecond)
		_, _ = pipeW.Write([]byte("more"))
		_ = pipeW.Close()
	}()

	resp, err := srv.client.Do(req)
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusRequestTimeout, resp.StatusCode)
	assert.Contains(t, string(body), ErrReceiveStalled.Error())
	_, _, running := handlerState(h)
	assert.False(t, running)
}

func TestUpload_StagingCreatesMissingParentDir(t *testing.T) {
	// Fresh-install layout: data/r18dev/ may not exist when the first upload
	// arrives (nothing else creates it outside Import).
	h, _, _ := newTestHandlerWithHub(t)
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }
	nested := t.TempDir() + "/data/r18dev/r18dev_dump.db"
	cfg := &config.Config{}
	cfg.Metadata.R18DevDump.Path = nested
	cfg.Metadata.R18DevDump.Enabled = true
	h.rt.SetConfig(cfg)
	srv := newUploadTestServer(t, h)

	status, body, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
	require.Equal(t, http.StatusAccepted, status, body)
	awaitFixtureDone(t, h)
	lastErr, _, _ := handlerState(h)
	require.Empty(t, lastErr)
	store, err := r18devdump.Open(nested)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	_, err = store.Stats(context.Background())
	require.NoError(t, err)
}

func TestProvenanceToken_Rules(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
		err  bool
	}{
		{"canonical", "r18dotdev_dump_2026-09-20.sql.gz", "r18dotdev_dump_2026-09-20.sql.gz", false},
		{"traversal backslash", `..\evil.sql.gz`, "evil.sql.gz", false},
		{"traversal slash", "/abs/path.sql.gz", "path.sql.gz", false},
		{"url rejected", "https://x/dumps/y.sql.gz", "", true},
		{"separator only", `\\`, "", true},
		{"relative dotdot", "..", "", true},
		{"single slash", "/", "", true},
		{"empty", "", "", true},
		{"unicode ok", "データ.sql.gz", "データ.sql.gz", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := captureProvenance(tc.raw).token()
			if tc.err {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}

	t.Run("tooLong rejected", func(t *testing.T) {
		_, err := captureProvenance(strings.Repeat("a", 300)).token()
		assert.Error(t, err)
	})

	t.Run("control chars replaced", func(t *testing.T) {
		tok, err := captureProvenance("ok\x00name.sql.gz").token()
		require.NoError(t, err)
		assert.Equal(t, "ok.name.sql.gz", tok)
	})
}

func TestUpload_TokenProvenance_DateAwareUpdateSkip(t *testing.T) {
	// Upload a raw dump carrying filename-token provenance dated 2026-09-20,
	// then drive Update against an upstream whose latest dump is SAME date:
	// the update must no-op without redownloading (Codex: raw uploads need
	// comparable identity for Update to skip correctly).
	h, dumpPath, srv := newUploadHandler(t)

	dumpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest" {
			http.Redirect(w, r, "/dumps/r18dotdev_dump_2026-09-20.sql.gz", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(gzBytes(t, uploadOneRowDump))
	}))
	defer dumpSrv.Close()
	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = dumpSrv.URL + "/latest"
	defer func() { r18devdump.LatestDumpURL = orig }()

	status, _, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
	require.Equal(t, http.StatusAccepted, status)
	awaitFixtureDone(t, h)

	store1, err := r18devdump.Open(dumpPath)
	require.NoError(t, err)
	stats1, err := store1.Stats(context.Background())
	require.NoError(t, err)
	require.NoError(t, store1.Close())

	resp, err := srv.client.Post(srv.srv.URL+"/api/v1/r18dev/dump/update", "application/json", nil)
	require.NoError(t, err)
	_ = resp.Body.Close()
	awaitFixtureDone(t, h)

	store2, err := r18devdump.Open(dumpPath)
	require.NoError(t, err)
	stats2, err := store2.Stats(context.Background())
	require.NoError(t, err)
	require.NoError(t, store2.Close())
	assert.Equal(t, stats1.ImportedAt, stats2.ImportedAt, "same-date dump must skip the update (no re-import)")
	assert.Equal(t, "r18dotdev_dump_2026-09-20.sql.gz", stats2.SourceURL, "token provenance preserved")
}

func TestUpload_TokenProvenance_NewerDateRedownloads(t *testing.T) {
	// Same token provenance, but upstream moved to a newer dated dump: Update
	// must download and install it (token ⇒ never URL-equal, date differs).
	h, dumpPath, srv := newUploadHandler(t)

	dumpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest" {
			http.Redirect(w, r, "/dumps/r18dotdev_dump_2026-09-21.sql.gz", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(gzBytes(t, uploadOneRowDump))
	}))
	defer dumpSrv.Close()
	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = dumpSrv.URL + "/latest"
	defer func() { r18devdump.LatestDumpURL = orig }()

	status, _, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
	require.Equal(t, http.StatusAccepted, status)
	awaitFixtureDone(t, h)

	resp, err := srv.client.Post(srv.srv.URL+"/api/v1/r18dev/dump/update", "application/json", nil)
	require.NoError(t, err)
	_ = resp.Body.Close()
	awaitFixtureDone(t, h)

	store, err := r18devdump.Open(dumpPath)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	stats, err := store.Stats(context.Background())
	require.NoError(t, err)
	assert.Contains(t, stats.SourceURL, "r18dotdev_dump_2026-09-21.sql.gz", "newer date must redownload and install")
	assert.Equal(t, "2026-09-21", stats.SourceDate)
}

func TestUploadMultipartSpoolCreateFailure(t *testing.T) {
	h, dumpPath := newTestHandler(t)
	t.Cleanup(h.rt.Shutdown)
	buildTestDump(t, dumpPath, "118ipx00535", "IPX-535")
	original, err := os.ReadFile(dumpPath)
	require.NoError(t, err)
	seedStatusError(h, kindImport)
	h.uploadMaxMemory = 1
	srv := newUploadTestServer(t, h)

	spoolRoot := t.TempDir()
	blockedDir := filepath.Join(spoolRoot, "not-a-directory")
	require.NoError(t, os.WriteFile(blockedDir, []byte("keep"), 0o600))
	// Each OS uses one of these environment variables for os.TempDir.
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, blockedDir)
	}
	status, body, _ := srv.doUpload(t, buildUploadBody(t, bytes.Repeat([]byte("x"), 4096), "synthetic.db"))
	t.Logf("multipart create failure: HTTP %d %s", status, body)
	require.Equal(t, http.StatusInternalServerError, status)
	require.Contains(t, body, "stage upload")
	assertMultipartReceiveFailureClean(t, h, dumpPath, original)
	entries, err := os.ReadDir(spoolRoot)
	require.NoError(t, err)
	require.Len(t, entries, 1, "failed multipart create must not leave temporary files")
	require.Equal(t, "not-a-directory", entries[0].Name())
}

func assertMultipartReceiveFailureClean(t *testing.T, h *dumpHandler, dumpPath string, original []byte) {
	t.Helper()
	lastErr, kind, running := handlerState(h)
	require.Equal(t, "previous failure", lastErr, "synchronous failure must preserve status")
	require.Equal(t, kindImport, kind)
	require.False(t, running)
	require.Nil(t, h.done, "synchronous failure must not start an upload job")
	require.True(t, h.rt.WaitBackgroundTasks(time.Second))
	after, err := os.ReadFile(dumpPath)
	require.NoError(t, err)
	require.Equal(t, original, after, "working dump must remain byte-for-byte unchanged")
	assertNoUploadStages(t, dumpPath)
	require.True(t, h.tryAcquireDumpOp(), "receive failure must release the operation guard")
	h.releaseDumpOp()
}

func TestUploadShutdownRejectsAdmission(t *testing.T) {
	h, path, srv := newUploadHandler(t)
	h.rt.Shutdown()
	status, body, _ := srv.doUpload(t, buildUploadBody(t, []byte("synthetic"), "dump.db"))
	require.Equal(t, http.StatusServiceUnavailable, status)
	require.Contains(t, body, "server is shutting down")
	require.Nil(t, h.done)
	require.False(t, h.running)
	require.NoFileExists(t, path+".upload")
	assertNoUploadStages(t, path)
}

func TestUploadShutdownInterruptsReceive(t *testing.T) {
	h, path, srv := newUploadHandler(t)
	h.stallTimeout = time.Hour
	reading := make(chan struct{})
	var readOnce sync.Once
	h.broadcastProgressFn = func(phase string, _, _ int64, _ string) {
		if phase == "downloading" {
			readOnce.Do(func() { close(reading) })
		}
	}
	conn, err := net.Dial("tcp", srv.srv.Listener.Addr().String())
	require.NoError(t, err)
	defer conn.Close()
	_, err = fmt.Fprintf(conn, "POST /api/v1/r18dev/dump/upload HTTP/1.1\r\nHost: localhost\r\nContent-Type: multipart/form-data; boundary=synthetic\r\nContent-Length: 10000\r\n\r\n--synthetic\r\n")
	require.NoError(t, err)
	select {
	case <-reading:
	case <-time.After(5 * time.Second):
		t.Fatal("receive did not start")
	}
	stopped := make(chan struct{})
	go func() { h.rt.Shutdown(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not join receive")
	}
	_, _, running := handlerState(h)
	require.False(t, running)
	require.NoFileExists(t, path+".upload")
	assertNoUploadStages(t, path)
	require.True(t, h.rt.WaitBackgroundTasks(time.Second))
}

func TestUploadShutdownJoinsJobAndRequestIsDetached(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(fmt.Sprint(shutdown), func(t *testing.T) {
			h, path, srv := newUploadHandler(t)
			started, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer func() { unblock(); h.rt.Shutdown() }()
			h.broadcastProgressFn = func(phase string, _, _ int64, _ string) {
				if phase == "importing" {
					close(started)
					<-release
				}
			}
			payload := buildUploadBody(t, gzBytes(t, uploadOneRowDump), "synthetic.sql.gz")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.srv.URL+"/api/v1/r18dev/dump/upload", bytes.NewReader(payload.body))
			require.NoError(t, err)
			req.Header.Set("Content-Type", payload.contentType)
			resp, err := srv.client.Do(req)
			require.NoError(t, err)
			require.Equal(t, http.StatusAccepted, resp.StatusCode)
			resp.Body.Close()
			<-started
			cancel()
			require.False(t, h.rt.WaitBackgroundTasks(time.Millisecond))
			stopped := make(chan struct{})
			if shutdown {
				go func() { h.rt.Shutdown(); close(stopped) }()
				require.Eventually(t, func() bool { return h.rt.ServerCtx().Err() != nil }, time.Second, time.Millisecond)
				select {
				case <-stopped:
					t.Fatal("shutdown returned before worker cleanup")
				default:
				}
			}
			unblock()
			if shutdown {
				awaitDone(t, h, 5*time.Second)
				select {
				case <-stopped:
				case <-time.After(5 * time.Second):
					t.Fatal("shutdown failed to join upload")
				}
				require.Contains(t, h.lastError, "context canceled")
				require.NoFileExists(t, path)
			} else {
				awaitFixtureDone(t, h)
				require.Empty(t, h.lastError)
				require.FileExists(t, path)
			}
			require.NoFileExists(t, path+".upload")
			assertNoUploadStages(t, path)
			for _, suffix := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
				_, err := os.Stat(path + suffix)
				require.True(t, os.IsNotExist(err))
			}
			require.True(t, h.rt.WaitBackgroundTasks(time.Second))
		})
	}
}

type stageReadFunc func([]byte) (int, error)

func (f stageReadFunc) Read(p []byte) (int, error) { return f(p) }

type stageWriteFunc func([]byte) (int, error)

func (f stageWriteFunc) Write(p []byte) (int, error) { return f(p) }

// These fast paths must never be used: they would bypass context checks.
type stageFastReader struct{ io.Reader }

func (stageFastReader) WriteTo(io.Writer) (int64, error) { panic("WriterTo bypassed cancellation") }

type stageFastWriter struct{ io.Writer }

func (stageFastWriter) ReadFrom(io.Reader) (int64, error) { panic("ReaderFrom bypassed cancellation") }

func TestUploadStageCooperativeCancellation(t *testing.T) {
	t.Run("success disables fast paths", func(t *testing.T) {
		var dst bytes.Buffer
		n, err := copyUploadStage(context.Background(), stageFastWriter{&dst}, stageFastReader{bytes.NewBufferString("tiny")})
		require.NoError(t, err)
		require.EqualValues(t, 4, n)
		require.Equal(t, "tiny", dst.String())
	})
	t.Run("already canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := copyUploadStage(ctx, io.Discard, stageReadFunc(func([]byte) (int, error) { t.Fatal("read after cancellation"); return 0, nil }))
		require.ErrorIs(t, err, context.Canceled)
	})
	t.Run("cancellation during read prevents write", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, err := copyUploadStage(ctx, stageWriteFunc(func([]byte) (int, error) { t.Fatal("write after cancellation"); return 0, nil }), stageReadFunc(func(p []byte) (int, error) { cancel(); return copy(p, "tiny"), io.EOF }))
		require.ErrorIs(t, err, context.Canceled)
	})
	t.Run("cancellation during write stops next read", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		reads := 0
		n, err := copyUploadStage(ctx, stageWriteFunc(func(p []byte) (int, error) { cancel(); return len(p), nil }), stageReadFunc(func(p []byte) (int, error) { reads++; return copy(p, "tiny"), nil }))
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, 1, reads)
		require.EqualValues(t, 4, n)
	})
	t.Run("final write cancellation is returned", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, err := copyUploadStage(ctx, stageWriteFunc(func(p []byte) (int, error) { cancel(); return len(p), nil }), stageReadFunc(func(p []byte) (int, error) { return copy(p, "tiny"), io.EOF }))
		require.ErrorIs(t, err, context.Canceled)
	})
	t.Run("storage errors preserved", func(t *testing.T) {
		fault := errors.New("synthetic staging write failure")
		_, err := copyUploadStage(context.Background(), stageWriteFunc(func([]byte) (int, error) { return 0, fault }), bytes.NewBufferString("tiny"))
		require.ErrorIs(t, err, fault)
	})
}

type stageShutdownFile struct {
	*bytes.Reader
	entered, release chan struct{}
	closed           bool
}

func (f *stageShutdownFile) Read(p []byte) (int, error) {
	close(f.entered)
	<-f.release
	return f.Reader.Read(p)
}

func (f *stageShutdownFile) Close() error { f.closed = true; return nil }

func TestUploadShutdownDuringStageCleansAndJoins(t *testing.T) {
	h, path, srv := newUploadHandler(t)
	src := &stageShutdownFile{Reader: bytes.NewReader([]byte("tiny")), entered: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	unblock := func() { once.Do(func() { close(src.release) }) }
	defer func() { unblock(); h.rt.Shutdown() }()
	h.openPartFn = func(*multipart.FileHeader) (multipart.File, error) { return src, nil }
	response := make(chan struct{})
	var status int
	var body string
	go func() {
		status, body, _ = srv.doUpload(t, buildUploadBody(t, []byte("tiny"), "synthetic.db"))
		close(response)
	}()
	select {
	case <-src.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("stage read not entered")
	}
	stopped := make(chan struct{})
	go func() { h.rt.Shutdown(); close(stopped) }()
	require.Eventually(t, func() bool { return h.rt.ServerCtx().Err() != nil }, time.Second, time.Millisecond)
	select {
	case <-stopped:
		t.Fatal("shutdown returned before synchronous staging I/O completed")
	default:
	}
	unblock()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not join staging cleanup")
	}
	select {
	case <-response:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not finish")
	}
	require.Equal(t, http.StatusInternalServerError, status)
	require.Contains(t, body, "stage upload: context canceled")
	require.True(t, src.closed)
	require.Nil(t, h.done, "canceled stage must not hand off a job")
	require.False(t, h.running)
	require.NoFileExists(t, path+".upload")
	assertNoUploadStages(t, path)
	require.NoFileExists(t, path)
	require.True(t, h.rt.WaitBackgroundTasks(time.Second))
}

// Writer where SetReadDeadline succeeds but SetWriteDeadline fails: covers the
// second fail-closed deadline-lift branch.
type writeDeadlineFailRecorder struct {
	*httptest.ResponseRecorder
}

func (w *writeDeadlineFailRecorder) SetReadDeadline(time.Time) error { return nil }

func (w *writeDeadlineFailRecorder) SetWriteDeadline(time.Time) error {
	return errors.New("unsupported")
}

func TestUpload_WriteDeadlineLiftUnsupported_500(t *testing.T) {
	h, _, _ := newTestHandlerWithHub(t)
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(&writeDeadlineFailRecorder{w})
	req := buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz")
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/upload", bytes.NewReader(req.body))
	c.Request.Header.Set("Content-Type", req.contentType)
	c.Request.ContentLength = req.contentLength
	h.startUpload(c)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	_, _, running := handlerState(h)
	assert.False(t, running)
}

// Parent path of the staged file is blocked by a regular file: MkdirAll
// must fail (can't mkdir over a file) and the response must be a staging 500.
func TestUpload_StagingMkdirBlockedByFile_500(t *testing.T) {
	h, _, _ := newTestHandlerWithHub(t)
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }
	blockerParent := t.TempDir()
	require.NoError(t, os.WriteFile(blockerParent+"/blocker", []byte("file"), 0o600))
	blocked := blockerParent + "/blocker/sub/r18dev_dump.db"
	cfg := &config.Config{}
	cfg.Metadata.R18DevDump.Path = blocked
	cfg.Metadata.R18DevDump.Enabled = true
	h.rt.SetConfig(cfg)
	srv := newUploadTestServer(t, h)

	status, body, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
	assert.Equal(t, http.StatusInternalServerError, status)
	assert.Contains(t, body, "stage upload")
	_, _, running := handlerState(h)
	assert.False(t, running)
}

// erroringFile is a multipart.File whose Copy/reads fail deterministically.
type erroringFile struct{}

func (erroringFile) Read([]byte) (int, error) { return 0, errors.New("spool read error") }

func (erroringFile) ReadAt([]byte, int64) (int, error) { return 0, errors.New("spool read error") }

func (erroringFile) Seek(int64, int) (int64, error) { return 0, nil }

func (erroringFile) Close() error { return nil }

// Gzip magic present but the stream itself is broken at the header.
func TestUpload_GzipHeaderBroken_Validation(t *testing.T) {
	h, _, srv := newUploadHandler(t)
	status, _, _ := srv.doUpload(t, buildUploadBody(t, []byte{0x1f, 0x8b, 0x00, 0x01, 0x02}, "broken.sql.gz"))
	require.Equal(t, http.StatusAccepted, status)
	awaitFixtureDone(t, h)
	lastErr, kind, _ := handlerState(h)
	assert.Equal(t, "validation", kind)
	assert.Contains(t, lastErr, "gzip")
}

// fsFault during import classifies as staging (direct job invocation).
type gzipThenFsFail struct {
	chunks [][]byte
	err    error
}

func (r *gzipThenFsFail) Read(p []byte) (int, error) {
	if len(r.chunks) == 0 {
		return 0, r.err
	}
	chunk := r.chunks[0]
	r.chunks = r.chunks[1:]
	return copy(p, chunk), nil
}

func TestRunRawDumpJob_FsFaultMidImport_Staging(t *testing.T) {
	h, dumpPath, _ := newTestHandlerWithHub(t)
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }

	// First two reads deliver a valid gzip header + partial deflate data, then
	// the filesystem faults mid-parse.
	full := gzBytes(t, uploadOneRowDump)
	fsFault := &atomic.Bool{}
	inner := &gzipThenFsFail{chunks: [][]byte{full[:len(full)/2]}, err: errors.New("disk read error")}
	br := bufio.NewReader(&fsTagReader{inner: inner, failed: fsFault})

	var kind, ferr string
	failErr := error(nil)
	succeeded := false
	kindP, errP := &kind, &failErr
	_ = ferr
	h.runRawDumpJob(context.Background(), br, dumpPath, provenanceCapture{raw: "r18dotdev_dump_2026-09-20.sql.gz"}, fsFault, kindP, errP, &succeeded)
	assert.False(t, succeeded)
	assert.Equal(t, "staging", kind)
	require.Error(t, failErr)
	assert.Contains(t, failErr.Error(), "staged file read failed")
	assert.True(t, fsFault.Load())
}

// completed-state deadline passthrough (third line of the deadline branch).
type lateDeadlineReader struct{ done bool }

func (r *lateDeadlineReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, fmt.Errorf("late: %w", os.ErrDeadlineExceeded)
	}
	r.done = true
	p[0] = 'x'
	return 1, nil
}

func (r *lateDeadlineReader) Close() error { return nil }

func TestReceiveWrapper_DeadlineAfterCompleted_Passthrough(t *testing.T) {
	w := newReceiveWrapper(&lateDeadlineReader{}, nil, nil)
	buf := make([]byte, 4)
	_, err := w.Read(buf)
	require.NoError(t, err)
	require.Equal(t, dispStaging, w.classify(nil)) // completed
	_, err = w.Read(buf)
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrReceiveTimeout)
	assert.NotErrorIs(t, err, ErrReceiveStalled)
	assert.ErrorContains(t, err, "late")
}

type deadlineErrReader struct{ n int }

func (r *deadlineErrReader) Read(p []byte) (int, error) {
	if r.n > 0 {
		r.n--
		p[0] = 'x'
		return 1, nil
	}
	return 0, fmt.Errorf("read: %w", os.ErrDeadlineExceeded)
}

func (r *deadlineErrReader) Close() error { return nil }

func TestReceiveWrapper_Read_DeadlineClassification(t *testing.T) {
	t.Run("fresh deadline error claims serverTimedOut", func(t *testing.T) {
		w := newReceiveWrapper(&deadlineErrReader{n: 1}, nil, nil)
		buf := make([]byte, 4)
		n, err := w.Read(buf)
		assert.Equal(t, 1, n)
		assert.NoError(t, err)
		_, err = w.Read(buf)
		assert.ErrorIs(t, err, ErrReceiveTimeout)
		assert.Equal(t, dispServerTimeout, w.classify(fmt.Errorf("parse: %w", err)))
	})

	t.Run("deadline error after watchdog claim is stall", func(t *testing.T) {
		w := newReceiveWrapper(&deadlineErrReader{n: 0}, nil, nil)
		w.onStall(func() {}) // watchdog claims first
		buf := make([]byte, 4)
		_, err := w.Read(buf)
		assert.ErrorIs(t, err, ErrReceiveStalled)
		assert.Equal(t, dispStalled, w.classify(fmt.Errorf("parse: %w", err)))
	})

	t.Run("deadline passthrough in completed state", func(t *testing.T) {
		w := newReceiveWrapper(&deadlineErrReader{n: 0}, nil, nil)
		require.Equal(t, dispStaging, w.classify(nil)) // completed
		_ = w
	})

	t.Run("Close delegates", func(t *testing.T) {
		w := newReceiveWrapper(&deadlineErrReader{n: 0}, nil, nil)
		assert.NoError(t, w.Close())
	})

	t.Run("classify unreachable default", func(t *testing.T) {
		w := newReceiveWrapper(io.NopCloser(strings.NewReader("x")), nil, nil)
		w.state.Store(99)
		assert.Equal(t, dispServerTimeout, w.classify(errors.New("x")))
	})

	t.Run("onBytes nil watchdog nil safe", func(t *testing.T) {
		w := newReceiveWrapper(&deadlineErrReader{n: 2}, nil, nil)
		buf := make([]byte, 8)
		n, err := w.Read(buf)
		assert.Equal(t, 1, n)
		assert.NoError(t, err)
	})
}

func TestRawFilenameParam_BrokenDisposition(t *testing.T) {
	hdr := textproto.MIMEHeader{}
	hdr.Set("Content-Disposition", "\x80\x81garbage")
	fh := &multipart.FileHeader{Header: hdr}
	assert.Equal(t, "", rawFilenameParam(fh))

	hdr2 := textproto.MIMEHeader{}
	hdr2.Set("Content-Disposition", `form-data; name="file"`) // no filename param
	fh2 := &multipart.FileHeader{Header: hdr2}
	assert.Equal(t, "", rawFilenameParam(fh2))

	hdr3 := textproto.MIMEHeader{}
	hdr3.Set("Content-Disposition", `form-data; name="file"; filename="ok.sql.gz"`)
	fh3 := &multipart.FileHeader{Header: hdr3}
	assert.Equal(t, "ok.sql.gz", rawFilenameParam(fh3))
}

func TestReceiveStallTimeout_Default(t *testing.T) {
	h := &dumpHandler{}
	assert.Equal(t, dumpStallTimeout, h.receiveStallTimeout())
	h2 := &dumpHandler{stallTimeout: time.Second}
	assert.Equal(t, time.Second, h2.receiveStallTimeout())
}

// Synthetic handler-level server-timeout 408: a deadline-capable writer whose
// body errors with os.ErrDeadlineExceeded before any watchdog exists.
type deadlineCapableRecorder struct {
	*httptest.ResponseRecorder
}

func (w *deadlineCapableRecorder) SetReadDeadline(time.Time) error { return nil }

func (w *deadlineCapableRecorder) SetWriteDeadline(time.Time) error { return nil }

func TestUpload_Handler408ServerTimeout(t *testing.T) {
	h, _, _ := newTestHandlerWithHub(t)
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(&deadlineCapableRecorder{w})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/upload", &deadlineErrReader{n: 1})
	req.Header.Set("Content-Type", "multipart/form-data; boundary=zzz")
	req.ContentLength = -1
	c.Request = req

	h.startUpload(c)
	assert.Equal(t, http.StatusRequestTimeout, w.Code)
	assert.Contains(t, w.Body.String(), ErrReceiveTimeout.Error())
	assert.Equal(t, "close", w.Header().Get("Connection"))
	_, _, running := handlerState(h)
	assert.False(t, running)
}

func TestUpload_OpenPartError_500(t *testing.T) {
	h, _, srv := newUploadHandler(t)
	h.openPartFn = func(*multipart.FileHeader) (multipart.File, error) {
		return nil, errors.New("spool vanished")
	}
	status, body, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
	assert.Equal(t, http.StatusInternalServerError, status)
	assert.Contains(t, body, "stage upload")
	_, _, running := handlerState(h)
	assert.False(t, running)
}

func TestUpload_OpenPartPanic_Recovered(t *testing.T) {
	h, _, srv := newUploadHandler(t)
	seedStatusError(h, "import")
	h.openPartFn = func(*multipart.FileHeader) (multipart.File, error) {
		panic("injected panic")
	}
	status, body, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
	assert.Equal(t, http.StatusInternalServerError, status)
	assert.Contains(t, body, "internal error during receive")
	lastErr, kind, running := handlerState(h)
	assert.Equal(t, "previous failure", lastErr, "panic path must not touch status")
	assert.Equal(t, "import", kind)
	assert.False(t, running, "guard released after panic")
	// Guard works again after the panic.
	h.openPartFn = nil
	status, _, _ = srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
	assert.Equal(t, http.StatusAccepted, status)
	awaitFixtureDone(t, h)
}

func TestRunUploadJob_StagedOpenFailure_Staging(t *testing.T) {
	h, dumpPath, _ := newTestHandlerWithHub(t)
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }
	h.mu.Lock()
	h.running = true
	h.done = make(chan struct{})
	done := h.done
	h.mu.Unlock()

	h.runUploadJob(context.Background(), dumpPath, dumpPath+".upload", provenanceCapture{}, done)
	lastErr, kind, running := handlerState(h)
	assert.Equal(t, "staging", kind)
	assert.Contains(t, lastErr, "staged")
	assert.False(t, running)
	_, err := os.Stat(dumpPath + ".upload")
	assert.True(t, os.IsNotExist(err))
}

type installTestCloser struct{ calls atomic.Int32 }

func (c *installTestCloser) Close() error { c.calls.Add(1); return nil }

// Hold the real reload mutex until validation/import has finished and the
// tracked upload worker owns dumpMu. Shutdown must cancel and join that worker
// without allowing a later lock release to install its staged dump.
func TestUploadInstallLockWaitServerLifecycle(t *testing.T) {
	for _, format := range []string{"sidecar", "raw"} {
		for _, outcome := range []string{"healthy", "request canceled", "server shutdown"} {
			t.Run(format+"/"+outcome, func(t *testing.T) {
				h, path := newTestHandler(t)
				require.NoError(t, os.WriteFile(path, validSidecarFixture(t, "synthetic-old"), 0o600))
				before, err := os.ReadFile(path)
				require.NoError(t, err)
				old := &installTestCloser{}
				h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(old)
				var reloads, completed atomic.Int32
				h.reloadFn = func(*config.Config, bool) error { reloads.Add(1); return nil }
				h.broadcastProgressFn = func(phase string, _, _ int64, _ string) {
					if phase == "done" {
						completed.Add(1)
					}
				}
				unlock := h.rt.LockReload()
				var once sync.Once
				release := func() { once.Do(unlock) }
				t.Cleanup(func() { release(); h.rt.Shutdown() })
				payload := buildUploadBody(t, validSidecarFixture(t, "synthetic-new"), "synthetic.db")
				if format == "raw" {
					payload = buildUploadBody(t, gzBytes(t, uploadOneRowDump), "synthetic.sql.gz")
				}
				requestCtx, cancelRequest := context.WithCancel(t.Context())
				defer cancelRequest()
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(&stagingDeadlineRecorder{rec})
				c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/upload", bytes.NewReader(payload.body)).WithContext(requestCtx)
				c.Request.Header.Set("Content-Type", payload.contentType)
				h.startUpload(c)
				require.Equal(t, http.StatusAccepted, rec.Code)
				awaitFixtureReady(t, h, "import/validation to reach the install lock", func() bool {
					if h.dumpMu.TryLock() {
						h.dumpMu.Unlock()
						return false
					}
					return true
				})
				require.False(t, h.rt.WaitBackgroundTasks(time.Millisecond))
				require.Zero(t, old.calls.Load(), "the old handle stays attached while waiting")
				shutdownDone := make(chan struct{})
				switch outcome {
				case "request canceled":
					cancelRequest()
					require.NoError(t, h.rt.ServerCtx().Err(), "accepted worker has server lifetime")
				case "server shutdown":
					go func() { h.rt.Shutdown(); close(shutdownDone) }()
					require.Eventually(t, func() bool { return h.rt.ServerCtx().Err() != nil }, time.Second, time.Millisecond)
					select {
					case <-shutdownDone:
						t.Fatal("shutdown returned before worker and staging cleanup")
					default:
					}
				}
				release()
				if outcome == "server shutdown" {
					awaitDone(t, h, 5*time.Second)
				} else {
					awaitFixtureDone(t, h)
				}
				require.True(t, h.rt.WaitBackgroundTasks(time.Second))
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				lastErr, kind, running := handlerState(h)
				require.False(t, running)
				if outcome == "server shutdown" {
					select {
					case <-shutdownDone:
					case <-time.After(5 * time.Second):
						t.Fatal("shutdown failed to join upload cleanup")
					}
					require.True(t, bytes.Equal(before, after), "cancelled install must preserve working dump bytes")
					require.Zero(t, old.calls.Load(), "cancelled install must preserve the attached handle")
					require.Zero(t, reloads.Load())
					require.Zero(t, completed.Load())
					require.Contains(t, lastErr, context.Canceled.Error())
					require.Equal(t, map[string]string{"sidecar": kindStaging, "raw": kindImport}[format], kind)
				} else {
					require.False(t, bytes.Equal(before, after), "healthy install must replace the working dump")
					require.EqualValues(t, 1, old.calls.Load())
					require.EqualValues(t, 1, reloads.Load())
					require.EqualValues(t, 1, completed.Load())
					require.Empty(t, lastErr)
					require.Empty(t, kind)
				}
				assertNoUploadStages(t, path)
				for _, suffix := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
					require.NoFileExists(t, path+suffix)
				}
				require.True(t, h.dumpMu.TryLock(), "install must release dumpMu")
				h.dumpMu.Unlock()
				require.NoError(t, h.rt.WithReloadLock(func() error { return nil }))
			})
		}
	}
}

// Cancellation before detaching the working handle must not suppress the
// existing restore-on-import-error or installed-but-reload-failed behavior.
func TestUploadInstallFailureRecovery(t *testing.T) {
	for _, outcome := range []string{"import failure", "reload failure", "rename failure"} {
		t.Run(outcome, func(t *testing.T) {
			h, path := newTestHandler(t)
			t.Cleanup(h.rt.Shutdown)
			require.NoError(t, os.WriteFile(path, validSidecarFixture(t, "synthetic-old"), 0o600))
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			old := &installTestCloser{}
			h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(old)
			var reloads atomic.Int32
			h.reloadFn = func(*config.Config, bool) error {
				reloads.Add(1)
				return errors.New("synthetic reload failure")
			}
			payload := buildUploadBody(t, gzBytes(t, uploadOneRowDump), "synthetic.sql.gz")
			wantKind := kindReload
			switch outcome {
			case "import failure":
				payload = buildUploadBody(t, gzBytes(t, "<html>invalid dump</html>"), "synthetic.sql.gz")
				wantKind = kindValidation
			case "rename failure":
				payload = buildUploadBody(t, validSidecarFixture(t, "synthetic-new"), "synthetic.db")
				h.renameFn = func(string, string) error { return errors.New("synthetic rename failure") }
				wantKind = kindStaging
			}
			rec := stageRequest(t, h, payload)
			require.Equal(t, http.StatusAccepted, rec.Code)
			awaitFixtureDone(t, h)
			require.True(t, h.rt.WaitBackgroundTasks(time.Second))
			lastErr, kind, running := handlerState(h)
			require.NotEmpty(t, lastErr)
			require.Equal(t, wantKind, kind)
			require.False(t, running)
			require.EqualValues(t, 1, reloads.Load())
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, outcome != "reload failure", bytes.Equal(before, after))
			if outcome == "import failure" {
				require.Zero(t, old.calls.Load())
			} else {
				require.EqualValues(t, 1, old.calls.Load())
			}
			assertNoUploadStages(t, path)
			for _, suffix := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
				require.NoFileExists(t, path+suffix)
			}
		})
	}
}

// In-process handler tests exercise staging without opening a listener.
type stagingDeadlineRecorder struct{ *httptest.ResponseRecorder }

func (*stagingDeadlineRecorder) SetReadDeadline(time.Time) error { return nil }

func (*stagingDeadlineRecorder) SetWriteDeadline(time.Time) error { return nil }

func stageRequest(t *testing.T, h *dumpHandler, payload uploadReq) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(&stagingDeadlineRecorder{rec})
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/upload", bytes.NewReader(payload.body))
	c.Request.Header.Set("Content-Type", payload.contentType)
	h.startUpload(c)
	return rec
}

func assertNoUploadStages(t *testing.T, dumpPath string) {
	t.Helper()
	stages, err := filepath.Glob(filepath.Join(filepath.Dir(dumpPath), ".r18dev-dump-upload-*"))
	require.NoError(t, err)
	require.Empty(t, stages, "request-owned upload stage must be removed")
}

func TestUploadStagePreservesExistingPaths(t *testing.T) {
	for _, occupant := range []string{"regular", "symlink", "hardlink", "directory"} {
		t.Run(occupant, func(t *testing.T) {
			h, path := newTestHandler(t)
			t.Cleanup(h.rt.Shutdown)
			buildTestDump(t, path, "118ipx00535", "IPX-535")
			original, err := os.ReadFile(path)
			require.NoError(t, err)
			legacy := path + ".upload"
			want := []byte("unowned pre-existing stage")
			switch occupant {
			case "regular":
				require.NoError(t, os.WriteFile(legacy, want, 0o600))
			case "symlink":
				if err := os.Symlink(path, legacy); err != nil {
					if runtime.GOOS == "windows" {
						t.Skipf("Windows symlink privilege unavailable: %v", err)
					}
					require.NoError(t, err)
				}
				want = original
			case "hardlink":
				require.NoError(t, os.Link(path, legacy))
				want = original
			case "directory":
				require.NoError(t, os.Mkdir(legacy, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(legacy, "keep"), want, 0o600))
			}
			rec := stageRequest(t, h, buildUploadBody(t, []byte("synthetic invalid upload"), "junk.db"))
			require.Equal(t, http.StatusAccepted, rec.Code)
			awaitFixtureDone(t, h)
			lastErr, kind, running := handlerState(h)
			require.NotEmpty(t, lastErr)
			require.Equal(t, kindValidation, kind)
			require.False(t, running)
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, original, after, "invalid upload must preserve the working dump")
			keep := legacy
			if occupant == "directory" {
				keep = filepath.Join(legacy, "keep")
			}
			after, err = os.ReadFile(keep)
			require.NoError(t, err)
			require.Equal(t, want, after, "unowned legacy stage must remain untouched")
			assertNoUploadStages(t, path)
		})
	}
}

func TestUploadStagePreflightPreservesExistingPath(t *testing.T) {
	h, path := newTestHandler(t)
	t.Cleanup(h.rt.Shutdown)
	legacy := path + ".upload"
	want := []byte("unowned stage")
	require.NoError(t, os.WriteFile(legacy, want, 0o600))
	h.uploadMaxBytes = 1
	rec := stageRequest(t, h, buildUploadBody(t, []byte("oversized"), "junk.db"))
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	got, err := os.ReadFile(legacy)
	require.NoError(t, err)
	require.Equal(t, want, got)
	assertNoUploadStages(t, path)
}

func TestUploadOwnedStageCleanup(t *testing.T) {
	for _, outcome := range []string{"raw success", "sidecar success", "rename failure", "copy failure", "mkdir failure", "create failure"} {
		t.Run(outcome, func(t *testing.T) {
			h, path := newTestHandler(t)
			t.Cleanup(h.rt.Shutdown)
			h.reloadFn = func(*config.Config, bool) error { return nil }
			payload := buildUploadBody(t, gzBytes(t, uploadOneRowDump), "synthetic.sql.gz")
			switch outcome {
			case "sidecar success", "rename failure":
				payload = buildUploadBody(t, validSidecarFixture(t, "synthetic"), "synthetic.db")
				if outcome == "rename failure" {
					h.renameFn = func(string, string) error { return errors.New("synthetic rename failure") }
				}
			case "copy failure":
				h.openPartFn = func(*multipart.FileHeader) (multipart.File, error) { return erroringFile{}, nil }
			case "mkdir failure":
				blocker := filepath.Join(t.TempDir(), "blocker")
				require.NoError(t, os.WriteFile(blocker, []byte("keep"), 0o600))
				path = filepath.Join(blocker, "dump.db")
				cfg := &config.Config{}
				cfg.Metadata.R18DevDump.Path = path
				h.rt.SetConfig(cfg)
			case "create failure":
				if runtime.GOOS == "windows" || os.Geteuid() == 0 {
					t.Skip("requires POSIX directory permission enforcement")
				}
				require.NoError(t, os.Chmod(filepath.Dir(path), 0o500))
				t.Cleanup(func() { _ = os.Chmod(filepath.Dir(path), 0o700) })
			}
			rec := stageRequest(t, h, payload)
			if outcome == "copy failure" || outcome == "mkdir failure" || outcome == "create failure" {
				require.Equal(t, http.StatusInternalServerError, rec.Code)
				require.Nil(t, h.done)
			} else {
				require.Equal(t, http.StatusAccepted, rec.Code)
				awaitFixtureDone(t, h)
				lastErr, kind, _ := handlerState(h)
				if outcome == "rename failure" {
					require.NotEmpty(t, lastErr)
					require.Equal(t, kindStaging, kind)
				} else {
					require.Empty(t, lastErr)
					require.FileExists(t, path)
				}
			}
			assertNoUploadStages(t, path)
			require.True(t, h.rt.WaitBackgroundTasks(time.Second))
		})
	}
}

func TestUploadOwnedStageShutdownCleanup(t *testing.T) {
	h, path := newTestHandler(t)
	src := &stageShutdownFile{Reader: bytes.NewReader([]byte("synthetic")), entered: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	unblock := func() { once.Do(func() { close(src.release) }) }
	t.Cleanup(func() { unblock(); h.rt.Shutdown() })
	h.openPartFn = func(*multipart.FileHeader) (multipart.File, error) { return src, nil }
	response := make(chan *httptest.ResponseRecorder, 1)
	payload := buildUploadBody(t, []byte("synthetic"), "synthetic.db")
	go func() { response <- stageRequest(t, h, payload) }()
	select {
	case <-src.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("stage read did not start")
	}
	stages, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".r18dev-dump-upload-*"))
	require.NoError(t, err)
	require.Len(t, stages, 1)
	if runtime.GOOS != "windows" {
		info, err := os.Stat(stages[0])
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
	stopped := make(chan struct{})
	go func() { h.rt.Shutdown(); close(stopped) }()
	require.Eventually(t, func() bool { return h.rt.ServerCtx().Err() != nil }, time.Second, time.Millisecond)
	select {
	case <-stopped:
		t.Fatal("shutdown returned before staging I/O finished")
	default:
	}
	unblock()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not join staging cleanup")
	}
	select {
	case rec := <-response:
		require.Equal(t, http.StatusInternalServerError, rec.Code)
		require.Contains(t, rec.Body.String(), "stage upload: context canceled")
	case <-time.After(5 * time.Second):
		t.Fatal("receive handler did not finish")
	}
	require.True(t, src.closed)
	require.Nil(t, h.done)
	require.False(t, h.running)
	require.NoFileExists(t, path)
	assertNoUploadStages(t, path)
}
