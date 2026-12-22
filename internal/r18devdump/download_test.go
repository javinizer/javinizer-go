package r18devdump

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func withDumpURL(t *testing.T, u string) {
	t.Helper()
	orig := LatestDumpURL
	LatestDumpURL = u
	t.Cleanup(func() { LatestDumpURL = orig })
}

func withDumpServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	withDumpURL(t, srv.URL)
	return srv
}

func gzipped(t *testing.T, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	_, err := gw.Write([]byte(body))
	require.NoError(t, err)
	require.NoError(t, gw.Close())
	return buf.Bytes()
}

func shrinkResumeBackoff(t *testing.T) {
	t.Helper()
	orig := resumeBackoffBase
	resumeBackoffBase = time.Millisecond
	t.Cleanup(func() { resumeBackoffBase = orig })
}

func discardImport(r io.Reader, _ DownloadResult) error {
	_, err := io.Copy(io.Discard, r)
	return err
}

func mkResp(status int, rangeHdr string) *http.Response {
	h := make(http.Header)
	if rangeHdr != "" {
		h.Set("Content-Range", rangeHdr)
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("")), Header: h}
}

func serveRangeTail(w http.ResponseWriter, r *http.Request, data []byte) {
	var off int64
	_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &off)
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", off, len(data)-1, len(data)))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(data[off:])
}

func flushHeaders(w http.ResponseWriter) {
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func TestDownload_BasicAndErrorCases(t *testing.T) {
	gz := gzipped(t, oneRowDump)

	srv := withDumpServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		flushHeaders(w)
		_, _ = w.Write(gz)
	})
	var lastTotal int64 = -1
	res, err := Download(context.Background(), srv.Client(), "", "", func(_, total int64) { lastTotal = total }, discardImport)
	require.NoError(t, err)
	assert.Positive(t, res.Bytes)
	assert.Zero(t, lastTotal)

	for _, tc := range []struct {
		name    string
		url     string
		handler http.HandlerFunc
		wantErr string
	}{
		{"non-ok", "", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }, ""},
		{"invalid gzip", "", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("not gzip")) }, ""},
		{"fetch error", "http://127.0.0.1:1/unreachable", nil, ""},
		{"build request error", "http://example.com/\x7f", nil, "build request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{}
			if tc.handler != nil {
				client = withDumpServer(t, tc.handler).Client()
			} else {
				withDumpURL(t, tc.url)
			}
			_, err := Download(context.Background(), client, "", "", nil, discardImport)
			require.Error(t, err)
			if tc.wantErr != "" {
				assert.ErrorContains(t, err, tc.wantErr)
			}
		})
	}

	t.Setenv("JAVINIZER_R18DEV_DUMP_URL", "https://mirror.example.com/dump.sql.gz")
	assert.Equal(t, "https://mirror.example.com/dump.sql.gz", DumpURLOverride())
}

func TestDownload_ResumeScenarios(t *testing.T) {
	gz := gzipped(t, oneRowDump)
	half := len(gz) / 2
	lastMod := time.Date(2026, 4, 28, 12, 0, 0, 0, time.UTC).Format(http.TimeFormat)
	shrinkResumeBackoff(t)

	t.Run("range ignored fails", func(t *testing.T) {
		srv := withDumpServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", `"test-etag"`)
			w.Header().Set("Content-Length", strconv.Itoa(len(gz)))
			if r.Header.Get("Range") == "" {
				_, _ = w.Write(gz[:half])
				return
			}
			_, _ = w.Write(gz)
		})
		_, err := Download(context.Background(), srv.Client(), "", "", nil, discardImport)
		require.ErrorContains(t, err, "dump stream interrupted")
	})

	t.Run("prefers last-modified over weak etag", func(t *testing.T) {
		var gotIfRange atomic.Value
		srv := withDumpServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Range") == "" {
				w.Header().Set("ETag", `W/"weak-v1"`)
				w.Header().Set("Last-Modified", lastMod)
				w.Header().Set("Content-Length", strconv.Itoa(len(gz)))
				_, _ = w.Write(gz[:half])
				return
			}
			gotIfRange.Store(r.Header.Get("If-Range"))
			serveRangeTail(w, r, gz)
		})
		require.NoError(t, func() error {
			_, e := Download(context.Background(), srv.Client(), "", "", nil, discardImport)
			return e
		}())
		assert.Equal(t, lastMod, gotIfRange.Load())
	})

	t.Run("unknown length genuine EOF confirmed by 416", func(t *testing.T) {
		var sawRange atomic.Bool
		srv := withDumpServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Range") == "" {
				w.Header().Set("ETag", `"test-etag"`)
				flushHeaders(w)
				_, _ = w.Write(gz)
				return
			}
			sawRange.Store(true)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(gz)))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		})
		var received bytes.Buffer
		_, err := Download(context.Background(), srv.Client(), "", "", nil, func(r io.Reader, _ DownloadResult) error {
			_, err := io.Copy(&received, r)
			return err
		})
		require.NoError(t, err)
		assert.True(t, sawRange.Load())
		assert.Equal(t, oneRowDump, received.String())
	})

	t.Run("unknown length truncation via 416 then resume", func(t *testing.T) {
		var rangeCalls atomic.Int64
		srv := withDumpServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Range") == "" {
				w.Header().Set("ETag", `"test-etag"`)
				flushHeaders(w)
				_, _ = w.Write(gz[:half])
				return
			}
			if rangeCalls.Add(1) == 1 {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(gz)))
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return
			}
			serveRangeTail(w, r, gz)
		})
		var received bytes.Buffer
		_, err := Download(context.Background(), srv.Client(), "", "", nil, func(r io.Reader, _ DownloadResult) error {
			_, err := io.Copy(&received, r)
			return err
		})
		require.NoError(t, err)
		assert.Equal(t, oneRowDump, received.String())
	})

	t.Run("refused without validator", func(t *testing.T) {
		var sawRange atomic.Bool
		srv := withDumpServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Range") != "" {
				sawRange.Store(true)
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(gz)))
			if r.Header.Get("Range") == "" {
				_, _ = w.Write(gz[:half])
				return
			}
			_, _ = w.Write(gz)
		})
		_, err := Download(context.Background(), srv.Client(), "", "", nil, discardImport)
		require.ErrorContains(t, err, "cannot resume safely")
		assert.False(t, sawRange.Load())
	})
}

type errBody struct{ err error }

func (b errBody) Read([]byte) (int, error) { return 0, b.err }
func (b errBody) Close() error             { return nil }

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newResumeReaderForTest(ctx context.Context, body io.ReadCloser, rt http.RoundTripper) *resumeReader {
	return &resumeReader{
		ctx: ctx, client: &http.Client{Transport: rt},
		url: "http://dump.invalid/dumps/x.sql.gz", etag: `"test-etag"`,
		total: 1000, offset: 500, body: body,
	}
}

func TestResumeReader_OpenRangeAndClassifyErrors(t *testing.T) {
	shrinkResumeBackoff(t)
	for _, tc := range []struct {
		name, wantErr string
		rt            rtFunc
	}{
		{"request err", "connection refused", func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") }},
		{"status 500", "resume request returned status 500", func(*http.Request) (*http.Response, error) { return mkResp(http.StatusInternalServerError, ""), nil }},
		{"malformed range", "malformed Content-Range", func(*http.Request) (*http.Response, error) { return mkResp(http.StatusPartialContent, ""), nil }},
		{"offset mismatch", "Content-Range starts at byte 0, want 500", func(*http.Request) (*http.Response, error) {
			return mkResp(http.StatusPartialContent, "bytes 0-999/1000"), nil
		}},
		{"total changed", "dump object changed mid-download", func(*http.Request) (*http.Response, error) {
			return mkResp(http.StatusPartialContent, "bytes 500-1000/1001"), nil
		}},
	} {
		r := newResumeReaderForTest(context.Background(), errBody{io.ErrUnexpectedEOF}, tc.rt)
		_, err := r.Read(make([]byte, 64))
		require.ErrorContains(t, err, tc.wantErr, tc.name)
		assert.ErrorContains(t, err, "dump stream interrupted at 500 of 1000 bytes", tc.name)
	}

	for _, tc := range []struct {
		name, url, etag, lastMod string
		rt                       rtFunc
	}{
		{"weak etag", "", `W/"weak"`, "Wed, 01 Apr 2026 00:00:00 GMT", func(req *http.Request) (*http.Response, error) {
			assert.Equal(t, "Wed, 01 Apr 2026 00:00:00 GMT", req.Header.Get("If-Range"))
			return nil, errors.New("probe error")
		}},
		{"strong etag", "", `"strong-v1"`, "", func(req *http.Request) (*http.Response, error) {
			assert.Equal(t, `"strong-v1"`, req.Header.Get("If-Range"))
			return nil, errors.New("probe error")
		}},
		{"bad url", "http://example.com/\x7f", "", "", func(*http.Request) (*http.Response, error) {
			t.Error("unexpected RoundTrip")
			return nil, errors.New("unexpected")
		}},
		{"transport err", "", "", "", func(*http.Request) (*http.Response, error) { return nil, errors.New("refused") }},
		{"206 malformed", "", "", "", func(*http.Request) (*http.Response, error) { return mkResp(http.StatusPartialContent, ""), nil }},
		{"206 bad start", "", "", "", func(*http.Request) (*http.Response, error) {
			return mkResp(http.StatusPartialContent, "bytes 1000-1999/2000"), nil
		}},
		{"416 bad total", "", "", "", func(*http.Request) (*http.Response, error) {
			return mkResp(http.StatusRequestedRangeNotSatisfiable, "bytes */notanumber"), nil
		}},
		{"503 status", "", "", "", func(*http.Request) (*http.Response, error) { return mkResp(http.StatusServiceUnavailable, ""), nil }},
	} {
		r := newResumeReaderForTest(context.Background(), errBody{io.EOF}, tc.rt)
		r.total = -1
		if tc.url != "" {
			r.url = tc.url
		}
		if tc.etag != "" {
			r.etag = tc.etag
		}
		if tc.lastMod != "" {
			r.lastMod = tc.lastMod
		}
		_, err := r.Read(make([]byte, 64))
		require.ErrorIs(t, err, io.EOF, tc.name)
	}
}

type zeroThenDataReader struct {
	stage int
	data  []byte
}

func (z *zeroThenDataReader) Read(p []byte) (int, error) {
	switch z.stage {
	case 0:
		z.stage = 1
		return 0, nil
	case 1:
		z.stage = 2
		return copy(p, z.data), nil
	default:
		return 0, io.EOF
	}
}
func (*zeroThenDataReader) Close() error { return nil }

type closeTracker struct{ closed *bool }

func (closeTracker) Read([]byte) (int, error) { return 0, io.EOF }
func (c closeTracker) Close() error           { *c.closed = true; return nil }

func TestResumeReader_EdgeCasesAndRangeParsing(t *testing.T) {
	noCall := rtFunc(func(*http.Request) (*http.Response, error) {
		t.Error("unexpected RoundTrip")
		return nil, errors.New("unexpected")
	})

	shrinkResumeBackoff(t)
	r := newResumeReaderForTest(context.Background(), errBody{io.ErrUnexpectedEOF}, noCall)
	r.url = "http://example.com/\x7f"
	_, err := r.Read(make([]byte, 64))
	require.ErrorContains(t, err, "build resume request")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = newResumeReaderForTest(ctx, errBody{io.ErrUnexpectedEOF}, noCall).Read(make([]byte, 64))
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)

	orig := resumeBackoffBase
	resumeBackoffBase = 200 * time.Millisecond
	ctx2, cancel2 := context.WithCancel(context.Background())
	time.AfterFunc(10*time.Millisecond, cancel2)
	_, err = newResumeReaderForTest(ctx2, errBody{io.ErrUnexpectedEOF}, noCall).Read(make([]byte, 64))
	resumeBackoffBase = orig
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)

	zr := newResumeReaderForTest(context.Background(), &zeroThenDataReader{data: []byte("hello")}, nil)
	zr.total, zr.offset = 5, 0
	buf := make([]byte, 8)
	n, err := zr.Read(buf)
	require.NoError(t, err)
	assert.Equal(t, "hello", string(buf[:n]))
	_, err = zr.Read(buf)
	assert.ErrorIs(t, err, io.EOF)

	assert.NoError(t, (&resumeReader{}).Close())
	closed := false
	assert.NoError(t, (&resumeReader{body: closeTracker{&closed}}).Close())
	assert.True(t, closed)
	assert.Equal(t, "50 of 100 bytes", (&resumeReader{offset: 50, total: 100}).progressLabel())
	assert.Equal(t, "123 bytes", (&resumeReader{offset: 123, total: -1}).progressLabel())

	origBase, origMax := resumeBackoffBase, resumeBackoffMax
	resumeBackoffBase, resumeBackoffMax = time.Second, 3*time.Second
	t.Cleanup(func() { resumeBackoffBase, resumeBackoffMax = origBase, origMax })
	for n, want := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 3 * time.Second, 10: 3 * time.Second} {
		assert.Equal(t, want, resumeBackoffFor(n))
	}

	cr := newResumeReaderForTest(context.Background(), errBody{io.EOF}, noCall)
	cr.total, cr.consecFailures = -1, maxResumeAttempts
	_, err = cr.Read(make([]byte, 64))
	assert.ErrorIs(t, err, io.EOF)

	for _, tc := range []struct {
		header               string
		wantStart, wantTotal int64
		wantErr              bool
	}{
		{"bytes 100-199/1234", 100, 1234, false},
		{"bytes 1000-1999/*", 1000, -1, false},
		{"bytes 0-99/100", 0, 100, false},
		{"", 0, 0, true},
		{"items 0-1/2", 0, 0, true},
		{"bytes 0-1", 0, 0, true},
		{"bytes 0100/200", 0, 0, true},
		{"bytes x-1/2", 0, 0, true},
		{"bytes 0-1/zz", 0, 0, true},
	} {
		start, total, err := parseContentRange(tc.header)
		if tc.wantErr {
			assert.Error(t, err, tc.header)
		} else {
			require.NoError(t, err, tc.header)
			assert.Equal(t, tc.wantStart, start)
			assert.Equal(t, tc.wantTotal, total)
		}
	}
}

func TestDownload_DateAwareSkipForTokenProvenance(t *testing.T) {
	gz := gzipped(t, oneRowDump)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest" {
			http.Redirect(w, r, "/dumps/r18dotdev_dump_2026-09-20.sql.gz", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(gz)
	}))
	defer srv.Close()
	withDumpURL(t, srv.URL+"/latest")

	var imported bool
	imp := func(io.Reader, DownloadResult) error { imported = true; return nil }

	for _, tc := range []struct {
		source, date       string
		wantUnchanged, imp bool
	}{
		{"r18dotdev_dump_2026-09-20.sql.gz", "2026-09-20", true, false},
		{"r18dotdev_dump_2026-09-20.sql.gz", "2026-09-19", false, true},
		{srv.URL + "/dumps/r18dotdev_dump_2026-09-20.sql.gz", "2026-09-20", true, false},
		{"", "2026-09-20", false, true},
		{" \t\r\n", "2026-09-20", false, true},
		{"\u00a0\u2003", "2026-09-20", false, true},
	} {
		imported = false
		res, err := Download(context.Background(), srv.Client(), tc.source, tc.date, nil, imp)
		require.NoError(t, err)
		assert.Equal(t, tc.wantUnchanged, res.Unchanged)
		assert.Equal(t, tc.imp, imported)
		assert.Equal(t, "2026-09-20", res.SourceDate)
	}
}

type probeContextBody struct {
	ctx context.Context
	io.Reader
	closed bool
}

func (b *probeContextBody) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	return b.Reader.Read(p)
}
func (b *probeContextBody) Close() error { b.closed = true; return nil }

func newProbeReader(ctx context.Context, offset int64, body io.ReadCloser, rt rtFunc) *resumeReader {
	if body == nil {
		body = io.NopCloser(strings.NewReader(""))
	}
	return &resumeReader{
		ctx: ctx, client: &http.Client{Transport: rt},
		url: "http://synthetic.invalid/dump", etag: `"stable-v1"`,
		total: -1, offset: offset, body: body,
	}
}

func TestEOFProbe_Lifecycle(t *testing.T) {
	t.Run("adopted body outlives header budget", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			var child context.Context
			var body *probeContextBody
			var events []string
			r := newProbeReader(parent, 3, nil, func(req *http.Request) (*http.Response, error) {
				events = append(events, "headers")
				child = req.Context()
				body = &probeContextBody{ctx: child, Reader: strings.NewReader("def")}
				return &http.Response{StatusCode: http.StatusPartialContent, Request: req, Header: http.Header{"Content-Range": {"bytes 3-5/6"}}, Body: body}, nil
			})
			r.options = DownloadOptions{
				OnEOFProbeStart: func() { events = append(events, "start") },
				OnEOFProbeDone:  func() { events = append(events, "done") },
			}
			require.False(t, r.classifyUnknownEOF())
			require.Equal(t, []string{"start", "headers", "done"}, events)
			time.Sleep(2 * eofProbeHeaderTimeout)
			require.NoError(t, child.Err())
			got, err := io.ReadAll(r)
			require.NoError(t, err)
			require.Equal(t, "def", string(got))
			require.NoError(t, r.Close())
			require.True(t, body.closed)
			require.ErrorIs(t, child.Err(), context.Canceled)
			require.NoError(t, parent.Err())
		})
	})

	t.Run("parent cancellation stops probe", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			r := newProbeReader(parent, 0, nil, func(req *http.Request) (*http.Response, error) {
				go func() { time.Sleep(time.Second); cancel() }()
				<-req.Context().Done()
				return nil, req.Context().Err()
			})
			started := time.Now()
			require.True(t, r.classifyUnknownEOF())
			require.ErrorIs(t, parent.Err(), context.Canceled)
			require.Equal(t, time.Second, time.Since(started))
		})
	})

	for _, status := range []int{http.StatusOK, http.StatusRequestedRangeNotSatisfiable, http.StatusPartialContent} {
		var child context.Context
		var body *probeContextBody
		r := newProbeReader(context.Background(), 0, nil, func(req *http.Request) (*http.Response, error) {
			child = req.Context()
			body = &probeContextBody{ctx: child, Reader: strings.NewReader("")}
			return &http.Response{StatusCode: status, Request: req, Header: make(http.Header), Body: body}, nil
		})
		require.True(t, r.classifyUnknownEOF())
		require.True(t, body.closed)
		require.ErrorIs(t, child.Err(), context.Canceled)
	}

	t.Run("late headers not adopted", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var child context.Context
			var body *probeContextBody
			original := &probeContextBody{ctx: context.Background(), Reader: strings.NewReader("")}
			r := newProbeReader(context.Background(), 3, original, func(req *http.Request) (*http.Response, error) {
				child = req.Context()
				time.Sleep(2 * eofProbeHeaderTimeout)
				body = &probeContextBody{ctx: child, Reader: strings.NewReader("def")}
				return &http.Response{StatusCode: http.StatusPartialContent, Request: req, Header: http.Header{"Content-Range": {"bytes 3-5/6"}}, Body: body}, nil
			})
			require.True(t, r.classifyUnknownEOF())
			require.Same(t, original, r.body)
			require.EqualValues(t, -1, r.total)
			require.True(t, body.closed)
			require.ErrorIs(t, child.Err(), context.Canceled)
		})
	})
}
