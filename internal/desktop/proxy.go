package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

//nolint:unused // referenced only by app.go, which is //go:build desktop
func newReverseProxyHandler(target string, choosePath ChooseSavePathFunc) http.Handler {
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
