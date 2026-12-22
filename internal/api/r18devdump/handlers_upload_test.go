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

func newUploadRouter(h *dumpHandler) *gin.Engine {
	r := gin.New()
	r.POST("/api/v1/r18dev/dump/upload", h.startUpload)
	r.POST("/api/v1/r18dev/dump/update", h.startUpdate)
	r.POST("/api/v1/r18dev/dump/download", h.startDownload)
	r.DELETE("/api/v1/r18dev/dump", h.clearDump)
	return r
}

func newUploadTestServer(t *testing.T, h *dumpHandler) *uploadTestServer {
	t.Helper()
	srv := httptest.NewServer(newUploadRouter(h))
	t.Cleanup(func() { h.rt.Shutdown(); srv.Close(); shutdownTestHandler(h) })
	return &uploadTestServer{srv: srv, client: srv.Client()}
}

func newUploadTestServerH2(t *testing.T, h *dumpHandler) *uploadTestServer {
	t.Helper()
	srv := httptest.NewUnstartedServer(newUploadRouter(h))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(func() { h.rt.Shutdown(); srv.Close(); shutdownTestHandler(h) })
	return &uploadTestServer{srv: srv, client: srv.Client()}
}

func newUploadHandler(t *testing.T) (*dumpHandler, string, *uploadTestServer) {
	t.Helper()
	h, p, _ := newTestHandlerWithHub(t)
	h.reloadFn = func(*config.Config, bool) error { return nil }
	return h, p, newUploadTestServer(t, h)
}

func (s *uploadTestServer) doUpload(t *testing.T, r uploadReq) (int, string, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, s.srv.URL+"/api/v1/r18dev/dump/upload", bytes.NewReader(r.body))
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
	src := filepath.Join(t.TempDir(), "sidecar.db")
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
	require.NotNil(t, done)
	if err := waitDumpDone(done, d); err != nil {
		t.Fatalf("operation did not finish in %s\n%s", d, dumpTimeoutDiagnostics(h))
	}
}

func handlerState(h *dumpHandler) (string, string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastError, h.lastErrorKind, h.running
}

func seedStatusError(h *dumpHandler, kind string) {
	h.mu.Lock()
	h.lastError, h.lastErrorKind = "previous failure", kind
	h.mu.Unlock()
}

type stagingDeadlineRecorder struct{ *httptest.ResponseRecorder }

func (*stagingDeadlineRecorder) SetReadDeadline(time.Time) error  { return nil }
func (*stagingDeadlineRecorder) SetWriteDeadline(time.Time) error { return nil }

type writeDeadlineFailRecorder struct{ *httptest.ResponseRecorder }

func (*writeDeadlineFailRecorder) SetReadDeadline(time.Time) error  { return nil }
func (*writeDeadlineFailRecorder) SetWriteDeadline(time.Time) error { return errors.New("unsupported") }

func stageRequest(t *testing.T, h *dumpHandler, pl uploadReq) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(&stagingDeadlineRecorder{rec})
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/upload", bytes.NewReader(pl.body))
	c.Request.Header.Set("Content-Type", pl.contentType)
	h.startUpload(c)
	return rec
}

func assertNoUploadStages(t *testing.T, dumpPath string) {
	t.Helper()
	stages, err := filepath.Glob(filepath.Join(filepath.Dir(dumpPath), ".r18dev-dump-upload-*"))
	require.NoError(t, err)
	require.Empty(t, stages)
}

type stageReadFunc func([]byte) (int, error)

func (f stageReadFunc) Read(p []byte) (int, error) { return f(p) }

type stageWriteFunc func([]byte) (int, error)

func (f stageWriteFunc) Write(p []byte) (int, error) { return f(p) }

type stageFastReader struct{ io.Reader }

func (stageFastReader) WriteTo(io.Writer) (int64, error) { panic("WriterTo bypassed cancellation") }

type stageFastWriter struct{ io.Writer }

func (stageFastWriter) ReadFrom(io.Reader) (int64, error) { panic("ReaderFrom bypassed cancellation") }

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

type erroringFile struct{}

func (erroringFile) Read([]byte) (int, error)          { return 0, errors.New("spool read error") }
func (erroringFile) ReadAt([]byte, int64) (int, error) { return 0, errors.New("spool read error") }
func (erroringFile) Seek(int64, int) (int64, error)    { return 0, nil }
func (erroringFile) Close() error                      { return nil }

type gzipThenFsFail struct {
	chunks [][]byte
	err    error
}

func (r *gzipThenFsFail) Read(p []byte) (int, error) {
	if len(r.chunks) == 0 {
		return 0, r.err
	}
	c := r.chunks[0]
	r.chunks = r.chunks[1:]
	return copy(p, c), nil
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
func (*deadlineErrReader) Close() error { return nil }

type lateDeadlineReader struct{ done bool }

func (r *lateDeadlineReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, fmt.Errorf("late: %w", os.ErrDeadlineExceeded)
	}
	r.done = true
	p[0] = 'x'
	return 1, nil
}
func (*lateDeadlineReader) Close() error { return nil }

type installTestCloser struct{ calls atomic.Int32 }

func (c *installTestCloser) Close() error { c.calls.Add(1); return nil }

func TestUploadCoreAndValidationFlows(t *testing.T) {
	t.Run("h2 happy path", func(t *testing.T) {
		h, p, _ := newTestHandlerWithHub(t)
		h.reloadFn = func(*config.Config, bool) error { return nil }
		srv := newUploadTestServerH2(t, h)
		code, body, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
		require.Equal(t, 202, code, body)
		awaitFixtureDone(t, h)
		le, k, _ := handlerState(h)
		assert.Empty(t, le)
		assert.Empty(t, k)
		st, err := r18devdump.Open(p)
		require.NoError(t, err)
		defer func() { _ = st.Close() }()
		_, err = st.Stats(context.Background())
		require.NoError(t, err)
	})
	t.Run("envelope failures", func(t *testing.T) {
		mk := func(fn func(*multipart.Writer)) uploadReq {
			var buf bytes.Buffer
			mw := multipart.NewWriter(&buf)
			fn(mw)
			_ = mw.Close()
			return uploadReq{body: buf.Bytes(), contentType: mw.FormDataContentType(), contentLength: int64(buf.Len())}
		}
		for _, tc := range []struct {
			name string
			req  func() uploadReq
		}{
			{"no file", func() uploadReq { return mk(func(mw *multipart.Writer) { _ = mw.WriteField("other", "x") }) }},
			{"two files", func() uploadReq {
				return mk(func(mw *multipart.Writer) {
					for _, n := range []string{"a.gz", "b.gz"} {
						pw, _ := mw.CreateFormFile("file", n)
						_, _ = pw.Write([]byte("data"))
					}
				})
			}},
			{"empty file", func() uploadReq {
				return mk(func(mw *multipart.Writer) { pw, _ := mw.CreateFormFile("file", "e.gz"); _, _ = pw.Write(nil) })
			}},
			{"wrong field", func() uploadReq {
				return mk(func(mw *multipart.Writer) {
					pw, _ := mw.CreateFormFile("notfile", "d.gz")
					_, _ = pw.Write([]byte("data"))
				})
			}},
			{"bad boundary", func() uploadReq {
				r := mk(func(mw *multipart.Writer) {
					pw, _ := mw.CreateFormFile("file", "x.gz")
					_, _ = pw.Write([]byte("data"))
				})
				r.contentType = strings.Replace(r.contentType, "boundary=", "boundary=broken-", 1)
				return r
			}},
			{"no filename", func() uploadReq {
				return mk(func(mw *multipart.Writer) {
					hdr := textproto.MIMEHeader{}
					hdr.Set("Content-Disposition", `form-data; name="file"`)
					hdr.Set("Content-Type", "application/octet-stream")
					pw, _ := mw.CreatePart(hdr)
					_, _ = pw.Write([]byte("data"))
				})
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, p, srv := newUploadHandler(t)
				seedStatusError(h, "import")
				code, _, _ := srv.doUpload(t, tc.req())
				assert.Equal(t, 400, code)
				le, k, run := handlerState(h)
				assert.Equal(t, "previous failure", le)
				assert.Equal(t, "import", k)
				assert.False(t, run)
				assert.NoFileExists(t, p+".upload")
			})
		}
	})
	t.Run("chunked overflow and missing parent dir", func(t *testing.T) {
		h, _, srv := newUploadHandler(t)
		h.uploadMaxBytes = 100
		req := buildUploadBody(t, bytes.Repeat([]byte("x"), 5000), "big.gz")
		req.contentLength = -1
		code, _, _ := srv.doUpload(t, req)
		assert.Equal(t, 413, code)
		_, _, run := handlerState(h)
		assert.False(t, run)

		h2, _, _ := newTestHandlerWithHub(t)
		h2.reloadFn = func(*config.Config, bool) error { return nil }
		nested := filepath.Join(t.TempDir(), "data", "r18dev", "r18dev_dump.db")
		cfg := &config.Config{}
		cfg.Metadata.R18DevDump.Path, cfg.Metadata.R18DevDump.Enabled = nested, true
		h2.rt.SetConfig(cfg)
		code, body, _ := newUploadTestServer(t, h2).doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
		require.Equal(t, 202, code, body)
		awaitFixtureDone(t, h2)
		assert.FileExists(t, nested)
	})
	t.Run("payload validation matrix", func(t *testing.T) {
		for _, tc := range []struct {
			name, fn, wantKind, wantSub, wantURL, wantDate string
			data                                           func(*testing.T) []byte
		}{
			{"invalid sidecar", "dump.db", "validation", "", "", "", func(t *testing.T) []byte {
				b := validSidecarFixture(t, "https://example/x.sql.gz")
				return b[:len(b)/2]
			}},
			{"url filename", "https://x/dumps/r18dotdev_dump_2026-09-20.sql.gz", "validation", "URL", "", "", func(t *testing.T) []byte { return gzBytes(t, uploadOneRowDump) }},
			{"traversal basename", `..\evil_r18dotdev_dump_2026-09-20.sql.gz`, "", "", "evil_r18dotdev_dump_2026-09-20.sql.gz", "2026-09-20", func(t *testing.T) []byte { return gzBytes(t, uploadOneRowDump) }},
			{"malformed date", "r18dotdev_dump_2026-13-99.sql.gz", "", "", "r18dotdev_dump_2026-13-99.sql.gz", "", func(t *testing.T) []byte { return gzBytes(t, uploadOneRowDump) }},
			{"broken gzip", "broken.sql.gz", "validation", "gzip", "", "", func(*testing.T) []byte { return []byte{0x1f, 0x8b, 0x00, 0x01, 0x02} }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, p, srv := newUploadHandler(t)
				if tc.name == "invalid sidecar" {
					buildTestDump(t, p, "118ipx00535", "IPX-535")
				}
				code, _, _ := srv.doUpload(t, buildUploadBody(t, tc.data(t), tc.fn))
				require.Equal(t, 202, code)
				awaitFixtureDone(t, h)
				le, k, _ := handlerState(h)
				assert.Equal(t, tc.wantKind, k)
				if tc.wantSub != "" {
					assert.Contains(t, le, tc.wantSub)
				}
				if tc.wantKind == "" {
					st, err := r18devdump.Open(p)
					require.NoError(t, err)
					defer func() { _ = st.Close() }()
					stats, err := st.Stats(context.Background())
					require.NoError(t, err)
					assert.Equal(t, tc.wantURL, stats.SourceURL)
					assert.Equal(t, tc.wantDate, stats.SourceDate)
				} else if tc.name == "invalid sidecar" {
					assert.FileExists(t, p)
				}
			})
		}
		h, p, srv := newUploadHandler(t)
		h.reloadFn = func(*config.Config, bool) error { return errors.New("reload fail") }
		code, _, _ := srv.doUpload(t, buildUploadBody(t, validSidecarFixture(t, "https://example/new.sql.gz"), "new.db"))
		require.Equal(t, 202, code)
		awaitFixtureDone(t, h)
		le, k, _ := handlerState(h)
		assert.Equal(t, "reload", k)
		assert.Contains(t, le, "reload")
		assert.FileExists(t, p)
	})
	t.Run("duplicate service tuple preserves working dump", func(t *testing.T) {
		for _, tc := range []struct{ name, block string }{
			{"digital", "COPY public.derived_video (content_id, dvd_id, service_code) FROM stdin;\n118ipx00001\tOTHER-001\tdigital\n\\.\n"},
			{"null legacy", "COPY public.derived_video (content_id, dvd_id, service_code) FROM stdin;\nlegacy00001\tLEGACY-001\t\\N\nlegacy00001\tOTHER-001\t\\N\n\\.\n"},
			{"omitted legacy", "COPY public.derived_video (content_id, dvd_id) FROM stdin;\nlegacy00001\tLEGACY-001\nlegacy00001\tOTHER-001\n\\.\n"},
			{"empty service", "COPY public.derived_video (content_id, dvd_id, service_code) FROM stdin;\nlegacy00001\tLEGACY-001\t\nlegacy00001\tOTHER-001\t\n\\.\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, p, srv := newUploadHandler(t)
				buildTestDump(t, p, "old00001", "OLD-001")
				before, err := os.ReadFile(p)
				require.NoError(t, err)
				old, err := r18devdump.Open(p)
				require.NoError(t, err)
				t.Cleanup(func() { _ = old.Close() })
				h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(old)
				var completed atomic.Int32
				h.broadcastProgressFn = func(ph string, _, _ int64, _ string) {
					if ph == "done" {
						completed.Add(1)
					}
				}
				code, body, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, serviceVariantAPIDump()+tc.block), "invalid.sql.gz"))
				require.Equal(t, 202, code, body)
				awaitFixtureDone(t, h)
				s := readDumpStatus(t, h)
				assert.Equal(t, kindValidation, s.LastErrorKind)
				assert.Contains(t, s.LastError, r18devdump.ErrDumpInvalid.Error())
				assert.Zero(t, completed.Load())
				after, err := os.ReadFile(p)
				require.NoError(t, err)
				assert.Equal(t, before, after)
				assert.Same(t, old, h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(old))
				assertNoUploadStages(t, p)
			})
		}
	})
}

func TestUploadDeadlinesStallsAndGuards(t *testing.T) {
	t.Run("inbound stall h1 and h2", func(t *testing.T) {
		for _, h2 := range []bool{false, true} {
			t.Run(fmt.Sprint("h2=", h2), func(t *testing.T) {
				h, _, _ := newTestHandlerWithHub(t)
				h.reloadFn = func(*config.Config, bool) error { return nil }
				h.stallTimeout = 100 * time.Millisecond
				seedStatusError(h, "import")
				var srv *uploadTestServer
				if h2 {
					srv = newUploadTestServerH2(t, h)
				} else {
					srv = newUploadTestServer(t, h)
				}
				var buf bytes.Buffer
				mw := multipart.NewWriter(&buf)
				hdr := textproto.MIMEHeader{}
				hdr.Set("Content-Disposition", `form-data; name="file"; filename="slow.gz"`)
				hdr.Set("Content-Type", "application/octet-stream")
				pw, err := mw.CreatePart(hdr)
				require.NoError(t, err)
				_, _ = pw.Write([]byte("partial"))
				pr, pipeW := io.Pipe()
				req, err := http.NewRequest(http.MethodPost, srv.srv.URL+"/api/v1/r18dev/dump/upload", pr)
				require.NoError(t, err)
				req.Header.Set("Content-Type", mw.FormDataContentType())
				req.ContentLength = -1
				if !h2 {
					req.TransferEncoding = []string{"chunked"}
				}
				go func() {
					_, _ = pipeW.Write(buf.Bytes())
					time.Sleep(400 * time.Millisecond)
					_, _ = pipeW.Write([]byte("more"))
					_ = pipeW.Close()
				}()
				resp, err := srv.client.Do(req)
				require.NoError(t, err)
				b, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				assert.Equal(t, 408, resp.StatusCode)
				assert.Contains(t, string(b), ErrReceiveStalled.Error())
				if !h2 {
					assert.True(t, resp.Close)
					le, k, run := handlerState(h)
					assert.Equal(t, "previous failure", le)
					assert.Equal(t, "import", k)
					assert.False(t, run)
					code, _, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
					require.Equal(t, 202, code)
					awaitFixtureDone(t, h)
					le, k, _ = handlerState(h)
					assert.Empty(t, le)
					assert.Empty(t, k)
				}
			})
		}
	})
	t.Run("desktop deadline lift lets slow body succeed", func(t *testing.T) {
		h, p, _ := newTestHandlerWithHub(t)
		h.reloadFn = func(*config.Config, bool) error { return nil }
		r := gin.New()
		r.POST("/api/v1/r18dev/dump/upload", h.startUpload)
		srv := &http.Server{Handler: r, ReadTimeout: 300 * time.Millisecond, WriteTimeout: 300 * time.Millisecond}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		go func() { _ = srv.Serve(ln) }()
		t.Cleanup(func() { _ = srv.Close() })
		data := buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz")
		pr, pw := io.Pipe()
		req, err := http.NewRequest("POST", "http://"+ln.Addr().String()+"/api/v1/r18dev/dump/upload", pr)
		require.NoError(t, err)
		req.Header.Set("Content-Type", data.contentType)
		req.ContentLength = -1
		req.TransferEncoding = []string{"chunked"}
		go func() {
			chunk := len(data.body) / 10
			for i := 0; i < len(data.body); i += chunk {
				end := min(i+chunk, len(data.body))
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
		assert.Equal(t, 202, resp.StatusCode)
		awaitFixtureDone(t, h)
		assert.FileExists(t, p)
	})
	t.Run("clear and upload mutual exclusion", func(t *testing.T) {
		h, p, srv := newUploadHandler(t)
		buildTestDump(t, p, "118ipx00535", "IPX-535")
		rel, ent := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(rel) })
		defer unblock()
		var once sync.Once
		h.reloadFn = func(*config.Config, bool) error { once.Do(func() { close(ent) }); <-rel; return nil }
		done := make(chan *http.Response, 1)
		go func() { done <- srv.doClear(t) }()
		<-ent
		code, _, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
		assert.Equal(t, 409, code)
		unblock()
		resp := <-done
		_ = resp.Body.Close()
		assert.Equal(t, 200, resp.StatusCode)

		rel2 := make(chan struct{})
		unblock2 := sync.OnceFunc(func() { close(rel2) })
		defer unblock2()
		h.reloadFn = func(*config.Config, bool) error { <-rel2; return nil }
		code, _, _ = srv.doUpload(t, buildUploadBody(t, validSidecarFixture(t, "https://example/x.sql.gz"), "new.db"))
		require.Equal(t, 202, code)
		require.Eventually(t, func() bool { _, _, run := handlerState(h); return run }, 2*time.Second, 10*time.Millisecond)
		cr := srv.doClear(t)
		_ = cr.Body.Close()
		assert.Equal(t, 409, cr.StatusCode)
		unblock2()
		awaitFixtureDone(t, h)
	})
	t.Run("deadline writers and server timeout 408", func(t *testing.T) {
		h, _, _ := newTestHandlerWithHub(t)
		h.reloadFn = func(*config.Config, bool) error { return nil }
		seedStatusError(h, "import")
		req := buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz")
		for _, rec := range []struct {
			name string
			rw   gin.ResponseWriter
		}{{"unsupported", nil}, {"write lift fail", nil}} {
			w := httptest.NewRecorder()
			var c *gin.Context
			if rec.name == "unsupported" {
				c, _ = gin.CreateTestContext(w)
			} else {
				c, _ = gin.CreateTestContext(&writeDeadlineFailRecorder{w})
			}
			c.Request = httptest.NewRequest("POST", "/api/v1/r18dev/dump/upload", bytes.NewReader(req.body))
			c.Request.Header.Set("Content-Type", req.contentType)
			c.Request.ContentLength = req.contentLength
			h.startUpload(c)
			assert.Equal(t, 500, w.Code)
			_, _, run := handlerState(h)
			assert.False(t, run)
		}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(&stagingDeadlineRecorder{w})
		c.Request = httptest.NewRequest("POST", "/api/v1/r18dev/dump/upload", &deadlineErrReader{n: 1})
		c.Request.Header.Set("Content-Type", "multipart/form-data; boundary=zzz")
		c.Request.ContentLength = -1
		h.startUpload(c)
		assert.Equal(t, 408, w.Code)
		assert.Equal(t, "close", w.Header().Get("Connection"))
		assert.Contains(t, w.Body.String(), ErrReceiveTimeout.Error())
	})
	t.Run("openPart error panic and staged open failure", func(t *testing.T) {
		h, p, srv := newUploadHandler(t)
		seedStatusError(h, "import")
		h.openPartFn = func(*multipart.FileHeader) (multipart.File, error) { return nil, errors.New("spool vanished") }
		code, body, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "a.sql.gz"))
		assert.Equal(t, 500, code)
		assert.Contains(t, body, "stage upload")
		h.openPartFn = func(*multipart.FileHeader) (multipart.File, error) { panic("boom") }
		code, body, _ = srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "a.sql.gz"))
		assert.Equal(t, 500, code)
		assert.Contains(t, body, "internal error during receive")
		le, k, run := handlerState(h)
		assert.Equal(t, "previous failure", le)
		assert.Equal(t, "import", k)
		assert.False(t, run)
		h.openPartFn = nil
		code, _, _ = srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "a.sql.gz"))
		assert.Equal(t, 202, code)
		awaitFixtureDone(t, h)

		h2, p2, _ := newTestHandlerWithHub(t)
		h2.reloadFn = func(*config.Config, bool) error { return nil }
		h2.mu.Lock()
		h2.running, h2.done = true, make(chan struct{})
		done := h2.done
		h2.mu.Unlock()
		h2.runUploadJob(context.Background(), p2, p2+".upload", provenanceCapture{}, done)
		le, k, run = handlerState(h2)
		assert.Equal(t, "staging", k)
		assert.Contains(t, le, "staged")
		assert.False(t, run)
		_ = p
	})
}

func TestProvenanceTokenAndDateAwareUpdate(t *testing.T) {
	for _, tc := range []struct {
		raw, want string
		err       bool
	}{
		{"r18dotdev_dump_2026-09-20.sql.gz", "r18dotdev_dump_2026-09-20.sql.gz", false},
		{`..\evil.sql.gz`, "evil.sql.gz", false}, {"/abs/path.sql.gz", "path.sql.gz", false},
		{"https://x/dumps/y.sql.gz", "", true}, {`\\`, "", true}, {"..", "", true}, {"/", "", true}, {"", "", true},
		{"データ.sql.gz", "データ.sql.gz", false}, {strings.Repeat("a", 300), "", true}, {"ok\x00name.sql.gz", "ok.name.sql.gz", false},
	} {
		got, err := captureProvenance(tc.raw).token()
		if tc.err {
			assert.Error(t, err)
		} else {
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		}
	}
	for _, targetDate := range []string{"2026-09-20", "2026-09-21"} {
		t.Run("update/"+targetDate, func(t *testing.T) {
			h, p, srv := newUploadHandler(t)
			ds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/latest" {
					http.Redirect(w, r, "/dumps/r18dotdev_dump_"+targetDate+".sql.gz", http.StatusFound)
					return
				}
				w.Header().Set("Content-Type", "application/gzip")
				_, _ = w.Write(gzBytes(t, uploadOneRowDump))
			}))
			defer ds.Close()
			setLatestURL(t, ds.URL+"/latest")
			code, _, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
			require.Equal(t, 202, code)
			awaitFixtureDone(t, h)
			s1, err := r18devdump.Open(p)
			require.NoError(t, err)
			st1, err := s1.Stats(context.Background())
			require.NoError(t, err)
			require.NoError(t, s1.Close())
			resp, err := srv.client.Post(srv.srv.URL+"/api/v1/r18dev/dump/update", "application/json", nil)
			require.NoError(t, err)
			_ = resp.Body.Close()
			awaitFixtureDone(t, h)
			s2, err := r18devdump.Open(p)
			require.NoError(t, err)
			defer func() { _ = s2.Close() }()
			st2, err := s2.Stats(context.Background())
			require.NoError(t, err)
			if targetDate == "2026-09-20" {
				assert.Equal(t, st1.ImportedAt, st2.ImportedAt)
				assert.Equal(t, "r18dotdev_dump_2026-09-20.sql.gz", st2.SourceURL)
			} else {
				assert.Contains(t, st2.SourceURL, "r18dotdev_dump_2026-09-21.sql.gz")
				assert.Equal(t, "2026-09-21", st2.SourceDate)
			}
		})
	}
}

func TestUploadStageReceiveHelpersAndFsFault(t *testing.T) {
	t.Run("multipart spool create failure and mkdir blocked", func(t *testing.T) {
		h, p := newTestHandler(t)
		t.Cleanup(h.rt.Shutdown)
		buildTestDump(t, p, "118ipx00535", "IPX-535")
		orig, err := os.ReadFile(p)
		require.NoError(t, err)
		seedStatusError(h, kindImport)
		h.uploadMaxMemory = 1
		srv := newUploadTestServer(t, h)
		root := t.TempDir()
		blocked := filepath.Join(root, "not-a-directory")
		require.NoError(t, os.WriteFile(blocked, []byte("keep"), 0o600))
		for _, k := range []string{"TMPDIR", "TMP", "TEMP"} {
			t.Setenv(k, blocked)
		}
		code, body, _ := srv.doUpload(t, buildUploadBody(t, bytes.Repeat([]byte("x"), 4096), "synthetic.db"))
		require.Equal(t, 500, code)
		require.Contains(t, body, "stage upload")
		after, err := os.ReadFile(p)
		require.NoError(t, err)
		assert.Equal(t, orig, after)
		assertNoUploadStages(t, p)

		h2, _, _ := newTestHandlerWithHub(t)
		h2.reloadFn = func(*config.Config, bool) error { return nil }
		bp := filepath.Join(t.TempDir(), "blocker")
		require.NoError(t, os.WriteFile(bp, []byte("file"), 0o600))
		cfg := &config.Config{}
		cfg.Metadata.R18DevDump.Path, cfg.Metadata.R18DevDump.Enabled = filepath.Join(bp, "sub", "r18dev_dump.db"), true
		h2.rt.SetConfig(cfg)
		code, body, _ = newUploadTestServer(t, h2).doUpload(t, buildUploadBody(t, gzBytes(t, uploadOneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
		assert.Equal(t, 500, code)
		assert.Contains(t, body, "stage upload")
	})
	t.Run("copyUploadStage cooperative cancellation", func(t *testing.T) {
		var dst bytes.Buffer
		n, err := copyUploadStage(context.Background(), stageFastWriter{&dst}, stageFastReader{bytes.NewBufferString("tiny")})
		require.NoError(t, err)
		require.EqualValues(t, 4, n)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = copyUploadStage(ctx, io.Discard, stageReadFunc(func([]byte) (int, error) { t.Fatal("read after cancel"); return 0, nil }))
		require.ErrorIs(t, err, context.Canceled)
		c1, cancel1 := context.WithCancel(context.Background())
		defer cancel1()
		_, err = copyUploadStage(c1, stageWriteFunc(func([]byte) (int, error) { t.Fatal("write after cancel"); return 0, nil }), stageReadFunc(func(p []byte) (int, error) { cancel1(); return copy(p, "tiny"), io.EOF }))
		require.ErrorIs(t, err, context.Canceled)
		c2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		reads := 0
		n, err = copyUploadStage(c2, stageWriteFunc(func(p []byte) (int, error) { cancel2(); return len(p), nil }), stageReadFunc(func(p []byte) (int, error) { reads++; return copy(p, "tiny"), nil }))
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, 1, reads)
		require.EqualValues(t, 4, n)
		c3, cancel3 := context.WithCancel(context.Background())
		defer cancel3()
		_, err = copyUploadStage(c3, stageWriteFunc(func(p []byte) (int, error) { cancel3(); return len(p), nil }), stageReadFunc(func(p []byte) (int, error) { return copy(p, "tiny"), io.EOF }))
		require.ErrorIs(t, err, context.Canceled)
		fault := errors.New("write fail")
		_, err = copyUploadStage(context.Background(), stageWriteFunc(func([]byte) (int, error) { return 0, fault }), bytes.NewBufferString("tiny"))
		require.ErrorIs(t, err, fault)
	})
	t.Run("fs fault mid import and receiveWrapper helpers", func(t *testing.T) {
		h, p, _ := newTestHandlerWithHub(t)
		h.reloadFn = func(*config.Config, bool) error { return nil }
		full := gzBytes(t, uploadOneRowDump)
		fsFault := &atomic.Bool{}
		br := bufio.NewReader(&fsTagReader{inner: &gzipThenFsFail{chunks: [][]byte{full[:len(full)/2]}, err: errors.New("disk read")}, failed: fsFault})
		var kind string
		var failErr error
		ok := false
		h.runRawDumpJob(context.Background(), br, p, provenanceCapture{raw: "r18dotdev_dump_2026-09-20.sql.gz"}, fsFault, &kind, &failErr, &ok)
		assert.False(t, ok)
		assert.Equal(t, "staging", kind)
		assert.ErrorContains(t, failErr, "staged file read failed")
		assert.True(t, fsFault.Load())

		buf := make([]byte, 4)
		lw := newReceiveWrapper(&lateDeadlineReader{}, nil, nil)
		_, err := lw.Read(buf)
		require.NoError(t, err)
		require.Equal(t, dispStaging, lw.classify(nil))
		_, err = lw.Read(buf)
		assert.NotErrorIs(t, err, ErrReceiveTimeout)
		assert.NotErrorIs(t, err, ErrReceiveStalled)
		assert.ErrorContains(t, err, "late")

		w1 := newReceiveWrapper(&deadlineErrReader{n: 1}, nil, nil)
		_, err = w1.Read(buf)
		assert.NoError(t, err)
		_, err = w1.Read(buf)
		assert.ErrorIs(t, err, ErrReceiveTimeout)
		assert.Equal(t, dispServerTimeout, w1.classify(fmt.Errorf("parse: %w", err)))
		w2 := newReceiveWrapper(&deadlineErrReader{n: 0}, nil, nil)
		w2.onStall(func() {})
		_, err = w2.Read(buf)
		assert.ErrorIs(t, err, ErrReceiveStalled)
		assert.Equal(t, dispStalled, w2.classify(fmt.Errorf("parse: %w", err)))
		assert.NoError(t, w2.Close())
		w3 := newReceiveWrapper(io.NopCloser(strings.NewReader("x")), nil, nil)
		w3.state.Store(99)
		assert.Equal(t, dispServerTimeout, w3.classify(errors.New("x")))

		for _, tc := range []struct{ val, want string }{
			{"\x80\x81garbage", ""}, {`form-data; name="file"`, ""}, {`form-data; name="file"; filename="ok.sql.gz"`, "ok.sql.gz"},
		} {
			hdr := textproto.MIMEHeader{}
			hdr.Set("Content-Disposition", tc.val)
			assert.Equal(t, tc.want, rawFilenameParam(&multipart.FileHeader{Header: hdr}))
		}
		assert.Equal(t, dumpStallTimeout, (&dumpHandler{}).receiveStallTimeout())
		assert.Equal(t, time.Second, (&dumpHandler{stallTimeout: time.Second}).receiveStallTimeout())
	})
}

func TestUploadShutdownStageAndInstallLifecycle(t *testing.T) {
	t.Run("shutdown rejects interrupts receive and joins job", func(t *testing.T) {
		h, p, srv := newUploadHandler(t)
		h.rt.Shutdown()
		code, body, _ := srv.doUpload(t, buildUploadBody(t, []byte("x"), "dump.db"))
		require.Equal(t, 503, code)
		require.Contains(t, body, "server is shutting down")
		require.NoFileExists(t, p+".upload")

		hr, pr, sr := newUploadHandler(t)
		hr.stallTimeout = time.Hour
		reading := make(chan struct{})
		var rOnce sync.Once
		hr.broadcastProgressFn = func(ph string, _, _ int64, _ string) {
			if ph == "downloading" {
				rOnce.Do(func() { close(reading) })
			}
		}
		conn, err := net.Dial("tcp", sr.srv.Listener.Addr().String())
		require.NoError(t, err)
		defer conn.Close()
		_, err = fmt.Fprintf(conn, "POST /api/v1/r18dev/dump/upload HTTP/1.1\r\nHost: localhost\r\nContent-Type: multipart/form-data; boundary=s\r\nContent-Length: 10000\r\n\r\n--s\r\n")
		require.NoError(t, err)
		<-reading
		stopped := make(chan struct{})
		go func() { hr.rt.Shutdown(); close(stopped) }()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Fatal("shutdown did not join receive")
		}
		assertNoUploadStages(t, pr)

		for _, sd := range []bool{false, true} {
			hj, pj, sj := newUploadHandler(t)
			started, rel := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(rel) })
			defer func() { unblock(); hj.rt.Shutdown() }()
			hj.broadcastProgressFn = func(ph string, _, _ int64, _ string) {
				if ph == "importing" {
					close(started)
					<-rel
				}
			}
			pl := buildUploadBody(t, gzBytes(t, uploadOneRowDump), "synthetic.sql.gz")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, "POST", sj.srv.URL+"/api/v1/r18dev/dump/upload", bytes.NewReader(pl.body))
			require.NoError(t, err)
			req.Header.Set("Content-Type", pl.contentType)
			resp, err := sj.client.Do(req)
			require.NoError(t, err)
			require.Equal(t, 202, resp.StatusCode)
			_ = resp.Body.Close()
			<-started
			cancel()
			st := make(chan struct{})
			if sd {
				go func() { hj.rt.Shutdown(); close(st) }()
				require.Eventually(t, func() bool { return hj.rt.ServerCtx().Err() != nil }, time.Second, time.Millisecond)
			}
			unblock()
			if sd {
				awaitDone(t, hj, 5*time.Second)
				<-st
				require.Contains(t, hj.lastError, "context canceled")
				require.NoFileExists(t, pj)
			} else {
				awaitFixtureDone(t, hj)
				require.Empty(t, hj.lastError)
				require.FileExists(t, pj)
			}
			assertNoUploadStages(t, pj)
		}
	})
	t.Run("shutdown during stage cleans and joins", func(t *testing.T) {
		h, p := newTestHandler(t)
		src := &stageShutdownFile{Reader: bytes.NewReader([]byte("synthetic")), entered: make(chan struct{}), release: make(chan struct{})}
		unblock := sync.OnceFunc(func() { close(src.release) })
		t.Cleanup(func() { unblock(); h.rt.Shutdown() })
		h.openPartFn = func(*multipart.FileHeader) (multipart.File, error) { return src, nil }
		respCh := make(chan *httptest.ResponseRecorder, 1)
		pl := buildUploadBody(t, []byte("synthetic"), "synthetic.db")
		go func() { respCh <- stageRequest(t, h, pl) }()
		<-src.entered
		stages, err := filepath.Glob(filepath.Join(filepath.Dir(p), ".r18dev-dump-upload-*"))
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
		unblock()
		<-stopped
		rec := <-respCh
		require.Equal(t, 500, rec.Code)
		require.Contains(t, rec.Body.String(), "stage upload: context canceled")
		require.True(t, src.closed)
		require.Nil(t, h.done)
		assertNoUploadStages(t, p)
	})
	t.Run("install lock wait server lifecycle", func(t *testing.T) {
		for _, format := range []string{"sidecar", "raw"} {
			for _, outcome := range []string{"healthy", "request canceled", "server shutdown"} {
				t.Run(format+"/"+outcome, func(t *testing.T) {
					h, p := newTestHandler(t)
					require.NoError(t, os.WriteFile(p, validSidecarFixture(t, "synthetic-old"), 0o600))
					before, err := os.ReadFile(p)
					require.NoError(t, err)
					old := &installTestCloser{}
					h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(old)
					var reloads, completed atomic.Int32
					h.reloadFn = func(*config.Config, bool) error { reloads.Add(1); return nil }
					h.broadcastProgressFn = func(ph string, _, _ int64, _ string) {
						if ph == "done" {
							completed.Add(1)
						}
					}
					unlock := h.rt.LockReload()
					var once sync.Once
					release := func() { once.Do(unlock) }
					t.Cleanup(func() { release(); h.rt.Shutdown() })
					pl := buildUploadBody(t, validSidecarFixture(t, "synthetic-new"), "synthetic.db")
					if format == "raw" {
						pl = buildUploadBody(t, gzBytes(t, uploadOneRowDump), "synthetic.sql.gz")
					}
					reqCtx, cancelReq := context.WithCancel(t.Context())
					defer cancelReq()
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(&stagingDeadlineRecorder{rec})
					c.Request = httptest.NewRequest("POST", "/api/v1/r18dev/dump/upload", bytes.NewReader(pl.body)).WithContext(reqCtx)
					c.Request.Header.Set("Content-Type", pl.contentType)
					h.startUpload(c)
					require.Equal(t, 202, rec.Code)
					awaitFixtureReady(t, h, "install lock", func() bool {
						if h.dumpMu.TryLock() {
							h.dumpMu.Unlock()
							return false
						}
						return true
					})
					sdDone := make(chan struct{})
					switch outcome {
					case "request canceled":
						cancelReq()
					case "server shutdown":
						go func() { h.rt.Shutdown(); close(sdDone) }()
						require.Eventually(t, func() bool { return h.rt.ServerCtx().Err() != nil }, time.Second, time.Millisecond)
					}
					release()
					if outcome == "server shutdown" {
						awaitDone(t, h, 5*time.Second)
						<-sdDone
					} else {
						awaitFixtureDone(t, h)
					}
					after, err := os.ReadFile(p)
					require.NoError(t, err)
					le, k, run := handlerState(h)
					require.False(t, run)
					if outcome == "server shutdown" {
						require.True(t, bytes.Equal(before, after))
						require.Zero(t, old.calls.Load())
						require.Contains(t, le, context.Canceled.Error())
						require.Equal(t, map[string]string{"sidecar": kindStaging, "raw": kindImport}[format], k)
					} else {
						require.False(t, bytes.Equal(before, after))
						require.EqualValues(t, 1, old.calls.Load())
						require.EqualValues(t, 1, reloads.Load())
						require.EqualValues(t, 1, completed.Load())
					}
					assertNoUploadStages(t, p)
					require.NoError(t, h.rt.WithReloadLock(func() error { return nil }))
				})
			}
		}
	})
	t.Run("install failure recovery and stage preservation", func(t *testing.T) {
		for _, outcome := range []string{"import failure", "reload failure", "rename failure"} {
			t.Run(outcome, func(t *testing.T) {
				h, p := newTestHandler(t)
				t.Cleanup(h.rt.Shutdown)
				require.NoError(t, os.WriteFile(p, validSidecarFixture(t, "old"), 0o600))
				before, err := os.ReadFile(p)
				require.NoError(t, err)
				old := &installTestCloser{}
				h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(old)
				h.reloadFn = func(*config.Config, bool) error { return errors.New("reload fail") }
				pl, wantKind := buildUploadBody(t, gzBytes(t, uploadOneRowDump), "s.sql.gz"), kindReload
				if outcome == "import failure" {
					pl, wantKind = buildUploadBody(t, gzBytes(t, "<html>bad</html>"), "s.sql.gz"), kindValidation
				} else if outcome == "rename failure" {
					pl, wantKind = buildUploadBody(t, validSidecarFixture(t, "new"), "s.db"), kindStaging
					h.renameFn = func(string, string) error { return errors.New("rename fail") }
				}
				require.Equal(t, 202, stageRequest(t, h, pl).Code)
				awaitFixtureDone(t, h)
				_, k, _ := handlerState(h)
				require.Equal(t, wantKind, k)
				after, err := os.ReadFile(p)
				require.NoError(t, err)
				require.Equal(t, outcome != "reload failure", bytes.Equal(before, after))
				assertNoUploadStages(t, p)
			})
		}
		for _, occ := range []string{"regular", "symlink", "hardlink", "directory"} {
			t.Run("occupant/"+occ, func(t *testing.T) {
				h, p := newTestHandler(t)
				t.Cleanup(h.rt.Shutdown)
				buildTestDump(t, p, "118ipx00535", "IPX-535")
				orig, err := os.ReadFile(p)
				require.NoError(t, err)
				leg, want := p+".upload", []byte("unowned")
				switch occ {
				case "regular":
					require.NoError(t, os.WriteFile(leg, want, 0o600))
				case "symlink":
					if err := os.Symlink(p, leg); err != nil {
						if runtime.GOOS == "windows" {
							t.Skipf("symlink unavailable: %v", err)
						}
						require.NoError(t, err)
					}
					want = orig
				case "hardlink":
					require.NoError(t, os.Link(p, leg))
					want = orig
				case "directory":
					require.NoError(t, os.Mkdir(leg, 0o700))
					require.NoError(t, os.WriteFile(filepath.Join(leg, "keep"), want, 0o600))
				}
				require.Equal(t, 202, stageRequest(t, h, buildUploadBody(t, []byte("bad"), "junk.db")).Code)
				awaitFixtureDone(t, h)
				keep := leg
				if occ == "directory" {
					keep = filepath.Join(leg, "keep")
				}
				got, err := os.ReadFile(keep)
				require.NoError(t, err)
				assert.Equal(t, want, got)
				assertNoUploadStages(t, p)
			})
		}
		hp, pp := newTestHandler(t)
		t.Cleanup(hp.rt.Shutdown)
		require.NoError(t, os.WriteFile(pp+".upload", []byte("keep"), 0o600))
		hp.uploadMaxBytes = 1
		require.Equal(t, 413, stageRequest(t, hp, buildUploadBody(t, []byte("oversized"), "junk.db")).Code)
		assertNoUploadStages(t, pp)
		for _, occ := range []string{"raw success", "sidecar success", "rename failure", "copy failure", "mkdir failure", "create failure"} {
			t.Run("owned/"+occ, func(t *testing.T) {
				h, p := newTestHandler(t)
				t.Cleanup(h.rt.Shutdown)
				h.reloadFn = func(*config.Config, bool) error { return nil }
				pl := buildUploadBody(t, gzBytes(t, uploadOneRowDump), "s.sql.gz")
				switch occ {
				case "sidecar success", "rename failure":
					pl = buildUploadBody(t, validSidecarFixture(t, "s"), "s.db")
					if occ == "rename failure" {
						h.renameFn = func(string, string) error { return errors.New("fail") }
					}
				case "copy failure":
					h.openPartFn = func(*multipart.FileHeader) (multipart.File, error) { return erroringFile{}, nil }
				case "mkdir failure":
					bl := filepath.Join(t.TempDir(), "blocker")
					require.NoError(t, os.WriteFile(bl, []byte("k"), 0o600))
					p = filepath.Join(bl, "dump.db")
					cfg := &config.Config{}
					cfg.Metadata.R18DevDump.Path = p
					h.rt.SetConfig(cfg)
				case "create failure":
					if runtime.GOOS == "windows" || os.Geteuid() == 0 {
						t.Skip("requires POSIX perms")
					}
					require.NoError(t, os.Chmod(filepath.Dir(p), 0o500))
					t.Cleanup(func() { _ = os.Chmod(filepath.Dir(p), 0o700) })
				}
				rec := stageRequest(t, h, pl)
				if occ == "copy failure" || occ == "mkdir failure" || occ == "create failure" {
					require.Equal(t, 500, rec.Code)
				} else {
					require.Equal(t, 202, rec.Code)
					awaitFixtureDone(t, h)
				}
				assertNoUploadStages(t, p)
			})
		}
	})
}
