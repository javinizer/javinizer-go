package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReverseProxy_ForwardingRuntimeAndCookies(t *testing.T) {
	w := httptest.NewRecorder()
	newReverseProxyHandler("://not-a-url", nil, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	assert.Equal(t, http.StatusBadGateway, w.Code)

	rw := httptest.NewRecorder()
	newReverseProxyHandler("http://127.0.0.1:62041", nil, nil).ServeHTTP(rw, httptest.NewRequest(http.MethodGet, "/desktop/runtime", nil))
	require.Equal(t, http.StatusOK, rw.Code)
	assert.Equal(t, "application/json", rw.Header().Get("Content-Type"))
	var rtResp struct {
		WSURL string `json:"ws_url"`
	}
	require.NoError(t, json.NewDecoder(rw.Body).Decode(&rtResp))
	assert.Equal(t, "ws://localhost:62041/ws/progress", rtResp.WSURL)

	var gotMethod, gotHost, gotAuth, gotBody string
	runtimeForwarded := false
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/desktop/runtime" {
			runtimeForwarded = true
		}
		gotMethod, gotHost, gotAuth = r.Method, r.Host, r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<html>spa-index</html>")
		case "/api/v1/no-such-route":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"Not Found"}`)
		case "/api/v1/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "javinizer_session", Value: "proxied-sid", Secure: true, Domain: "example.com"})
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			_, _ = io.WriteString(w, r.URL.RequestURI())
		}
	}))
	defer backend.Close()
	h := newReverseProxyHandler(backend.URL, nil, nil)

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/desktop/runtime", nil))
	assert.False(t, runtimeForwarded)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "wails.localhost"
	gw := httptest.NewRecorder()
	h.ServeHTTP(gw, req)
	assert.Equal(t, http.StatusOK, gw.Code)
	assert.Equal(t, http.MethodGet, gotMethod)
	assert.Equal(t, backend.Listener.Addr().String(), gotHost)
	assert.True(t, strings.HasPrefix(gw.Header().Get("Content-Type"), "text/html"))
	assert.Contains(t, gw.Body.String(), "spa-index")

	postReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"password":"hunter2"}`))
	postReq.Header.Set("Content-Type", "application/json")
	postReq.Header.Set("Authorization", "Bearer test-token")
	postReq.Host = "wails.localhost"
	pw := httptest.NewRecorder()
	h.ServeHTTP(pw, postReq)
	assert.Equal(t, http.StatusOK, pw.Code)
	assert.Equal(t, http.MethodPost, gotMethod)
	assert.Equal(t, `{"password":"hunter2"}`, gotBody)
	assert.Equal(t, "Bearer test-token", gotAuth)
	assert.Contains(t, pw.Body.String(), `"ok":true`)
	cookies := pw.Result().Cookies()
	require.Len(t, cookies, 1)
	assert.False(t, cookies[0].Secure)
	assert.Empty(t, cookies[0].Domain)
	assert.Equal(t, "proxied-sid", cookies[0].Value)

	nw := httptest.NewRecorder()
	h.ServeHTTP(nw, httptest.NewRequest(http.MethodGet, "/api/v1/no-such-route", nil))
	assert.Equal(t, http.StatusNotFound, nw.Code)
	assert.Contains(t, nw.Body.String(), "Not Found")

	for _, p := range []string{"/_app/immutable/entry.start.x.js", "/api/v1/auth/status", "/ws/progress", "/api/v1/movies/IPX-123", "/desktop/save-file"} {
		full := p + "?foo=bar&baz=1"
		tw := httptest.NewRecorder()
		h.ServeHTTP(tw, httptest.NewRequest(http.MethodGet, full, nil))
		assert.Equal(t, http.StatusOK, tw.Code)
		assert.Equal(t, full, tw.Body.String())
	}

	emptyResp := &http.Response{Header: http.Header{}}
	require.NoError(t, rewriteSessionCookies(emptyResp))
	assert.Empty(t, emptyResp.Header.Get("Set-Cookie"))

	multiResp := &http.Response{Header: http.Header{}}
	multiResp.Header.Add("Set-Cookie", (&http.Cookie{Name: "javinizer_session", Value: "sid1", Secure: true, Domain: "example.com"}).String())
	multiResp.Header.Add("Set-Cookie", (&http.Cookie{Name: "prefs", Value: "dark", Secure: true, Domain: "api.example.com"}).String())
	require.NoError(t, rewriteSessionCookies(multiResp))
	require.Len(t, multiResp.Cookies(), 2)
	for _, c := range multiResp.Cookies() {
		assert.False(t, c.Secure)
		assert.Empty(t, c.Domain)
	}
	assert.NotContains(t, multiResp.Header.Get("Set-Cookie"), "Secure")
	assert.NotContains(t, multiResp.Header.Get("Set-Cookie"), "Domain")
}

func TestReverseProxy_OriginRewrite(t *testing.T) {
	var seenHost string
	var seenOrigins []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHost = r.Host
		seenOrigins = append([]string(nil), r.Header.Values("Origin")...)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	h := newReverseProxyHandler(upstream.URL, nil, nil)

	cases := []struct {
		origins     []string
		wantRewrite bool
	}{
		{[]string{"wails://wails"}, true}, {[]string{"wails://wails.localhost:34115"}, true},
		{[]string{"http://wails.localhost"}, true}, {[]string{"https://wails.localhost:34115"}, true},
		{[]string{"http://localhost:5174"}, true}, {[]string{"http://127.0.0.1:8765"}, true}, {[]string{"http://[::1]:8765"}, true},
		{[]string{"https://evil.example"}, false}, {[]string{"ftp://localhost:8765"}, false}, {[]string{"http://localhost/path"}, false},
		{[]string{"http://user@localhost:8765"}, false}, {[]string{"http://localhost?q=1"}, false}, {[]string{"http://localhost#frag"}, false},
		{[]string{"not-a-valid-origin"}, false}, {[]string{"://bad"}, false},
		{[]string{"wails://wails", "https://evil.example"}, false},
	}
	for _, tc := range cases {
		seenHost, seenOrigins = "", nil
		req := httptest.NewRequest(http.MethodPost, "/api/v1/actress-name-sync/sync", nil)
		for _, o := range tc.origins {
			req.Header.Add("Origin", o)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, upstream.Listener.Addr().String(), seenHost)
		if tc.wantRewrite {
			assert.Equal(t, []string{upstream.URL}, seenOrigins, "origins=%v", tc.origins)
		} else {
			assert.Equal(t, tc.origins, seenOrigins, "origins=%v", tc.origins)
		}
	}
}

func doSaveFileRequest(t *testing.T, h http.Handler, filename string, body io.Reader) (*httptest.ResponseRecorder, saveFileResponse) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/desktop/save-file?filename="+url.QueryEscape(filename), body)
	req.Host = "wails.localhost"
	req.Header.Set("Content-Type", "application/octet-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var resp saveFileResponse
	require.NoError(t, json.NewDecoder(w.Result().Body).Decode(&resp))
	return w, resp
}

func leftoverTemps(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, ".*.tmp-*"))
	require.NoError(t, err)
	return matches
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("client went away") }

type failingWriteCloser struct{ writeErr, syncErr, closeErr error }

func (f *failingWriteCloser) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return len(p), nil
}
func (f *failingWriteCloser) Sync() error  { return f.syncErr }
func (f *failingWriteCloser) Close() error { return f.closeErr }

func TestSaveFile_DiskAndValidation(t *testing.T) {
	t.Run("overwrite success and failed stream preservation", func(t *testing.T) {
		dir := t.TempDir()
		dst := filepath.Join(dir, "word-replacements.json")
		require.NoError(t, os.WriteFile(dst, []byte("ORIGINAL"), 0o600))
		var gotFilename string
		h := newReverseProxyHandler("http://127.0.0.1:1", func(_ context.Context, filename string) (string, error) {
			gotFilename = filename
			return dst, nil
		}, nil)

		fw, _ := doSaveFileRequest(t, h, "actresses.json", errReader{})
		assert.Equal(t, http.StatusInternalServerError, fw.Code)
		assert.Equal(t, "ORIGINAL", string(readFile(t, dst)))
		assert.Empty(t, leftoverTemps(t, dir))

		payload := `[{"original":"foo"}]`
		sw, resp := doSaveFileRequest(t, h, "word-replacements.json", strings.NewReader(payload))
		assert.Equal(t, http.StatusOK, sw.Code)
		assert.True(t, resp.Saved)
		assert.Equal(t, dst, resp.Path)
		assert.Equal(t, "word-replacements.json", gotFilename)
		assert.Equal(t, payload, string(readFile(t, dst)))
		assert.Empty(t, leftoverTemps(t, dir))
	})

	t.Run("cancelled error nil choose and missing dir", func(t *testing.T) {
		dir := t.TempDir()
		w, resp := doSaveFileRequest(t, newReverseProxyHandler("http://127.0.0.1:1", func(context.Context, string) (string, error) { return "", nil }, nil), "a.json", strings.NewReader("[]"))
		assert.Equal(t, http.StatusOK, w.Code)
		assert.False(t, resp.Saved)
		assert.Empty(t, resp.Path)

		w, resp = doSaveFileRequest(t, newReverseProxyHandler("http://127.0.0.1:1", func(context.Context, string) (string, error) { return "", errors.New("disk full") }, nil), "a.json", strings.NewReader("[]"))
		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.Contains(t, resp.Error, "disk full")

		w, resp = doSaveFileRequest(t, newReverseProxyHandler("http://127.0.0.1:1", nil, nil), "a.json", strings.NewReader("[]"))
		assert.Equal(t, http.StatusNotFound, w.Code)
		assert.NotEmpty(t, resp.Error)

		w, resp = doSaveFileRequest(t, newReverseProxyHandler("http://127.0.0.1:1", func(context.Context, string) (string, error) { return filepath.Join(dir, "missing", "a.json"), nil }, nil), "a.json", strings.NewReader("[]"))
		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.Contains(t, resp.Error, "failed to create temp file")
	})

	t.Run("bad filenames and size limit", func(t *testing.T) {
		for _, name := range []string{"", ".", "..", "../evil.json", "dir/file.json", "/etc/passwd", `dir\file.json`, `C:\\evil\\file.json`, "a\x00b.json", "a\nb.json"} {
			called := false
			h := newReverseProxyHandler("http://127.0.0.1:1", func(context.Context, string) (string, error) { called = true; return "", nil }, nil)
			w, resp := doSaveFileRequest(t, h, name, strings.NewReader("[]"))
			assert.Equal(t, http.StatusBadRequest, w.Code, "filename=%q", name)
			assert.NotEmpty(t, resp.Error)
			assert.False(t, called)
		}

		dir := t.TempDir()
		dst := filepath.Join(dir, "a.json")
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handleSaveFileLimit(w, r, func(context.Context, string) (string, error) { return dst, nil }, 16)
		})
		over, _ := doSaveFileRequest(t, h, "a.json", strings.NewReader(strings.Repeat("x", 17)))
		assert.Equal(t, http.StatusRequestEntityTooLarge, over.Code)
		_, err := os.Stat(dst)
		assert.True(t, os.IsNotExist(err))
		assert.Empty(t, leftoverTemps(t, dir))
		at, _ := doSaveFileRequest(t, h, "a.json", strings.NewReader(strings.Repeat("x", 16)))
		assert.Equal(t, http.StatusOK, at.Code)
	})
}

func TestSaveFileFS_FailureMatrix(t *testing.T) {
	cases := []struct {
		name                                                          string
		createTempErr, writeErr, syncErr, closeErr, removeErr, renErr error
		wantContains                                                  []string
		wantRemoved                                                   int
	}{
		{"create temp", errors.New("perm denied"), nil, nil, nil, nil, nil, []string{"failed to create temp file"}, 0},
		{"write", nil, errors.New("disk io"), nil, nil, nil, nil, []string{"failed to write"}, 1},
		{"finalize close", nil, nil, nil, errors.New("flush failed"), nil, nil, []string{"failed to finalize"}, 1},
		{"finalize sync", nil, nil, errors.New("fsync failed"), nil, nil, nil, []string{"failed to finalize"}, 1},
		{"write+finalize", nil, errors.New("disk io"), nil, errors.New("flush failed"), nil, nil, []string{"failed to write", "; also failed to finalize"}, 1},
		{"write+remove", nil, errors.New("disk io"), nil, nil, errors.New("file locked"), nil, []string{"failed to write", "also failed to remove partial file"}, 1},
		{"rename", nil, nil, nil, nil, nil, errors.New("target busy"), []string{"failed to move export into place"}, 1},
		{"rename+remove", nil, nil, nil, nil, errors.New("locked"), errors.New("target busy"), []string{"failed to move export into place", "also failed to remove partial file"}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var removed []string
			fs := saveFileFS{
				createTemp: func(dir, _ string) (io.WriteCloser, string, error) {
					if tc.createTempErr != nil {
						return nil, "", tc.createTempErr
					}
					return &failingWriteCloser{tc.writeErr, tc.syncErr, tc.closeErr}, filepath.Join(dir, ".tmp-test"), nil
				},
				rename: func(string, string) error { return tc.renErr },
				remove: func(name string) error { removed = append(removed, name); return tc.removeErr },
			}
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handleSaveFileFS(w, r, func(context.Context, string) (string, error) { return filepath.Join(t.TempDir(), "a.json"), nil }, 64, fs)
			})
			w, resp := doSaveFileRequest(t, h, "a.json", strings.NewReader("[]"))
			assert.Equal(t, http.StatusInternalServerError, w.Code)
			for _, sub := range tc.wantContains {
				assert.Contains(t, resp.Error, sub)
			}
			assert.Len(t, removed, tc.wantRemoved)
		})
	}
}

func TestUploadDump_StreamsChosenFileToAPI(t *testing.T) {
	const name = "r18dotdev_dump_2026-12-22.sql.gz"
	path := filepath.Join(t.TempDir(), name)
	want := strings.Repeat("dump bytes ", 200_000)
	require.NoError(t, os.WriteFile(path, []byte(want), 0o600))

	type upload struct{ Target, Session, Name, Body string }
	var got []upload
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, header, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(file)
		if err != nil || r.ContentLength <= int64(len(body)) {
			http.Error(w, "body or length not forwarded", http.StatusBadRequest)
			return
		}
		got = append(got, upload{r.Method + " " + r.URL.RequestURI(), r.Header.Get("X-Session-ID"), header.Filename, string(body)})
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"message":"upload staged"}`)
	}))
	defer backend.Close()

	post := func(choose ChooseDumpPathFunc) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/desktop/upload-dump?x=1", nil)
		req.Header.Set("X-Session-ID", "sid")
		w := httptest.NewRecorder()
		newReverseProxyHandler(backend.URL, nil, choose).ServeHTTP(w, req)
		return w
	}
	choosing := func(path string, err error) ChooseDumpPathFunc {
		return func(context.Context) (string, error) { return path, err }
	}

	w := post(choosing(path, nil))
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.JSONEq(t, `{"message":"upload staged"}`, w.Body.String())
	require.Equal(t, []upload{{"POST /api/v1/r18dev/dump/upload", "sid", name, want}}, got)

	for _, tc := range []struct {
		name   string
		choose ChooseDumpPathFunc
		status int
		body   string
	}{
		{"cancelled", choosing("", nil), http.StatusNoContent, ""},
		{"dialog failed", choosing("", errors.New("dialog broke")), http.StatusInternalServerError, "dialog broke"},
		{"file missing", choosing(path+".gone", nil), http.StatusInternalServerError, "failed to open dump"},
		{"no dialog", nil, http.StatusNotFound, "not available"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := post(tc.choose)
			assert.Equal(t, tc.status, w.Code)
			assert.Contains(t, w.Body.String(), tc.body)
			assert.Len(t, got, 1, "nothing reaches the API")
		})
	}
}
