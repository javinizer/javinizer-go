package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

//nolint:unused // referenced only by app.go, which is //go:build desktop
func newReverseProxyHandler(target string, choosePath ChooseSavePathFunc, chooseDump ChooseDumpPathFunc) http.Handler {
	parsed, err := url.Parse(target)
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "desktop: invalid proxy target", http.StatusBadGateway)
		})
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(parsed)
			req.SetXForwarded()
			req.Out.Host = parsed.Host
			if origins := req.In.Header.Values("Origin"); len(origins) == 1 && isDesktopWebviewOrigin(origins[0]) {
				req.Out.Header.Set("Origin", parsed.Scheme+"://"+parsed.Host)
			}
		},
		ModifyResponse: rewriteSessionCookies,
	}
	wsURL := (&url.URL{Scheme: "ws", Host: "localhost:" + parsed.Port(), Path: "/ws/progress"}).String()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/desktop/runtime" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"ws_url": wsURL})
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/desktop/save-file" {
			handleSaveFile(w, r, choosePath)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/desktop/upload-dump" {
			handleUploadDump(w, r, chooseDump, proxy)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}

//nolint:unused // reached only via newReverseProxyHandler, which is //go:build desktop
func isDesktopWebviewOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme == "" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return false
	}
	if strings.EqualFold(u.Scheme, "wails") {
		return true
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1", "wails.localhost":
		return true
	}
	return false
}

//nolint:unused // referenced only by newReverseProxyHandler, which is //go:build desktop
func rewriteSessionCookies(resp *http.Response) error {
	cookies := resp.Cookies()
	if len(cookies) == 0 {
		return nil
	}
	resp.Header.Del("Set-Cookie")
	for _, c := range cookies {
		c.Secure = false
		c.Domain = ""
		resp.Header.Add("Set-Cookie", c.String())
	}
	return nil
}

// ChooseSavePathFunc shows a native "save file" dialog with filename as the default name and returns the chosen destination path, or ("", nil) when the user cancels.
type ChooseSavePathFunc func(ctx context.Context, filename string) (string, error)

//nolint:unused // reached only via handleSaveFileLimit, which is //go:build desktop
type saveFileResponse struct {
	Saved bool   `json:"saved"`
	Path  string `json:"path,omitempty"`
	Error string `json:"error,omitempty"`
}

//nolint:unused // reached only via newReverseProxyHandler, which is //go:build desktop
const maxSaveFileBytes = 1 << 30

//nolint:unused // reached only via newReverseProxyHandler, which is //go:build desktop
func handleSaveFile(w http.ResponseWriter, r *http.Request, choosePath ChooseSavePathFunc) {
	handleSaveFileLimit(w, r, choosePath, maxSaveFileBytes)
}

//nolint:unused // reached only via handleSaveFile
func handleSaveFileLimit(w http.ResponseWriter, r *http.Request, choosePath ChooseSavePathFunc, maxBytes int64) {
	handleSaveFileFS(w, r, choosePath, maxBytes, saveFileDiskFS)
}

//nolint:unused // saveFileDiskFS reached only via handleSaveFileLimit, which is //go:build desktop
type saveFileFS struct {
	createTemp func(dir, pattern string) (w io.WriteCloser, name string, err error)
	rename     func(oldPath, newPath string) error
	remove     func(name string) error
}

//nolint:unused // reached only via handleSaveFileLimit, which is //go:build desktop
var saveFileDiskFS = saveFileFS{
	createTemp: func(dir, pattern string) (io.WriteCloser, string, error) {
		f, err := os.CreateTemp(dir, pattern)
		if err != nil {
			return nil, "", err
		}
		return f, f.Name(), nil
	},
	rename: replaceFile,
	remove: os.Remove,
}

//nolint:unused // reached only via handleSaveFileLimit
func handleSaveFileFS(w http.ResponseWriter, r *http.Request, choosePath ChooseSavePathFunc, maxBytes int64, fs saveFileFS) {
	writeErr := func(status int, msg string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(saveFileResponse{Error: msg})
	}
	if choosePath == nil {
		writeErr(http.StatusNotFound, "desktop: save-file is not available")
		return
	}
	filename := r.URL.Query().Get("filename")
	if err := validateSaveFilename(filename); err != nil {
		writeErr(http.StatusBadRequest, fmt.Sprintf("desktop: invalid filename: %v", err))
		return
	}
	path, err := choosePath(r.Context(), filename)
	if err != nil {
		writeErr(http.StatusInternalServerError, err.Error())
		return
	}
	if path == "" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(saveFileResponse{Saved: false})
		return
	}

	dir := filepath.Dir(path)
	tmp, tmpName, err := fs.createTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		writeErr(http.StatusInternalServerError, fmt.Sprintf("desktop: failed to create temp file in %s: %v", dir, err))
		return
	}
	_, copyErr := io.Copy(tmp, http.MaxBytesReader(w, r.Body, maxBytes))
	var syncErr error
	if s, ok := tmp.(interface{ Sync() error }); ok {
		syncErr = s.Sync()
	}
	finErr := errors.Join(syncErr, tmp.Close())
	if copyErr != nil || finErr != nil {
		cleanupNote := ""
		if removeErr := fs.remove(tmpName); removeErr != nil {
			cleanupNote = fmt.Sprintf("; also failed to remove partial file %s: %v", tmpName, removeErr)
		}
		if copyErr != nil && finErr != nil {
			cleanupNote = fmt.Sprintf("; also failed to finalize %s: %v%s", path, finErr, cleanupNote)
		}
		switch {
		case copyErr != nil && errors.As(copyErr, new(*http.MaxBytesError)):
			writeErr(http.StatusRequestEntityTooLarge, fmt.Sprintf("desktop: export exceeds %d-byte limit%s", maxBytes, cleanupNote))
		case copyErr != nil:
			writeErr(http.StatusInternalServerError, fmt.Sprintf("desktop: failed to write %s: %v%s", path, copyErr, cleanupNote))
		default:
			writeErr(http.StatusInternalServerError, fmt.Sprintf("desktop: failed to finalize %s: %v%s", path, finErr, cleanupNote))
		}
		return
	}
	if err := fs.rename(tmpName, path); err != nil {
		note := ""
		if removeErr := fs.remove(tmpName); removeErr != nil {
			note = fmt.Sprintf("; also failed to remove partial file %s: %v", tmpName, removeErr)
		}
		writeErr(http.StatusInternalServerError, fmt.Sprintf("desktop: failed to move export into place at %s: %v%s", path, err, note))
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(saveFileResponse{Saved: true, Path: path})
}

// ChooseDumpPathFunc shows a native "open file" dialog for an r18.dev dump and returns the chosen path, or ("", nil) when the user cancels.
type ChooseDumpPathFunc func(ctx context.Context) (string, error)

// handleUploadDump streams a natively chosen dump from disk into the API's upload endpoint. Webviews can't carry the file: WebKit drops file bodies on the wails scheme on macOS, and reading one crashes the app on Linux.
//
//nolint:unused // reached only via newReverseProxyHandler, which is //go:build desktop
func handleUploadDump(w http.ResponseWriter, r *http.Request, chooseDump ChooseDumpPathFunc, api http.Handler) {
	writeErr := func(status int, msg string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
	}
	if chooseDump == nil {
		writeErr(http.StatusNotFound, "desktop: upload-dump is not available")
		return
	}
	path, err := chooseDump(r.Context())
	if err != nil {
		writeErr(http.StatusInternalServerError, err.Error())
		return
	}
	if path == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var file *os.File
	info, err := os.Stat(path)
	if err == nil {
		file, err = os.Open(path)
	}
	if err != nil {
		writeErr(http.StatusInternalServerError, fmt.Sprintf("desktop: failed to open dump: %v", err))
		return
	}
	defer func() { _ = file.Close() }()

	var envelope bytes.Buffer
	form := multipart.NewWriter(&envelope)
	_, _ = form.CreateFormFile("file", filepath.Base(path)) // bytes.Buffer writes never fail
	head := envelope.Len()
	_ = form.Close()
	prefix, suffix := envelope.Bytes()[:head], envelope.Bytes()[head:]

	upload := r.Clone(r.Context())
	upload.URL.Path, upload.URL.RawQuery = "/api/v1/r18dev/dump/upload", ""
	upload.Header.Set("Content-Type", form.FormDataContentType())
	upload.Body = io.NopCloser(io.MultiReader(bytes.NewReader(prefix), file, bytes.NewReader(suffix)))
	upload.ContentLength = int64(envelope.Len()) + info.Size()
	api.ServeHTTP(w, upload)
}

//nolint:unused // reached only via newReverseProxyHandler, which is //go:build desktop
func validateSaveFilename(name string) error {
	if name == "" {
		return fmt.Errorf("filename must not be empty")
	}
	if name == "." || name == ".." || strings.ContainsAny(name, `/\`) || filepath.Base(name) != name {
		return fmt.Errorf("filename must not contain path components: %q", name)
	}
	for _, c := range name {
		if c < 0x20 || c == 0x7f {
			return fmt.Errorf("filename must not contain control characters: %q", name)
		}
	}
	return nil
}
