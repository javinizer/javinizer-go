package file

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func decodeJSON[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
	return v
}

func canonPath(t *testing.T, p string) string {
	t.Helper()
	c, err := filepath.EvalSymlinks(p)
	require.NoError(t, err)
	return c
}

func mkdirs(t *testing.T, root string, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		require.NoError(t, os.MkdirAll(filepath.Join(root, rel), 0o755))
	}
}

func writeFiles(t *testing.T, root string, data []byte, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		require.NoError(t, os.WriteFile(filepath.Join(root, rel), data, 0o644))
	}
}

func newFileRT(allowed ...string) *core.APIRuntime {
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = allowed
	return testkit.GetTestRuntime(newTestDepsFromConfig(cfg))
}

func newTestDepsFromConfig(cfg *config.Config) *core.APIDeps {
	deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry()}}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	testkit.SetTestRuntime(deps, rt)
	return deps
}

func newTestRouter(method, path string, handler gin.HandlerFunc) *gin.Engine {
	r := gin.New()
	r.Handle(method, path, handler)
	return r
}

func performJSONRequest(router http.Handler, method, target string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func postJSON(t *testing.T, router http.Handler, target string, v any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(v)
	require.NoError(t, err)
	return performJSONRequest(router, http.MethodPost, target, bytes.NewReader(body))
}

func doBrowse(t *testing.T, router *gin.Engine, path, scope string) *httptest.ResponseRecorder {
	t.Helper()
	return postJSON(t, router, "/browse", contracts.BrowseRequest{Path: path, Scope: scope})
}

func doAutocomplete(t *testing.T, router *gin.Engine, path, scope string) *httptest.ResponseRecorder {
	t.Helper()
	return postJSON(t, router, "/browse/autocomplete", contracts.PathAutocompleteRequest{Path: path, Scope: scope})
}

func reqCurrentAuto(t *testing.T, router *gin.Engine, path, scope string) *httptest.ResponseRecorder {
	t.Helper()
	return postJSON(t, router, "/api/v1/browse/autocomplete", contracts.PathAutocompleteRequest{Path: path, Scope: scope})
}

type missingDirEntry struct{ name string }

func (e missingDirEntry) Name() string               { return e.name }
func (e missingDirEntry) IsDir() bool                { return false }
func (e missingDirEntry) Type() os.FileMode          { return 0 }
func (e missingDirEntry) Info() (os.FileInfo, error) { return nil, os.ErrNotExist }

func TestScanDirectory_PathTraversalPrevention(t *testing.T) {
	tempDir := t.TempDir()
	cfg := &config.Config{API: config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{tempDir}}}}
	router := newTestRouter(http.MethodPost, "/scan", scanDirectory(testkit.GetTestRuntime(newTestDepsFromConfig(cfg))))
	for _, tt := range []struct {
		name, path, skipOS string
		statuses           []int
		errs               []string
	}{
		{"valid", tempDir, "", []int{200}, nil},
		{"traversal", filepath.Join(tempDir, "../../../etc"), "", []int{400, 403}, []string{"does not exist", "access denied"}},
		{"nonexistent", "/nonexistent/path/12345", "", []int{400, 403}, []string{"does not exist", "access denied"}},
		{"dev blocked", "/dev", "windows", []int{403}, []string{"outside allowed directories", "system directory"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.skipOS == runtime.GOOS {
				t.Skip()
			}
			w := postJSON(t, router, "/scan", contracts.ScanRequest{Path: tt.path})
			assert.Contains(t, tt.statuses, w.Code, "body=%s", w.Body.String())
			if len(tt.errs) > 0 {
				assert.True(t, slices.ContainsFunc(tt.errs, func(s string) bool { return strings.Contains(w.Body.String(), s) }), "body=%s", w.Body.String())
			}
		})
	}
}

func TestGetCurrentWorkingDirectory(t *testing.T) {
	cwd, _ := os.Getwd()
	home, _ := os.UserHomeDir()
	for _, tc := range []struct {
		name, want string
		allowed    []string
		getwd      func() (string, error)
		status     int
		skip       bool
	}{
		{"default cwd", cwd, []string{}, nil, 200, false},
		{"first allowed", "/media", []string{"/media", "/data"}, nil, 200, false},
		{"root empty", "", []string{}, func() (string, error) { return "/", nil }, 200, false},
		{"home empty", "", []string{}, func() (string, error) { return home, nil }, 200, home == ""},
		{"error 500", "", []string{}, func() (string, error) { return "", errors.New("getwd: no such directory") }, 500, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skip {
				t.Skip()
			}
			if tc.getwd != nil {
				orig := osGetwd
				t.Cleanup(func() { osGetwd = orig })
				osGetwd = tc.getwd
			}
			w := httptest.NewRecorder()
			newTestRouter(http.MethodGet, "/cwd", getCurrentWorkingDirectory(newFileRT(tc.allowed...))).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/cwd", nil))
			assert.Equal(t, tc.status, w.Code)
			if tc.status == 200 {
				assert.Equal(t, tc.want, decodeJSON[map[string]string](t, w)["path"])
			}
		})
	}
}

func TestBrowseDirectory_ConfigureAndParent(t *testing.T) {
	tempDir := t.TempDir()
	subDir := filepath.Join(tempDir, "subdir")
	require.NoError(t, os.Mkdir(subDir, 0o755))
	home := os.TempDir()
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		home = h
	}
	router := newTestRouter(http.MethodPost, "/browse", browseDirectory(newFileRT(tempDir)))
	for _, tc := range []struct {
		name, path string
		ok         bool
	}{
		{"temp", os.TempDir(), true},
		{"home", home, true},
		{"traversal", filepath.Join(tempDir, ".."), true},
		{"dev", "/dev", false},
		{"missing", filepath.Join(tempDir, "no-such-dir"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := doBrowse(t, router, tc.path, "configure")
			if tc.ok {
				assert.Equal(t, 200, w.Code, w.Body.String())
			} else {
				assert.NotEqual(t, 200, w.Code)
			}
		})
	}
	w := doBrowse(t, router, subDir, "")
	require.Equal(t, 200, w.Code)
	resp := decodeJSON[contracts.BrowseResponse](t, w)
	assert.Equal(t, canonPath(t, subDir), resp.CurrentPath)
	assert.Equal(t, canonPath(t, tempDir), resp.ParentPath)
}

func TestAutocompletePath(t *testing.T) {
	tempDir := t.TempDir()
	mkdirs(t, tempDir, "archive", "unsorted", "unsorted-4k", filepath.Join("unsorted", "incoming"), filepath.Join("unsorted", "processed"))
	writeFiles(t, tempDir, []byte("test"), "unsorted.txt", filepath.Join("unsorted", "video.mp4"))
	canon, parent := canonPath(t, tempDir), canonPath(t, filepath.Dir(tempDir))
	router := newTestRouter(http.MethodPost, "/browse/autocomplete", autocompletePath(newFileRT(tempDir)))
	for _, tc := range []struct {
		name, base string
		req        contracts.PathAutocompleteRequest
		want       []string
	}{
		{"partial", canon, contracts.PathAutocompleteRequest{Path: filepath.Join(tempDir, "uns"), Limit: 10}, []string{"unsorted", "unsorted-4k"}},
		{"trailing sep", filepath.Join(canon, "unsorted"), contracts.PathAutocompleteRequest{Path: filepath.Join(tempDir, "unsorted") + string(os.PathSeparator)}, []string{"incoming", "processed"}},
		{"traversal", parent, contracts.PathAutocompleteRequest{Path: filepath.Join(tempDir, "..", "etc"), Scope: "configure"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := postJSON(t, router, "/browse/autocomplete", tc.req)
			require.Equal(t, 200, w.Code, w.Body.String())
			resp := decodeJSON[contracts.PathAutocompleteResponse](t, w)
			assert.Equal(t, tc.base, resp.BasePath)
			if tc.want != nil {
				require.Len(t, resp.Suggestions, len(tc.want))
				for i, n := range tc.want {
					assert.Equal(t, n, resp.Suggestions[i].Name)
					assert.Equal(t, filepath.Join(tc.base, n), resp.Suggestions[i].Path)
				}
			}
		})
	}
}

func TestScanDirectory_RecursiveAndFilter(t *testing.T) {
	tempDir := t.TempDir()
	mkdirs(t, tempDir, "IPX-folder", "OTHER-folder")
	writeFiles(t, tempDir, []byte("test"), "IPX-001.mp4", "ABC-001.mp4", filepath.Join("IPX-folder", "IPX-002.mp4"), filepath.Join("OTHER-folder", "IPX-003.mp4"))
	cfg := &config.Config{
		API:      config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{tempDir}, ScanTimeoutSeconds: 30, MaxFilesPerScan: 1000}},
		Matching: config.MatchingConfig{Extensions: []string{".mp4", ".mkv"}},
	}
	router := newTestRouter(http.MethodPost, "/scan", scanDirectory(testkit.GetTestRuntime(testkit.CreateTestDeps(t, cfg, ""))))
	for _, tc := range []struct {
		name         string
		req          contracts.ScanRequest
		want, absent []string
	}{
		{"root only", contracts.ScanRequest{Path: tempDir}, []string{"IPX-001.mp4", "ABC-001.mp4"}, []string{"IPX-002.mp4", "IPX-003.mp4"}},
		{"recursive", contracts.ScanRequest{Path: tempDir, Recursive: true}, []string{"IPX-001.mp4", "ABC-001.mp4", "IPX-002.mp4", "IPX-003.mp4"}, nil},
		{"filter", contracts.ScanRequest{Path: tempDir, Recursive: true, Filter: "IPX"}, []string{"IPX-001.mp4", "IPX-002.mp4", "IPX-003.mp4"}, []string{"ABC-001.mp4"}},
		{"filter ci", contracts.ScanRequest{Path: tempDir, Recursive: true, Filter: "ipx"}, []string{"IPX-001.mp4", "IPX-002.mp4", "IPX-003.mp4"}, []string{"ABC-001.mp4"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := postJSON(t, router, "/scan", tc.req)
			require.Equal(t, 200, w.Code)
			resp := decodeJSON[contracts.ScanResponse](t, w)
			assert.Equal(t, len(tc.want), resp.Count)
			paths := make([]string, len(resp.Files))
			for i, f := range resp.Files {
				paths[i] = f.Path
			}
			has := func(s string) bool {
				return slices.ContainsFunc(paths, func(p string) bool { return strings.Contains(p, s) })
			}
			for _, p := range tc.want {
				assert.True(t, has(p), "missing %s", p)
			}
			for _, p := range tc.absent {
				assert.False(t, has(p), "unexpected %s", p)
			}
		})
	}
}

func TestPathHelpersAndInvalidJSON(t *testing.T) {
	for path, want := range map[string]bool{"/": true, `C:\`: true, "C:/": true, `D:\`: true, "/home": false, "": false, ".": false} {
		assert.Equal(t, want, isRootPath(path), path)
	}
	t.Run("home dir unresolvable", func(t *testing.T) {
		orig := osUserHomeDir
		t.Cleanup(func() { osUserHomeDir = orig })
		osUserHomeDir = func() (string, error) { return "", errors.New("home: unresolvable") }
		assert.True(t, isHomeDirectory("/any/path"))
	})
	t.Run("home dir symlink and missing", func(t *testing.T) {
		if home, _ := os.UserHomeDir(); home != "" {
			link := filepath.Join(t.TempDir(), "home_link")
			require.NoError(t, os.Symlink(home, link))
			assert.True(t, isHomeDirectory(link))
		}
		root := t.TempDir()
		home := filepath.Join(root, "missing-home")
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		require.True(t, isHomeDirectory(home))
		require.False(t, isHomeDirectory(filepath.Join(root, "other")))
	})
	t.Run("resolve base path", func(t *testing.T) {
		if base, frag, err := resolveAutocompleteBasePath("/home/use", &core.SecurityNarrowConfig{}, ""); err == nil {
			assert.Contains(t, base, "home")
			assert.Equal(t, "use", frag)
		}
	})
	t.Run("invalid json and stat error", func(t *testing.T) {
		rt := newFileRT()
		assert.Equal(t, 400, performJSONRequest(newTestRouter(http.MethodPost, "/scan", scanDirectory(rt)), http.MethodPost, "/scan", bytes.NewBufferString("bad")).Code)
		assert.Equal(t, 400, performJSONRequest(newTestRouter(http.MethodPost, "/browse", browseDirectory(rt)), http.MethodPost, "/browse", bytes.NewBufferString("bad")).Code)
		dir := t.TempDir()
		r := newTestRouter(http.MethodPost, "/browse", browseDirectoryWithReadDir(newFileRT(dir), func(*os.File, int) ([]os.DirEntry, error) {
			return []os.DirEntry{missingDirEntry{name: "vanished.txt"}}, nil
		}))
		w := doBrowse(t, r, dir, "")
		require.Equal(t, 200, w.Code)
		assert.Empty(t, decodeJSON[contracts.BrowseResponse](t, w).Items)
	})
}

func TestBrowseSecurityModel(t *testing.T) {
	newRouter := func(t *testing.T, allowed []string) (*gin.Engine, string) {
		t.Helper()
		dir := t.TempDir()
		mkdirs(t, dir, "videos", "movies")
		writeFiles(t, dir, []byte("x"), "readme.txt")
		rt := newFileRT(allowed...)
		r := gin.New()
		r.POST("/browse", browseDirectory(rt))
		r.POST("/browse/autocomplete", autocompletePath(rt))
		return r, dir
	}
	t.Run("configure scope", func(t *testing.T) {
		for _, allowed := range [][]string{nil, {"."}} {
			r, dir := newRouter(t, allowed)
			w := doBrowse(t, r, dir, "configure")
			require.Equal(t, 200, w.Code, w.Body.String())
			resp := decodeJSON[contracts.BrowseResponse](t, w)
			assert.Equal(t, canonPath(t, dir), resp.CurrentPath)
			assert.Len(t, resp.Items, 3)
		}
		r, dir := newRouter(t, nil)
		resp := decodeJSON[contracts.PathAutocompleteResponse](t, doAutocomplete(t, r, dir+string(os.PathSeparator), "configure"))
		names := make([]string, len(resp.Suggestions))
		for i, s := range resp.Suggestions {
			names[i] = s.Name
		}
		assert.Contains(t, names, "videos")
		assert.Contains(t, names, "movies")
		assert.NotContains(t, names, "readme.txt")
		rf := decodeJSON[contracts.PathAutocompleteResponse](t, doAutocomplete(t, r, filepath.Join(dir, "vi"), "configure"))
		require.Len(t, rf.Suggestions, 1)
		assert.Equal(t, "videos", rf.Suggestions[0].Name)
	})
	t.Run("operation scope and denylist", func(t *testing.T) {
		rEmpty, dir := newRouter(t, nil)
		for _, w := range []*httptest.ResponseRecorder{
			doBrowse(t, rEmpty, dir, ""), doBrowse(t, rEmpty, "", ""), doAutocomplete(t, rEmpty, dir+string(os.PathSeparator), ""),
		} {
			assert.Equal(t, 403, w.Code)
		}
		allowedDir, outsideDir := filepath.Join(dir, "videos"), t.TempDir()
		rAllowed, _ := newRouter(t, []string{allowedDir})
		assert.Equal(t, 403, doBrowse(t, rAllowed, outsideDir, "").Code)
		assert.Equal(t, 403, doAutocomplete(t, rAllowed, filepath.Join(outsideDir, "frag"), "").Code)
		for _, p := range []string{allowedDir, ""} {
			w := doBrowse(t, rAllowed, p, "")
			require.Equal(t, 200, w.Code, w.Body.String())
			assert.Equal(t, canonPath(t, allowedDir), canonPath(t, decodeJSON[contracts.BrowseResponse](t, w).CurrentPath))
		}
		if _, err := os.Stat("/proc"); err == nil {
			assert.NotEqual(t, 200, doBrowse(t, rEmpty, "/proc", "configure").Code)
			rRoot, _ := newRouter(t, []string{"/"})
			assert.NotEqual(t, 200, doBrowse(t, rRoot, "/proc", "").Code)
		}
		t.Setenv("HOME", "")
		t.Setenv("USERPROFILE", "")
		assert.Equal(t, 200, doBrowse(t, rEmpty, "", "configure").Code)
		homeDir := t.TempDir()
		t.Setenv("HOME", homeDir)
		t.Setenv("USERPROFILE", homeDir)
		w := doBrowse(t, rEmpty, "", "configure")
		require.Equal(t, 200, w.Code)
		assert.Equal(t, canonPath(t, homeDir), canonPath(t, decodeJSON[contracts.BrowseResponse](t, w).CurrentPath))
	})
}

func TestAutocompleteCurrentDirectory(t *testing.T) {
	root := canonPath(t, t.TempDir())
	cwd := filepath.Join(root, "allowed")
	mkdirs(t, root, filepath.Join("allowed", "inside"), "sibling")
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "file.txt"), []byte("x"), 0o600))
	t.Chdir(cwd)
	for _, tc := range []struct {
		name, scope string
		allow, deny []string
		status      int
	}{
		{"op narrow", "", []string{cwd}, nil, 200},
		{"op broad", "", []string{root}, nil, 200},
		{"op empty", "", nil, nil, 403},
		{"op outside", "", []string{filepath.Join(root, "sibling")}, nil, 403},
		{"cfg empty", "configure", nil, nil, 200},
		{"cfg outside", "configure", []string{filepath.Join(root, "sibling")}, nil, 200},
		{"op denied", "", []string{cwd}, []string{cwd}, 403},
		{"cfg denied", "configure", nil, []string{cwd}, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig(nil, nil)
			cfg.API.Security.AllowedDirectories, cfg.API.Security.DeniedDirectories = tc.allow, tc.deny
			router := gin.New()
			RegisterRoutes(router.Group("/api/v1"), testkit.GetTestRuntime(newTestDepsFromConfig(cfg)))
			for _, input := range []string{".", "./", "./.", "inside/..", " ./inside/../. "} {
				t.Run(input, func(t *testing.T) {
					w := reqCurrentAuto(t, router, input, tc.scope)
					require.Equal(t, tc.status, w.Code, w.Body.String())
					if tc.status != 200 {
						require.NotEmpty(t, decodeJSON[contracts.ErrorResponse](t, w).Error)
						return
					}
					res := decodeJSON[contracts.PathAutocompleteResponse](t, w)
					require.Equal(t, input, res.InputPath)
					require.Equal(t, cwd, res.BasePath)
					require.Equal(t, []contracts.PathAutocompleteSuggestion{{Name: "inside", Path: filepath.Join(cwd, "inside"), IsDir: true}}, res.Suggestions)
				})
			}
		})
	}
}

func TestAutocompleteCurrentDirectoryPreservesPrefixCompletion(t *testing.T) {
	root := canonPath(t, t.TempDir())
	mkdirs(t, root, "inside", "incoming", "other")
	t.Chdir(root)
	router := gin.New()
	RegisterRoutes(router.Group("/api/v1"), newFileRT(root))
	for _, input := range []string{"in", "./in", "inside/../in", filepath.Join(root, "in")} {
		t.Run(input, func(t *testing.T) {
			w := reqCurrentAuto(t, router, input, "")
			require.Equal(t, 200, w.Code, w.Body.String())
			res := decodeJSON[contracts.PathAutocompleteResponse](t, w)
			require.Equal(t, root, res.BasePath)
			require.Equal(t, []contracts.PathAutocompleteSuggestion{
				{Name: "incoming", Path: filepath.Join(root, "incoming"), IsDir: true},
				{Name: "inside", Path: filepath.Join(root, "inside"), IsDir: true},
			}, res.Suggestions)
		})
	}
	for _, input := range []string{"", "   "} {
		require.Equal(t, 400, reqCurrentAuto(t, router, input, "").Code)
	}
	require.Equal(t, 400, performJSONRequest(router, http.MethodPost, "/api/v1/browse/autocomplete", bytes.NewBufferString("{")).Code)
}

func TestAutocompleteDriveRelativePreservesEmptyFragment(t *testing.T) {
	root := canonPath(t, t.TempDir())
	cwd := filepath.Join(root, "allowed")
	mkdirs(t, root, "allowed", "sibling")
	t.Chdir(cwd)
	volume := filepath.VolumeName(cwd)
	if len(volume) != 2 || volume[1] != ':' {
		t.Skip("drive-relative fixture requires a local drive, not a UNC temp root")
	}
	router := gin.New()
	RegisterRoutes(router.Group("/api/v1"), newFileRT(root))
	for _, input := range []string{volume, volume + "."} {
		t.Run(input, func(t *testing.T) {
			resolved, err := filepath.Abs(input)
			require.NoError(t, err)
			require.Equal(t, cwd, resolved)
			w := reqCurrentAuto(t, router, input, "")
			require.Equal(t, 200, w.Code, w.Body.String())
			res := decodeJSON[contracts.PathAutocompleteResponse](t, w)
			require.Equal(t, root, res.BasePath)
			require.Equal(t, []contracts.PathAutocompleteSuggestion{
				{Name: "allowed", Path: cwd, IsDir: true},
				{Name: "sibling", Path: filepath.Join(root, "sibling"), IsDir: true},
			}, res.Suggestions)
		})
	}
}

func TestAutocompleteUnreadableDirectoryAndPagination(t *testing.T) {
	t.Run("unreadable", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.Chmod(root, 0o111))
		t.Cleanup(func() { require.NoError(t, os.Chmod(root, 0o700)) })
		if _, err := os.ReadDir(root); !os.IsPermission(err) {
			t.Skip("host does not enforce directory read permissions")
		}
		rec := postJSON(t, newTestRouter(http.MethodPost, "/autocomplete", autocompletePath(newFileRT(root))), "/autocomplete", contracts.PathAutocompleteRequest{Path: root + string(os.PathSeparator)})
		require.Equal(t, 500, rec.Code)
		require.NotContains(t, rec.Body.String(), `"suggestions":`)
	})
	t.Run("pagination", func(t *testing.T) {
		root := canonPath(t, t.TempDir())
		want := make([]contracts.PathAutocompleteSuggestion, 63)
		for i := range want {
			name := fmt.Sprintf("folder%02d", i)
			if i%2 == 1 {
				name = fmt.Sprintf("Folder%02d", i)
			}
			p := filepath.Join(root, name)
			require.NoError(t, os.Mkdir(p, 0o700))
			want[i] = contracts.PathAutocompleteSuggestion{Name: name, Path: p, IsDir: true}
		}
		mkdirs(t, root, "other")
		writeFiles(t, root, nil, "folder.txt")
		router := newTestRouter(http.MethodPost, "/autocomplete", autocompletePath(newFileRT(root)))
		for _, tc := range []struct {
			name          string
			offset, limit int
			page          []contracts.PathAutocompleteSuggestion
		}{
			{"default", 0, 0, want[:25]}, {"capped", 25, 100, want[25:50]}, {"last", 50, 25, want[50:]},
			{"negative", -1, 2, want[:2]}, {"end", 63, 25, want[63:]}, {"huge", math.MaxInt, 25, want[63:]},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := postJSON(t, router, "/autocomplete", contracts.PathAutocompleteRequest{Path: filepath.Join(root, "fol"), Limit: tc.limit, Offset: tc.offset})
				require.Equal(t, 200, rec.Code)
				res := decodeJSON[contracts.PathAutocompleteResponse](t, rec)
				require.Equal(t, 63, res.Total)
				require.Equal(t, tc.page, res.Suggestions)
			})
		}
	})
}

func TestAPIFile_CoverageEdges(t *testing.T) {
	t.Run("deleted cwd", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip()
		}
		root := t.TempDir()
		t.Chdir(root)
		require.NoError(t, os.Remove(root))
		_, _, err := resolveAutocompleteBasePath("relative", &core.SecurityNarrowConfig{}, "configure")
		require.True(t, errors.Is(err, apperrors.ErrPathInvalid) || errors.Is(err, apperrors.ErrPathNotExist))
	})
	t.Run("lookupFFmpeg PATH", func(t *testing.T) {
		binDir, name := t.TempDir(), "ffmpeg"
		if runtime.GOOS == "windows" {
			name = "ffmpeg.exe"
		}
		binPath := filepath.Join(binDir, name)
		require.NoError(t, os.WriteFile(binPath, []byte("#!/bin/sh\n"), 0o755))
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		got, err := lookupFFmpeg(nil)()
		require.NoError(t, err)
		assert.Equal(t, binPath, got)
	})
}

func TestScanDirectory_FailuresAndProfile(t *testing.T) {
	t.Run("workflow failure", func(t *testing.T) {
		root := t.TempDir()
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories, cfg.Matching.RegexEnabled, cfg.Matching.RegexPattern = []string{root}, true, "["
		rec := postJSON(t, newTestRouter(http.MethodPost, "/scan", scanDirectory(testkit.GetTestRuntime(newTestDepsFromConfig(cfg)))), "/scan", contracts.ScanRequest{Path: root, Recursive: true})
		require.Equal(t, 500, rec.Code)
		require.Contains(t, rec.Body.String(), "workflow factory not available")
		require.NotContains(t, rec.Body.String(), `"files":`)
	})
	t.Run("cancelled walk", func(t *testing.T) {
		root := t.TempDir()
		for i := range 105 {
			require.NoError(t, os.WriteFile(filepath.Join(root, fmt.Sprintf("ABC-%03d.mp4", i)), nil, 0o600))
		}
		body, _ := json.Marshal(contracts.ScanRequest{Path: root, Recursive: true})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		req := httptest.NewRequest(http.MethodPost, "/scan", bytes.NewReader(body)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		newTestRouter(http.MethodPost, "/scan", scanDirectory(newFileRT(root))).ServeHTTP(rec, req)
		require.Equal(t, 503, rec.Code)
		require.Contains(t, rec.Body.String(), "scan operation timed out")
		require.NotContains(t, rec.Body.String(), `"files":`)
		entries, err := os.ReadDir(root)
		require.NoError(t, err)
		require.Len(t, entries, 105)
	})
	t.Run("profile matching", func(t *testing.T) {
		scanDir := t.TempDir()
		writeFiles(t, scanDir, []byte("video"), "custom_tag_999.custom")
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories, cfg.Matching.Extensions, cfg.Matching.RegexEnabled = []string{scanDir}, []string{".mp4"}, false
		deps := testkit.CreateTestDeps(t, cfg, "")
		exts, on, pat := []string{".custom"}, true, `(custom_tag_\d+)`
		m, err := profile.EncodeModel(&profile.Profile{
			ID: "prof-scan", Slug: "custom-scan", Name: "Custom Scan",
			Overrides: profile.ProfileOverrides{Matching: &profile.MatchingOverride{Extensions: &exts, RegexEnabled: &on, RegexPattern: &pat}},
		})
		require.NoError(t, err)
		require.NoError(t, deps.Repos.ProfileRepo.Create(t.Context(), m))
		require.NoError(t, deps.Repos.ProfileRepo.Create(t.Context(), &models.Profile{ID: "prof-scan-corrupt", Slug: "scan-corrupt", Name: "Scan Corrupt", Overrides: "{bad"}))
		router := newTestRouter(http.MethodPost, "/scan", scanDirectory(testkit.GetTestRuntime(deps)))
		assert.Equal(t, 0, decodeJSON[contracts.ScanResponse](t, postJSON(t, router, "/scan", contracts.ScanRequest{Path: scanDir})).Count)
		wProf := postJSON(t, router, "/scan", contracts.ScanRequest{Path: scanDir, ProfileID: "custom-scan"})
		require.Equal(t, 200, wProf.Code, wProf.Body.String())
		prof := decodeJSON[contracts.ScanResponse](t, wProf)
		require.Equal(t, 1, prof.Count)
		assert.True(t, prof.Files[0].Matched)
		assert.Equal(t, "CUSTOM_TAG_999", prof.Files[0].MovieID)
		assert.Equal(t, 404, postJSON(t, router, "/scan", contracts.ScanRequest{Path: scanDir, ProfileID: "missing-profile"}).Code)
		assert.Equal(t, 400, postJSON(t, router, "/scan", contracts.ScanRequest{Path: scanDir, ProfileID: "scan-corrupt"}).Code)
	})
}

type ffmpegCall struct {
	args  []string
	stdin bool
}

type thumbFixture struct {
	library, tempDir string
	router           *gin.Engine
	thumb            *thumbnailer
	calls            []ffmpegCall
}

func newThumbFixture(t *testing.T) *thumbFixture {
	t.Helper()
	f := &thumbFixture{library: t.TempDir(), tempDir: t.TempDir(), thumb: newThumbnailer()}
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories, cfg.System.TempDir = []string{f.library}, f.tempDir
	f.thumb.findFFmpeg = func() (string, error) { return "ffmpeg", nil }
	f.thumb.probeDuration = func(context.Context, string) float64 { return 100 }
	f.thumb.runFFmpeg = func(_ context.Context, _ string, args []string, stdin *os.File) ([]byte, error) {
		f.calls = append(f.calls, ffmpegCall{args: args, stdin: stdin != nil})
		return []byte("\xff\xd8\xff\xe0frame"), nil
	}
	f.router = newTestRouter(http.MethodGet, "/thumb", f.thumb.handler(testkit.GetTestRuntime(newTestDepsFromConfig(cfg))))
	return f
}

func (f *thumbFixture) get(path, size string, headers ...string) *httptest.ResponseRecorder {
	q := url.Values{}
	if path != "" {
		q.Set("path", path)
	}
	if size != "" {
		q.Set("size", size)
	}
	req := httptest.NewRequest(http.MethodGet, "/thumb?"+q.Encode(), nil)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w
}

func writePNG(t *testing.T, path string, w, h int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := range w {
		for y := range h {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 128, 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	require.NoError(t, os.WriteFile(path, buf.Bytes(), 0o644))
}

func seekArg(args []string) string {
	for i, a := range args {
		if a == "-ss" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func TestServeThumbnail_ImagesAndValidation(t *testing.T) {
	f := newThumbFixture(t)
	src := filepath.Join(f.library, "cover.png")
	writePNG(t, src, 800, 600)
	w := f.get(src, "128")
	require.Equal(t, 200, w.Code, w.Body.String())
	assert.Equal(t, "image/jpeg", w.Header().Get("Content-Type"))
	assert.Equal(t, "private, max-age=86400", w.Header().Get("Cache-Control"))
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(w.Body.Bytes()))
	require.NoError(t, err)
	assert.Equal(t, 128, cfg.Width)
	assert.Equal(t, 96, cfg.Height)
	cached, err := filepath.Glob(filepath.Join(f.tempDir, "image-cache", thumbnailCacheShard, "*.jpg"))
	require.NoError(t, err)
	require.Len(t, cached, 1)
	require.NoError(t, os.WriteFile(cached[0], []byte("\xff\xd8\xff\xe0cached"), 0o644))
	assert.Equal(t, "\xff\xd8\xff\xe0cached", f.get(src, "128").Body.String())
	require.NotEmpty(t, w.Header().Get("ETag"))
	assert.Equal(t, 304, f.get(src, "128", "If-None-Match", w.Header().Get("ETag")).Code)

	tiny := filepath.Join(f.library, "tiny.png")
	writePNG(t, tiny, 40, 30)
	wt := f.get(tiny, "")
	require.Equal(t, 200, wt.Code)
	assert.Equal(t, "image/png", wt.Header().Get("Content-Type"))
	orig, err := os.ReadFile(tiny)
	require.NoError(t, err)
	assert.Equal(t, orig, wt.Body.Bytes())

	outside := t.TempDir()
	writePNG(t, filepath.Join(outside, "secret.png"), 10, 10)
	writeFiles(t, f.library, []byte("x"), "notes.txt", "broken.jpg")
	mkdirs(t, f.library, "folder.jpg")
	for _, tc := range []struct {
		name, path string
		want       int
	}{
		{"missing", "", 400}, {"root", string(filepath.Separator), 400}, {"dir", f.library + string(filepath.Separator), 404},
		{"ext", filepath.Join(f.library, "notes.txt"), 404}, {"absent", filepath.Join(f.library, "missing.jpg"), 404},
		{"dir jpg", filepath.Join(f.library, "folder.jpg"), 404}, {"broken", filepath.Join(f.library, "broken.jpg"), 404},
		{"outside", filepath.Join(outside, "secret.png"), 403},
		{"traversal", filepath.Join(f.library, "..", filepath.Base(outside), "secret.png"), 403},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, f.get(tc.path, "").Code) })
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(f.library, "leak.png")
		require.NoError(t, os.Symlink(filepath.Join(outside, "secret.png"), link))
		assert.Equal(t, 404, f.get(link, "").Code)
		if os.Geteuid() != 0 {
			locked := filepath.Join(f.library, "locked")
			mkdirs(t, f.library, "locked")
			writePNG(t, filepath.Join(locked, "a.png"), 10, 10)
			require.NoError(t, os.Chmod(locked, 0))
			t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
			assert.Equal(t, 404, f.get(filepath.Join(locked, "a.png"), "").Code)
		}
	}
}

func TestServeThumbnail_Video(t *testing.T) {
	f := newThumbFixture(t)
	src := filepath.Join(f.library, "ABC-123.mp4")
	writeFiles(t, f.library, []byte("video"), "ABC-123.mp4")
	w := f.get(src, "200")
	require.Equal(t, 200, w.Code, w.Body.String())
	assert.Equal(t, "image/jpeg", w.Header().Get("Content-Type"))
	require.Len(t, f.calls, 1)
	assert.Equal(t, "10.00", seekArg(f.calls[0].args))
	assert.Contains(t, strings.Join(f.calls[0].args, " "), "scale=200:200:force_original_aspect_ratio=decrease")
	if runtime.GOOS != "windows" {
		assert.True(t, f.calls[0].stdin)
		assert.Contains(t, f.calls[0].args, "/dev/stdin")
	}
	require.Equal(t, 200, f.get(src, "200").Code)
	assert.Len(t, f.calls, 1)

	for _, tc := range []struct {
		name  string
		setup func(*thumbFixture)
		want  int
		check func(*testing.T, *thumbFixture)
	}{
		{"unknown dur", func(fx *thumbFixture) { fx.thumb.probeDuration = func(context.Context, string) float64 { return 0 } }, 200, func(t *testing.T, fx *thumbFixture) { assert.Equal(t, "30.00", seekArg(fx.calls[0].args)) }},
		{"short retry", func(fx *thumbFixture) {
			fx.thumb.runFFmpeg = func(_ context.Context, _ string, args []string, _ *os.File) ([]byte, error) {
				fx.calls = append(fx.calls, ffmpegCall{args: args})
				if seekArg(args) != "0.00" {
					return nil, nil
				}
				return []byte("\xff\xd8\xff\xe0first"), nil
			}
		}, 200, func(t *testing.T, fx *thumbFixture) {
			require.Len(t, fx.calls, 2)
			assert.Equal(t, "0.00", seekArg(fx.calls[1].args))
		}},
		{"ffmpeg err", func(fx *thumbFixture) {
			fx.thumb.runFFmpeg = func(context.Context, string, []string, *os.File) ([]byte, error) { return nil, errors.New("boom") }
		}, 404, nil},
		{"empty out", func(fx *thumbFixture) {
			fx.thumb.runFFmpeg = func(context.Context, string, []string, *os.File) ([]byte, error) { return nil, nil }
		}, 404, nil},
		{"no ffmpeg", func(fx *thumbFixture) {
			fx.thumb.findFFmpeg = func() (string, error) { return "", errFFmpegNotFound }
		}, 404, func(t *testing.T, fx *thumbFixture) { assert.Empty(t, fx.calls) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newThumbFixture(t)
			tc.setup(fx)
			writeFiles(t, fx.library, []byte("video"), "v.mp4")
			assert.Equal(t, tc.want, fx.get(filepath.Join(fx.library, "v.mp4"), "").Code)
			if tc.check != nil {
				tc.check(t, fx)
			}
		})
	}
}

func TestThumbnailInternals(t *testing.T) {
	t.Run("slots and lookup", func(t *testing.T) {
		slots := make(chan struct{}, 1)
		rel, err := acquire(context.Background(), slots)
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		_, err = acquire(ctx, slots)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		rel()
		rel, err = acquire(context.Background(), slots)
		require.NoError(t, err)
		rel()

		find := lookupFFmpeg(ffmpegFallbackPaths)
		p1, e1 := find()
		p2, e2 := find()
		assert.Equal(t, p1, p2)
		assert.Equal(t, e1, e2)
		t.Setenv("PATH", "")
		dir := t.TempDir()
		asDir, fake := filepath.Join(dir, "dir"), filepath.Join(dir, "ffmpeg")
		mkdirs(t, dir, "dir")
		writeFiles(t, dir, []byte("bin"), "ffmpeg")
		got, err := lookupFFmpeg([]string{filepath.Join(dir, "missing"), asDir, fake})()
		require.NoError(t, err)
		assert.Equal(t, fake, got)
		_, err = lookupFFmpeg([]string{filepath.Join(dir, "missing"), asDir})()
		assert.ErrorIs(t, err, errFFmpegNotFound)
	})
	t.Run("probe and image errors", func(t *testing.T) {
		le := binary.LittleEndian
		avih := make([]byte, 56)
		le.PutUint32(avih[0:], 40000)
		le.PutUint32(avih[16:], 250)
		le.PutUint32(avih[24:], 1)
		le.PutUint32(avih[32:], 320)
		le.PutUint32(avih[36:], 180)
		hdrl := slices.Concat([]byte("hdrlavih"), le.AppendUint32(nil, 56), avih)
		body := slices.Concat([]byte("AVI LIST"), le.AppendUint32(nil, uint32(len(hdrl))), hdrl)
		avi := filepath.Join(t.TempDir(), "clip.avi")
		require.NoError(t, os.WriteFile(avi, slices.Concat([]byte("RIFF"), le.AppendUint32(nil, uint32(len(body))), body), 0o644))
		assert.InDelta(t, 10.0, probeVideoDuration(context.Background(), avi), 0.01)
		assert.Zero(t, probeVideoDuration(context.Background(), filepath.Join(t.TempDir(), "missing.mp4")))

		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := (&thumbnailer{imageSlots: make(chan struct{})}).imageThumbnail(canceled, strings.NewReader("x"), 128)
		assert.ErrorIs(t, err, context.Canceled)
		th := newThumbnailer()
		_, err = th.imageThumbnail(context.Background(), iotest.ErrReader(errors.New("disk gone")), 128)
		assert.ErrorContains(t, err, "read image: disk gone")
		_, err = th.imageThumbnail(context.Background(), io.LimitReader(zeroReader{}, thumbnailMaxImageBytes+1), 128)
		assert.ErrorContains(t, err, "image exceeds")
	})
	t.Run("video input and failures", func(t *testing.T) {
		openVideo := func(t *testing.T, f *thumbFixture) (*os.File, string) {
			writeFiles(t, f.library, []byte("video"), "v.mp4")
			src := filepath.Join(f.library, "v.mp4")
			file, err := os.Open(src)
			require.NoError(t, err)
			t.Cleanup(func() { _ = file.Close() })
			return file, src
		}
		f := newThumbFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		attempts := 0
		f.thumb.runFFmpeg = func(context.Context, string, []string, *os.File) ([]byte, error) {
			attempts++
			cancel()
			return nil, errors.New("killed")
		}
		file, src := openVideo(t, f)
		_, err := f.thumb.videoThumbnail(ctx, file, src, 128)
		assert.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, 1, attempts)

		fBusy := newThumbFixture(t)
		fBusy.thumb.videoSlots = make(chan struct{})
		file2, src2 := openVideo(t, fBusy)
		c2, cancel2 := context.WithCancel(context.Background())
		cancel2()
		_, err = fBusy.thumb.videoThumbnail(c2, file2, src2, 128)
		assert.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, fBusy.calls)

		prev := videoInputFromStdin
		t.Cleanup(func() { videoInputFromStdin = prev })
		videoInputFromStdin = true
		fRewind := newThumbFixture(t)
		file3, src3 := openVideo(t, fRewind)
		require.NoError(t, file3.Close())
		_, err = fRewind.thumb.videoThumbnail(context.Background(), file3, src3, 128)
		assert.ErrorContains(t, err, "rewind video")

		videoInputFromStdin = false
		fPath := newThumbFixture(t)
		file4, src4 := openVideo(t, fPath)
		out, err := fPath.thumb.videoThumbnail(context.Background(), file4, src4, 128)
		require.NoError(t, err)
		assert.NotEmpty(t, out)
		assert.False(t, fPath.calls[0].stdin)
		assert.Contains(t, fPath.calls[0].args, src4)
	})
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

type faultFs struct {
	afero.Fs
	failMkdir, failOpen               string
	failCreate, failWrite, failRename bool
}
type failingWriteFile struct{ afero.File }

func (failingWriteFile) Write([]byte) (int, error) { return 0, errors.New("disk full") }
func (fs *faultFs) MkdirAll(p string, perm os.FileMode) error {
	if p == fs.failMkdir {
		return errors.New("mkdir denied")
	}
	return fs.Fs.MkdirAll(p, perm)
}
func (fs *faultFs) Open(name string) (afero.File, error) {
	if name == fs.failOpen {
		return nil, errors.New("open denied")
	}
	return fs.Fs.Open(name)
}
func (fs *faultFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if fs.failCreate {
		return nil, errors.New("create denied")
	}
	f, err := fs.Fs.OpenFile(name, flag, perm)
	if err == nil && fs.failWrite {
		return failingWriteFile{f}, nil
	}
	return f, err
}
func (fs *faultFs) Rename(o, n string) error {
	if fs.failRename {
		return errors.New("rename denied")
	}
	return fs.Fs.Rename(o, n)
}

func TestWriteThumbnailCache(t *testing.T) {
	tempDir := filepath.FromSlash("/tmp-cache")
	cacheRoot := filepath.Join(tempDir, "image-cache")
	shard := filepath.Join(cacheRoot, thumbnailCacheShard)
	cachePath := filepath.Join(shard, "k.jpg")
	for _, tc := range []struct {
		name string
		fs   func(afero.Fs) *faultFs
	}{
		{"staging", func(b afero.Fs) *faultFs { return &faultFs{Fs: b, failMkdir: filepath.Join(cacheRoot, ".tmp")} }},
		{"shard", func(b afero.Fs) *faultFs { return &faultFs{Fs: b, failMkdir: shard} }},
		{"create", func(b afero.Fs) *faultFs { return &faultFs{Fs: b, failCreate: true} }},
		{"write", func(b afero.Fs) *faultFs { return &faultFs{Fs: b, failWrite: true} }},
		{"rename", func(b afero.Fs) *faultFs { return &faultFs{Fs: b, failRename: true} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := afero.NewMemMapFs()
			newThumbnailer().writeCache(tc.fs(base), &core.TempNarrowConfig{TempDir: tempDir}, cachePath, []byte("jpeg"))
			ex, err := afero.Exists(base, cachePath)
			require.NoError(t, err)
			assert.False(t, ex)
			staged, _ := afero.ReadDir(base, filepath.Join(cacheRoot, ".tmp"))
			assert.Empty(t, staged)
		})
	}
	base := afero.NewMemMapFs()
	newThumbnailer().writeCache(base, &core.TempNarrowConfig{}, cachePath, []byte("jpeg"))
	entries, _ := afero.ReadDir(base, "/")
	assert.Empty(t, entries)

	checkEvict := func(fs afero.Fs, limitMB int, wantOld bool, failOpen string) {
		old := filepath.Join(shard, "old.jpg")
		require.NoError(t, afero.WriteFile(fs, old, make([]byte, 2<<20), 0o644))
		th := newThumbnailer()
		th.writes.Store(thumbnailEvictEveryWrite - 1)
		var target afero.Fs = fs
		if failOpen != "" {
			target = &faultFs{Fs: fs, failOpen: failOpen}
		}
		th.writeCache(target, &core.TempNarrowConfig{TempDir: tempDir, ImageCacheMaxSizeMB: limitMB}, filepath.Join(shard, "new.jpg"), []byte("jpeg"))
		ex, _ := afero.Exists(fs, old)
		assert.Equal(t, wantOld, ex)
		ex, _ = afero.Exists(fs, filepath.Join(shard, "new.jpg"))
		assert.True(t, ex)
	}
	checkEvict(afero.NewMemMapFs(), 1, false, "")
	checkEvict(afero.NewMemMapFs(), 0, true, "")
	checkEvict(afero.NewMemMapFs(), 1, true, cacheRoot)
}

func TestRunFFmpegProcess(t *testing.T) {
	switch os.Getenv("THUMBNAIL_FAKE_FFMPEG") {
	case "echo":
		_, _ = io.Copy(os.Stdout, os.Stdin)
		os.Exit(0)
	case "fail":
		_, _ = os.Stderr.WriteString("bad input\n")
		os.Exit(1)
	}
	exe, err := os.Executable()
	require.NoError(t, err)
	args := []string{"-test.run=^TestRunFFmpegProcess$"}
	src := filepath.Join(t.TempDir(), "in.mp4")
	require.NoError(t, os.WriteFile(src, []byte("frame-bytes"), 0o644))
	stdin, err := os.Open(src)
	require.NoError(t, err)
	defer func() { _ = stdin.Close() }()
	t.Setenv("THUMBNAIL_FAKE_FFMPEG", "echo")
	out, err := runFFmpegProcess(context.Background(), exe, args, stdin)
	require.NoError(t, err)
	assert.Equal(t, "frame-bytes", string(out))
	t.Setenv("THUMBNAIL_FAKE_FFMPEG", "fail")
	_, err = runFFmpegProcess(context.Background(), exe, args, nil)
	assert.ErrorContains(t, err, "bad input")
}
