package file

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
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

func TestScanDirectory_PathTraversalPrevention(t *testing.T) {
	tempDir := t.TempDir()
	cfg := &config.Config{
		API:      config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{tempDir}}},
		Matching: config.MatchingConfig{RegexEnabled: false},
	}
	router := newTestRouter(http.MethodPost, "/scan", scanDirectory(testkit.GetTestRuntime(newTestDepsFromConfig(cfg))))
	tests := []struct {
		name             string
		path             string
		expectedStatus   int
		acceptedStatuses []int
		acceptedErrors   []string
		skipOS           string
	}{
		{"valid temp directory", tempDir, 200, nil, nil, ""},
		{"path traversal with ../ - should block", filepath.Join(tempDir, "../../../etc"), 0, []int{400, 403}, []string{"does not exist", "access denied"}, ""},
		{"nonexistent path", "/nonexistent/path/12345", 0, []int{400, 403}, []string{"does not exist", "access denied"}, ""},
		{"/dev is blocked", "/dev", 403, nil, []string{"outside allowed directories", "system directory"}, "windows"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.skipOS == runtime.GOOS {
				t.Skipf("Skipping on %s", runtime.GOOS)
			}
			w := postJSON(t, router, "/scan", contracts.ScanRequest{Path: tt.path})
			if len(tt.acceptedStatuses) > 0 {
				assert.Contains(t, tt.acceptedStatuses, w.Code, "body=%s", w.Body.String())
			} else {
				assert.Equal(t, tt.expectedStatus, w.Code, "body=%s", w.Body.String())
			}
			if len(tt.acceptedErrors) > 0 {
				matched := slices.ContainsFunc(tt.acceptedErrors, func(s string) bool { return strings.Contains(w.Body.String(), s) })
				assert.True(t, matched, "expected one of %v, got: %s", tt.acceptedErrors, w.Body.String())
			}
		})
	}
}

func TestGetCurrentWorkingDirectory(t *testing.T) {
	expectedCwd, _ := os.Getwd()
	home, _ := os.UserHomeDir()
	cases := []struct {
		name    string
		allowed []string
		getwd   func() (string, error)
		status  int
		want    string
		skip    bool
	}{
		{"returns os.Getwd when no allowed directories configured", []string{}, nil, 200, expectedCwd, false},
		{"returns first allowed directory when configured", []string{"/media", "/data"}, nil, 200, "/media", false},
		{"returns empty path when working directory is root", []string{}, func() (string, error) { return "/", nil }, 200, "", false},
		{"home cwd returns empty", []string{}, func() (string, error) { return home, nil }, 200, "", home == ""},
		{"returns 500 when working directory cannot be resolved", []string{}, func() (string, error) { return "", errors.New("getwd: no such directory") }, 500, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skip {
				t.Skip("could not resolve home dir")
			}
			if tc.getwd != nil {
				orig := osGetwd
				t.Cleanup(func() { osGetwd = orig })
				osGetwd = tc.getwd
			}
			cfg := config.DefaultConfig(nil, nil)
			cfg.API.Security.AllowedDirectories = tc.allowed
			router := newTestRouter(http.MethodGet, "/cwd", getCurrentWorkingDirectory(testkit.GetTestRuntime(newTestDepsFromConfig(cfg))))
			w := performRequest(router, http.MethodGet, "/cwd", nil)
			assert.Equal(t, tc.status, w.Code)
			if tc.status == http.StatusOK {
				var resp map[string]string
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
				assert.Equal(t, tc.want, resp["path"])
			}
		})
	}
}

func TestBrowseDirectory_ConfigureAndParent(t *testing.T) {
	tempDir := t.TempDir()
	subDir := filepath.Join(tempDir, "subdir")
	require.NoError(t, os.Mkdir(subDir, 0755))
	home := os.TempDir()
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		home = h
	}
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{tempDir}
	router := newTestRouter(http.MethodPost, "/browse", browseDirectory(testkit.GetTestRuntime(newTestDepsFromConfig(cfg))))

	for _, tc := range []struct {
		name   string
		path   string
		wantOK bool
	}{
		{"temp root outside allowlist", os.TempDir(), true},
		{"home outside allowlist", home, true},
		{"traversal resolves to parent", filepath.Join(tempDir, ".."), true},
		{"dev is denied by denylist", "/dev", false},
		{"non-existent path errors", filepath.Join(tempDir, "no-such-dir"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := doBrowse(t, router, tc.path, "configure")
			if tc.wantOK {
				assert.Equal(t, 200, w.Code, "body=%s", w.Body.String())
			} else {
				assert.NotEqual(t, 200, w.Code, "path=%q", tc.path)
			}
		})
	}

	w := doBrowse(t, router, subDir, "")
	require.Equal(t, 200, w.Code)
	var resp contracts.BrowseResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	resolvedSub, err := filepath.EvalSymlinks(subDir)
	require.NoError(t, err)
	resolvedTemp, err := filepath.EvalSymlinks(tempDir)
	require.NoError(t, err)
	assert.Equal(t, resolvedSub, resp.CurrentPath)
	assert.Equal(t, resolvedTemp, resp.ParentPath)
}

func TestAutocompletePath(t *testing.T) {
	tempDir := t.TempDir()
	for _, d := range []string{"archive", "unsorted", "unsorted-4k", filepath.Join("unsorted", "incoming"), filepath.Join("unsorted", "processed")} {
		require.NoError(t, os.MkdirAll(filepath.Join(tempDir, d), 0755))
	}
	for _, f := range []string{"unsorted.txt", filepath.Join("unsorted", "video.mp4")} {
		require.NoError(t, os.WriteFile(filepath.Join(tempDir, f), []byte("test"), 0644))
	}
	canonical, err := filepath.EvalSymlinks(tempDir)
	require.NoError(t, err)
	canonicalParent, err := filepath.EvalSymlinks(filepath.Dir(tempDir))
	require.NoError(t, err)
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{tempDir}
	router := newTestRouter(http.MethodPost, "/browse/autocomplete", autocompletePath(testkit.GetTestRuntime(newTestDepsFromConfig(cfg))))

	for _, tc := range []struct {
		name     string
		req      contracts.PathAutocompleteRequest
		wantBase string
		want     []string
	}{
		{"matches partial final segment", contracts.PathAutocompleteRequest{Path: filepath.Join(tempDir, "uns"), Limit: 10}, canonical, []string{"unsorted", "unsorted-4k"}},
		{"trailing separator lists child directories only", contracts.PathAutocompleteRequest{Path: filepath.Join(tempDir, "unsorted") + string(os.PathSeparator)}, filepath.Join(canonical, "unsorted"), []string{"incoming", "processed"}},
		{"path traversal resolved", contracts.PathAutocompleteRequest{Path: filepath.Join(tempDir, "..", "etc"), Scope: "configure"}, canonicalParent, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := postJSON(t, router, "/browse/autocomplete", tc.req)
			require.Equal(t, 200, w.Code, w.Body.String())
			var resp contracts.PathAutocompleteResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			assert.Equal(t, tc.wantBase, resp.BasePath)
			if tc.want != nil {
				require.Len(t, resp.Suggestions, len(tc.want))
				for i, name := range tc.want {
					assert.Equal(t, name, resp.Suggestions[i].Name)
					assert.Equal(t, filepath.Join(tc.wantBase, name), resp.Suggestions[i].Path)
				}
			}
		})
	}
}

func TestScanDirectory_RecursiveAndFilter(t *testing.T) {
	tempDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "IPX-001.mp4"), []byte("test"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "ABC-001.mp4"), []byte("test"), 0644))
	for _, sub := range []struct{ dir, file string }{{"IPX-folder", "IPX-002.mp4"}, {"OTHER-folder", "IPX-003.mp4"}} {
		require.NoError(t, os.MkdirAll(filepath.Join(tempDir, sub.dir), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(tempDir, sub.dir, sub.file), []byte("test"), 0644))
	}
	cfg := &config.Config{
		API:      config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{tempDir}, ScanTimeoutSeconds: 30, MaxFilesPerScan: 1000}},
		Matching: config.MatchingConfig{Extensions: []string{".mp4", ".mkv"}},
	}
	router := newTestRouter(http.MethodPost, "/scan", scanDirectory(testkit.GetTestRuntime(testkit.CreateTestDeps(t, cfg, ""))))

	for _, tc := range []struct {
		name   string
		req    contracts.ScanRequest
		want   []string
		absent []string
	}{
		{"non-recursive root only", contracts.ScanRequest{Path: tempDir}, []string{"IPX-001.mp4", "ABC-001.mp4"}, []string{"IPX-002.mp4", "IPX-003.mp4"}},
		{"recursive all files", contracts.ScanRequest{Path: tempDir, Recursive: true}, []string{"IPX-001.mp4", "ABC-001.mp4", "IPX-002.mp4", "IPX-003.mp4"}, nil},
		{"recursive with filter", contracts.ScanRequest{Path: tempDir, Recursive: true, Filter: "IPX"}, []string{"IPX-001.mp4", "IPX-002.mp4", "IPX-003.mp4"}, []string{"ABC-001.mp4"}},
		{"filter case insensitive", contracts.ScanRequest{Path: tempDir, Recursive: true, Filter: "ipx"}, []string{"IPX-001.mp4", "IPX-002.mp4", "IPX-003.mp4"}, []string{"ABC-001.mp4"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := postJSON(t, router, "/scan", tc.req)
			require.Equal(t, 200, w.Code)
			var resp contracts.ScanResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			assert.Equal(t, len(tc.want), resp.Count)
			paths := make([]string, len(resp.Files))
			for i, f := range resp.Files {
				paths[i] = f.Path
			}
			for _, p := range tc.want {
				assert.True(t, containsPath(paths, p), "missing %s", p)
			}
			for _, p := range tc.absent {
				assert.False(t, containsPath(paths, p), "unexpected %s", p)
			}
		})
	}
}

func TestPathHelpersAndInvalidJSON(t *testing.T) {
	for path, want := range map[string]bool{"/": true, `C:\`: true, "C:/": true, `D:\`: true, "/home": false, "": false, ".": false} {
		assert.Equal(t, want, isRootPath(path), "path=%q", path)
	}

	t.Run("home dir unresolvable", func(t *testing.T) {
		orig := osUserHomeDir
		t.Cleanup(func() { osUserHomeDir = orig })
		osUserHomeDir = func() (string, error) { return "", errors.New("home: unresolvable") }
		assert.True(t, isHomeDirectory("/any/path"))
	})

	t.Run("home dir symlink alias", func(t *testing.T) {
		home, _ := os.UserHomeDir()
		if home == "" {
			t.Skip("could not resolve home dir")
		}
		link := filepath.Join(t.TempDir(), "home_link")
		require.NoError(t, os.Symlink(home, link))
		assert.True(t, isHomeDirectory(link))
	})

	t.Run("home dir missing path comparison", func(t *testing.T) {
		root := t.TempDir()
		home := filepath.Join(root, "missing-home")
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		require.True(t, isHomeDirectory(home))
		require.False(t, isHomeDirectory(filepath.Join(root, "other-missing-path")))
	})

	t.Run("resolve autocomplete base path", func(t *testing.T) {
		base, frag, err := resolveAutocompleteBasePath("/home/use", &core.SecurityNarrowConfig{}, "")
		if err == nil {
			assert.Contains(t, base, "home")
			assert.Equal(t, "use", frag)
		}
	})

	t.Run("invalid json", func(t *testing.T) {
		rt := testkit.GetTestRuntime(newTestDepsFromConfig(config.DefaultConfig(nil, nil)))
		assert.Equal(t, http.StatusBadRequest, performJSONRequest(newTestRouter(http.MethodPost, "/scan", scanDirectory(rt)), http.MethodPost, "/scan", bytes.NewBufferString("invalid json")).Code)
		assert.Equal(t, http.StatusBadRequest, performJSONRequest(newTestRouter(http.MethodPost, "/browse", browseDirectory(rt)), http.MethodPost, "/browse", bytes.NewBufferString("invalid json")).Code)
	})

	t.Run("browse skips entry with stat error", func(t *testing.T) {
		dir := t.TempDir()
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories = []string{dir}
		r := newTestRouter(http.MethodPost, "/browse", browseDirectoryWithReadDir(testkit.GetTestRuntime(newTestDepsFromConfig(cfg)), func(*os.File, int) ([]os.DirEntry, error) {
			return []os.DirEntry{missingDirEntry{name: "vanished.txt"}}, nil
		}))
		w := doBrowse(t, r, dir, "")
		require.Equal(t, http.StatusOK, w.Code)
		var resp contracts.BrowseResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Empty(t, resp.Items)
	})
}

type missingDirEntry struct{ name string }

func (e missingDirEntry) Name() string               { return e.name }
func (e missingDirEntry) IsDir() bool                { return false }
func (e missingDirEntry) Type() os.FileMode          { return 0 }
func (e missingDirEntry) Info() (os.FileInfo, error) { return nil, os.ErrNotExist }

func TestBrowseSecurityModel(t *testing.T) {
	newRouter := func(t *testing.T, allowed []string) (*gin.Engine, string) {
		t.Helper()
		dir := t.TempDir()
		for _, sub := range []string{"videos", "movies"} {
			require.NoError(t, os.Mkdir(filepath.Join(dir, sub), 0755))
		}
		require.NoError(t, os.WriteFile(filepath.Join(dir, "readme.txt"), []byte("x"), 0644))
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories = allowed
		rt := testkit.GetTestRuntime(newTestDepsFromConfig(cfg))
		r := gin.New()
		r.POST("/browse", browseDirectory(rt))
		r.POST("/browse/autocomplete", autocompletePath(rt))
		return r, dir
	}
	canon := func(t *testing.T, p string) string {
		t.Helper()
		c, err := filepath.EvalSymlinks(p)
		require.NoError(t, err)
		return c
	}

	t.Run("configure scope browse", func(t *testing.T) {
		for _, allowed := range [][]string{nil, {"."}} {
			r, dir := newRouter(t, allowed)
			w := doBrowse(t, r, dir, "configure")
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var resp contracts.BrowseResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			assert.Equal(t, canon(t, dir), resp.CurrentPath)
			assert.Len(t, resp.Items, 3)
		}
	})

	t.Run("configure scope autocomplete", func(t *testing.T) {
		r, dir := newRouter(t, nil)
		w := doAutocomplete(t, r, dir+string(os.PathSeparator), "configure")
		require.Equal(t, http.StatusOK, w.Code)
		var resp contracts.PathAutocompleteResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		names := make([]string, len(resp.Suggestions))
		for i, s := range resp.Suggestions {
			names[i] = s.Name
		}
		assert.Contains(t, names, "videos")
		assert.Contains(t, names, "movies")
		assert.NotContains(t, names, "readme.txt")

		wf := doAutocomplete(t, r, filepath.Join(dir, "vi"), "configure")
		require.Equal(t, http.StatusOK, wf.Code)
		var rf contracts.PathAutocompleteResponse
		require.NoError(t, json.Unmarshal(wf.Body.Bytes(), &rf))
		require.Len(t, rf.Suggestions, 1)
		assert.Equal(t, "videos", rf.Suggestions[0].Name)
	})

	t.Run("operation scope enforcement", func(t *testing.T) {
		rEmpty, dir := newRouter(t, nil)
		assert.Equal(t, http.StatusForbidden, doBrowse(t, rEmpty, dir, "").Code)
		assert.Equal(t, http.StatusForbidden, doBrowse(t, rEmpty, "", "").Code)
		assert.Equal(t, http.StatusForbidden, doAutocomplete(t, rEmpty, dir+string(os.PathSeparator), "").Code)

		allowedDir := filepath.Join(dir, "videos")
		outsideDir := t.TempDir()
		rAllowed, _ := newRouter(t, []string{allowedDir})
		assert.Equal(t, http.StatusForbidden, doBrowse(t, rAllowed, outsideDir, "").Code)
		assert.Equal(t, http.StatusForbidden, doAutocomplete(t, rAllowed, filepath.Join(outsideDir, "frag"), "").Code)

		for _, p := range []string{allowedDir, ""} {
			w := doBrowse(t, rAllowed, p, "")
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var resp contracts.BrowseResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			assert.Equal(t, canon(t, allowedDir), canon(t, resp.CurrentPath))
		}
	})

	t.Run("denylist enforced in both scopes", func(t *testing.T) {
		if _, err := os.Stat("/proc"); err != nil {
			t.Skip("/proc not present on this platform")
		}
		r1, _ := newRouter(t, nil)
		assert.NotEqual(t, http.StatusOK, doBrowse(t, r1, "/proc", "configure").Code)
		r2, _ := newRouter(t, []string{"/"})
		assert.NotEqual(t, http.StatusOK, doBrowse(t, r2, "/proc", "").Code)
	})

	t.Run("empty path configure scope defaults", func(t *testing.T) {
		r, _ := newRouter(t, nil)
		t.Setenv("HOME", "")
		t.Setenv("USERPROFILE", "")
		assert.Equal(t, http.StatusOK, doBrowse(t, r, "", "configure").Code)

		homeDir := t.TempDir()
		t.Setenv("HOME", homeDir)
		t.Setenv("USERPROFILE", homeDir)
		w := doBrowse(t, r, "", "configure")
		require.Equal(t, http.StatusOK, w.Code)
		var resp contracts.BrowseResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, canon(t, homeDir), canon(t, resp.CurrentPath))
	})
}

func TestAutocompleteCurrentDirectory(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	cwd := filepath.Join(root, "allowed")
	for _, p := range []string{filepath.Join(cwd, "inside"), filepath.Join(root, "sibling")} {
		require.NoError(t, os.MkdirAll(p, 0700))
	}
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "file.txt"), []byte("not a directory"), 0600))
	t.Chdir(cwd)

	for _, tc := range []struct {
		name        string
		scope       string
		allow, deny []string
		status      int
	}{
		{"operation narrow allowlist", "", []string{cwd}, nil, http.StatusOK},
		{"operation broad allowlist", "", []string{root}, nil, http.StatusOK},
		{"operation empty allowlist", "", nil, nil, http.StatusForbidden},
		{"operation outside allowlist", "", []string{filepath.Join(root, "sibling")}, nil, http.StatusForbidden},
		{"configure empty allowlist", "configure", nil, nil, http.StatusOK},
		{"configure outside allowlist", "configure", []string{filepath.Join(root, "sibling")}, nil, http.StatusOK},
		{"operation denied directory", "", []string{cwd}, []string{cwd}, http.StatusForbidden},
		{"configure denied directory", "configure", nil, []string{cwd}, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig(nil, nil)
			cfg.API.Security.AllowedDirectories = tc.allow
			cfg.API.Security.DeniedDirectories = tc.deny
			router := gin.New()
			RegisterRoutes(router.Group("/api/v1"), testkit.GetTestRuntime(newTestDepsFromConfig(cfg)))
			for _, input := range []string{".", "./", "./.", "inside/..", " ./inside/../. "} {
				t.Run(input, func(t *testing.T) {
					w := requestCurrentDirectoryAutocomplete(t, router, input, tc.scope)
					require.Equal(t, tc.status, w.Code, w.Body.String())
					if tc.status != http.StatusOK {
						var failure contracts.ErrorResponse
						require.NoError(t, json.Unmarshal(w.Body.Bytes(), &failure))
						require.NotEmpty(t, failure.Error)
						return
					}
					var result contracts.PathAutocompleteResponse
					require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
					require.Equal(t, input, result.InputPath)
					require.Equal(t, cwd, result.BasePath)
					require.Equal(t, []contracts.PathAutocompleteSuggestion{{Name: "inside", Path: filepath.Join(cwd, "inside"), IsDir: true}}, result.Suggestions)
				})
			}
		})
	}
}

func TestAutocompleteCurrentDirectoryPreservesPrefixCompletion(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	for _, name := range []string{"inside", "incoming", "other"} {
		require.NoError(t, os.Mkdir(filepath.Join(root, name), 0700))
	}
	t.Chdir(root)
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{root}
	router := gin.New()
	RegisterRoutes(router.Group("/api/v1"), testkit.GetTestRuntime(newTestDepsFromConfig(cfg)))
	for _, input := range []string{"in", "./in", "inside/../in", filepath.Join(root, "in")} {
		t.Run(input, func(t *testing.T) {
			w := requestCurrentDirectoryAutocomplete(t, router, input, "")
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var result contracts.PathAutocompleteResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
			require.Equal(t, root, result.BasePath)
			require.Equal(t, []contracts.PathAutocompleteSuggestion{
				{Name: "incoming", Path: filepath.Join(root, "incoming"), IsDir: true},
				{Name: "inside", Path: filepath.Join(root, "inside"), IsDir: true},
			}, result.Suggestions)
		})
	}
	for _, input := range []string{"", "   "} {
		require.Equal(t, http.StatusBadRequest, requestCurrentDirectoryAutocomplete(t, router, input, "").Code)
	}
	require.Equal(t, http.StatusBadRequest, performJSONRequest(router, http.MethodPost, "/api/v1/browse/autocomplete", bytes.NewBufferString("{")).Code)
}

func TestAutocompleteDriveRelativePreservesEmptyFragment(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	cwd := filepath.Join(root, "allowed")
	for _, p := range []string{cwd, filepath.Join(root, "sibling")} {
		require.NoError(t, os.Mkdir(p, 0700))
	}
	t.Chdir(cwd)
	volume := filepath.VolumeName(cwd)
	if len(volume) != 2 || volume[1] != ':' {
		t.Skip("drive-relative fixture requires a local drive, not a UNC temp root")
	}
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{root}
	router := gin.New()
	RegisterRoutes(router.Group("/api/v1"), testkit.GetTestRuntime(newTestDepsFromConfig(cfg)))
	for _, input := range []string{volume, volume + "."} {
		t.Run(input, func(t *testing.T) {
			resolved, err := filepath.Abs(input)
			require.NoError(t, err)
			require.Equal(t, cwd, resolved)
			w := requestCurrentDirectoryAutocomplete(t, router, input, "")
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var result contracts.PathAutocompleteResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
			require.Equal(t, root, result.BasePath)
			require.Equal(t, []contracts.PathAutocompleteSuggestion{
				{Name: "allowed", Path: cwd, IsDir: true},
				{Name: "sibling", Path: filepath.Join(root, "sibling"), IsDir: true},
			}, result.Suggestions)
		})
	}
}

func TestAutocompleteUnreadableDirectoryAndPagination(t *testing.T) {
	t.Run("unreadable directory returns 500", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.Chmod(root, 0111))
		t.Cleanup(func() { require.NoError(t, os.Chmod(root, 0700)) })
		if _, err := os.ReadDir(root); !os.IsPermission(err) {
			t.Skip("host does not enforce directory read permissions")
		}
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories = []string{root}
		router := newTestRouter(http.MethodPost, "/autocomplete", autocompletePath(testkit.GetTestRuntime(newTestDepsFromConfig(cfg))))
		rec := postJSON(t, router, "/autocomplete", contracts.PathAutocompleteRequest{Path: root + string(os.PathSeparator)})
		require.Equal(t, http.StatusInternalServerError, rec.Code)
		require.NotContains(t, rec.Body.String(), `"suggestions":`)
	})

	t.Run("pagination", func(t *testing.T) {
		root, err := filepath.EvalSymlinks(t.TempDir())
		require.NoError(t, err)
		want := make([]contracts.PathAutocompleteSuggestion, 63)
		for i := range want {
			name := fmt.Sprintf("folder%02d", i)
			if i%2 == 1 {
				name = fmt.Sprintf("Folder%02d", i)
			}
			p := filepath.Join(root, name)
			require.NoError(t, os.Mkdir(p, 0700))
			want[i] = contracts.PathAutocompleteSuggestion{Name: name, Path: p, IsDir: true}
		}
		require.NoError(t, os.Mkdir(filepath.Join(root, "other"), 0700))
		require.NoError(t, os.WriteFile(filepath.Join(root, "folder.txt"), nil, 0600))
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories = []string{root}
		router := newTestRouter(http.MethodPost, "/autocomplete", autocompletePath(testkit.GetTestRuntime(newTestDepsFromConfig(cfg))))
		for _, tc := range []struct {
			name          string
			offset, limit int
			page          []contracts.PathAutocompleteSuggestion
		}{
			{"default", 0, 0, want[:25]},
			{"capped", 25, 100, want[25:50]},
			{"last", 50, 25, want[50:]},
			{"negative", -1, 2, want[:2]},
			{"end", 63, 25, want[63:]},
			{"huge", math.MaxInt, 25, want[63:]},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := postJSON(t, router, "/autocomplete", contracts.PathAutocompleteRequest{Path: filepath.Join(root, "fol"), Limit: tc.limit, Offset: tc.offset})
				require.Equal(t, http.StatusOK, rec.Code)
				var result contracts.PathAutocompleteResponse
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
				require.Equal(t, 63, result.Total)
				require.Equal(t, tc.page, result.Suggestions)
			})
		}
	})
}

func TestAPIFile_CoverageEdges(t *testing.T) {
	t.Run("deleted cwd fails autocomplete Abs", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows does not allow removing active working directory")
		}
		root := t.TempDir()
		t.Chdir(root)
		require.NoError(t, os.Remove(root))
		_, _, err := resolveAutocompleteBasePath("relative", &core.SecurityNarrowConfig{}, "configure")
		require.True(t, errors.Is(err, apperrors.ErrPathInvalid) || errors.Is(err, apperrors.ErrPathNotExist))
	})

	t.Run("lookupFFmpeg finds binary on PATH", func(t *testing.T) {
		binDir := t.TempDir()
		name := "ffmpeg"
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
	t.Run("workflow construction failure", func(t *testing.T) {
		root := t.TempDir()
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories = []string{root}
		cfg.Matching.RegexEnabled = true
		cfg.Matching.RegexPattern = "["
		router := newTestRouter(http.MethodPost, "/scan", scanDirectory(testkit.GetTestRuntime(newTestDepsFromConfig(cfg))))
		rec := postJSON(t, router, "/scan", contracts.ScanRequest{Path: root, Recursive: true})
		require.Equal(t, http.StatusInternalServerError, rec.Code)
		require.Contains(t, rec.Body.String(), "workflow factory not available")
		require.NotContains(t, rec.Body.String(), `"files":`)
	})

	t.Run("cancelled walk returns 503", func(t *testing.T) {
		root := t.TempDir()
		for i := range 105 {
			require.NoError(t, os.WriteFile(filepath.Join(root, fmt.Sprintf("ABC-%03d.mp4", i)), nil, 0600))
		}
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories = []string{root}
		body, err := json.Marshal(contracts.ScanRequest{Path: root, Recursive: true})
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		req := httptest.NewRequest(http.MethodPost, "/scan", bytes.NewReader(body)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		newTestRouter(http.MethodPost, "/scan", scanDirectory(testkit.GetTestRuntime(newTestDepsFromConfig(cfg)))).ServeHTTP(rec, req)
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		require.Contains(t, rec.Body.String(), "scan operation timed out")
		require.NotContains(t, rec.Body.String(), `"files":`)
		entries, err := os.ReadDir(root)
		require.NoError(t, err)
		require.Len(t, entries, 105)
	})

	t.Run("profile file matching and error cases", func(t *testing.T) {
		scanDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(scanDir, "custom_tag_999.custom"), []byte("video"), 0600))
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories = []string{scanDir}
		cfg.Matching.Extensions = []string{".mp4"}
		cfg.Matching.RegexEnabled = false
		deps := testkit.CreateTestDeps(t, cfg, "")
		exts := []string{".custom"}
		regexEnabled := true
		regexPattern := `(custom_tag_\d+)`
		m, err := profile.EncodeModel(&profile.Profile{
			ID:        "prof-scan",
			Slug:      "custom-scan",
			Name:      "Custom Scan",
			Overrides: profile.ProfileOverrides{Matching: &profile.MatchingOverride{Extensions: &exts, RegexEnabled: &regexEnabled, RegexPattern: &regexPattern}},
		})
		require.NoError(t, err)
		require.NoError(t, deps.Repos.ProfileRepo.Create(context.Background(), m))
		require.NoError(t, deps.Repos.ProfileRepo.Create(context.Background(), &models.Profile{ID: "prof-scan-corrupt", Slug: "scan-corrupt", Name: "Scan Corrupt", Overrides: "{bad"}))
		router := newTestRouter(http.MethodPost, "/scan", scanDirectory(testkit.GetTestRuntime(deps)))

		var defResp, profResp contracts.ScanResponse
		wDef := postJSON(t, router, "/scan", contracts.ScanRequest{Path: scanDir})
		require.Equal(t, http.StatusOK, wDef.Code, wDef.Body.String())
		require.NoError(t, json.Unmarshal(wDef.Body.Bytes(), &defResp))
		assert.Equal(t, 0, defResp.Count)

		wProf := postJSON(t, router, "/scan", contracts.ScanRequest{Path: scanDir, ProfileID: "custom-scan"})
		require.Equal(t, http.StatusOK, wProf.Code, wProf.Body.String())
		require.NoError(t, json.Unmarshal(wProf.Body.Bytes(), &profResp))
		require.Equal(t, 1, profResp.Count)
		assert.True(t, profResp.Files[0].Matched)
		assert.Equal(t, "CUSTOM_TAG_999", profResp.Files[0].MovieID)

		assert.Equal(t, http.StatusNotFound, postJSON(t, router, "/scan", contracts.ScanRequest{Path: scanDir, ProfileID: "missing-profile"}).Code)
		assert.Equal(t, http.StatusBadRequest, postJSON(t, router, "/scan", contracts.ScanRequest{Path: scanDir, ProfileID: "scan-corrupt"}).Code)
	})
}

func containsPath(paths []string, substr string) bool {
	return slices.ContainsFunc(paths, func(p string) bool { return strings.Contains(p, substr) })
}

func newTestDepsFromConfig(cfg *config.Config) *core.APIDeps {
	deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry()}}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	testkit.SetTestRuntime(deps, rt)
	return deps
}

func newTestRouter(method, path string, handler gin.HandlerFunc) *gin.Engine {
	router := gin.New()
	router.Handle(method, path, handler)
	return router
}

func performRequest(router http.Handler, method, target string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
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

func requestCurrentDirectoryAutocomplete(t *testing.T, router *gin.Engine, path, scope string) *httptest.ResponseRecorder {
	t.Helper()
	return postJSON(t, router, "/api/v1/browse/autocomplete", contracts.PathAutocompleteRequest{Path: path, Scope: scope})
}
