package genre

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func TestMain(m *testing.M) { gin.SetMode(gin.TestMode); os.Exit(m.Run()) }

func newTestConfig() *config.Config {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Metadata.IgnoreGenres = []string{"Sample", "Trailer"}
	cfg.WebUI.Favorites.Genre = []string{"Drama", "Action"}
	return cfg
}

func newRuntimeStore(t *testing.T) (*RuntimeGenreConfigStore, *core.APIRuntime, string) {
	t.Helper()
	rt := core.NewAPIRuntime(&core.APIDeps{})
	rt.SetConfig(newTestConfig())
	rt.EnsureRuntime()
	cf := filepath.Join(t.TempDir(), "config.yaml")
	return NewRuntimeGenreConfigStore(rt, cf), rt, cf
}

func newGenreTestDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newRegisteredRouter(t *testing.T) (*gin.Engine, database.Repositories, *database.DB) {
	t.Helper()
	db := newGenreTestDB(t)
	repos := db.Repositories()
	r := gin.New()
	RegisterRoutes(r.Group(""), NewGenreDeps(repos.ReplacementRepos, repos.TranslationRepos), func() {})
	return r, repos, db
}

func doHTTP(r http.Handler, method, target, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" || method == "POST" || method == "PUT" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func doJSON(r http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	var raw string
	if body != nil {
		b, _ := json.Marshal(body)
		raw = string(b)
	}
	return doHTTP(r, method, target, raw)
}

func singleRouter(method, path string, h gin.HandlerFunc) *gin.Engine {
	r := gin.New()
	r.Handle(method, path, h)
	return r
}

func setupListRouter(store GenreConfigStore) *gin.Engine {
	deps := NewGenreDeps(database.ReplacementRepos{}, database.TranslationRepos{})
	deps.ConfigStore = store
	r := gin.New()
	ig := r.Group("/genres/ignored")
	ig.GET("", listIgnoredGenres(deps))
	ig.POST("", addIgnoredGenre(deps))
	ig.PUT("", replaceIgnoredGenres(deps))
	ig.DELETE("", deleteIgnoredGenre(deps))
	fv := r.Group("/genres/favorites")
	fv.GET("", listFavoriteGenres(deps))
	fv.POST("", addFavoriteGenre(deps))
	fv.PUT("", replaceFavoriteGenres(deps))
	fv.DELETE("", deleteFavoriteGenre(deps))
	return r
}

func TestRuntimeGenreConfigStore(t *testing.T) {
	ctx := context.Background()
	t.Run("favorites get set add remove", func(t *testing.T) {
		store, rt, cf := newRuntimeStore(t)
		got, err := store.GetFavoriteGenres(ctx)
		require.NoError(t, err)
		assert.Equal(t, []string{"Drama", "Action"}, got)

		require.NoError(t, store.SetFavoriteGenres(ctx, []string{"Comedy"}))
		assert.Equal(t, []string{"Comedy"}, rt.Deps().CoreDeps.GetConfig().WebUI.Favorites.Genre)
		_, err = os.Stat(cf)
		require.NoError(t, err)

		res, ch, err := store.AddFavoriteGenre(ctx, "Drama")
		require.NoError(t, err)
		assert.True(t, ch)
		assert.Equal(t, []string{"Comedy", "Drama"}, res)
		res, ch, err = store.AddFavoriteGenre(ctx, "Drama")
		require.NoError(t, err)
		assert.False(t, ch)
		assert.Equal(t, []string{"Comedy", "Drama"}, res)

		res, ch, err = store.RemoveFavoriteGenre(ctx, "Comedy")
		require.NoError(t, err)
		assert.True(t, ch)
		assert.Equal(t, []string{"Drama"}, res)
		res, ch, err = store.RemoveFavoriteGenre(ctx, "Missing")
		require.NoError(t, err)
		assert.False(t, ch)
		assert.Equal(t, []string{"Drama"}, res)
	})
	t.Run("persist save error", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("os.Rename over a directory may succeed on Windows")
		}
		rt := core.NewAPIRuntime(&core.APIDeps{})
		rt.SetConfig(newTestConfig())
		rt.EnsureRuntime()
		p := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.MkdirAll(p, 0o755))
		err := NewRuntimeGenreConfigStore(rt, p).SetIgnoreGenres(ctx, []string{"VR"})
		require.ErrorContains(t, err, "failed to save genre config")
	})
	t.Run("nil runtime and state errors", func(t *testing.T) {
		rt := core.NewAPIRuntime(&core.APIDeps{})
		rt.SetConfig(newTestConfig())
		s := NewRuntimeGenreConfigStore(rt, "config.yaml")
		_, err := s.GetIgnoreGenres(ctx)
		require.ErrorContains(t, err, "runtime state is not initialized")
		_, err = s.GetFavoriteGenres(ctx)
		require.ErrorContains(t, err, "runtime state is not initialized")
		require.ErrorContains(t, s.SetIgnoreGenres(ctx, []string{"VR"}), "runtime state is not initialized")
		_, _, err = NewRuntimeGenreConfigStore(nil, "config.yaml").RemoveFavoriteGenre(ctx, "VR")
		require.ErrorContains(t, err, "runtime is not initialized")
	})
	t.Run("sparse save context error", func(t *testing.T) {
		reg := scraperutil.NewScraperRegistry()
		reg.Register(scraperutil.ScraperRegistration{Name: "proxy"})
		rt := core.NewAPIRuntime(&core.APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: reg}})
		rt.SetConfig(newTestConfig())
		rt.EnsureRuntime()
		err := NewRuntimeGenreConfigStore(rt, filepath.Join(t.TempDir(), "config.yaml")).SetIgnoreGenres(ctx, []string{"VR"})
		require.ErrorContains(t, err, "failed to prepare genre config save")
	})
	t.Run("concurrent add remove", func(t *testing.T) {
		store, rt, _ := newRuntimeStore(t)
		require.NoError(t, store.SetIgnoreGenres(ctx, nil))
		const adders, perAdder = 8, 25
		var wg sync.WaitGroup
		for i := range adders {
			wg.Add(2)
			go func(i int) {
				defer wg.Done()
				for j := range perAdder {
					g := fmt.Sprintf("g-%d-%d", i, j)
					if _, _, err := store.AddIgnoreGenre(ctx, g); err != nil {
						t.Errorf("add %s: %v", g, err)
					}
				}
			}(i)
			go func() {
				defer wg.Done()
				for range perAdder {
					_, _, _ = store.RemoveIgnoreGenre(ctx, "nonexistent")
				}
			}()
		}
		wg.Wait()
		got, err := store.GetIgnoreGenres(ctx)
		require.NoError(t, err)
		require.Len(t, got, adders*perAdder)
		assert.Len(t, rt.Deps().CoreDeps.GetConfig().Metadata.IgnoreGenres, adders*perAdder)
	})
	t.Run("noop store", func(t *testing.T) {
		s := noopGenreConfigStore{}
		g, err := s.GetIgnoreGenres(ctx)
		require.NoError(t, err)
		assert.Empty(t, g)
		g, err = s.GetFavoriteGenres(ctx)
		require.NoError(t, err)
		assert.Empty(t, g)
		require.Error(t, s.SetIgnoreGenres(ctx, []string{"VR"}))
		require.Error(t, s.SetFavoriteGenres(ctx, []string{"VR"}))
		_, _, err = s.AddIgnoreGenre(ctx, "VR")
		require.ErrorIs(t, err, ErrGenreConfigStoreNotConfigured)
		_, _, err = s.RemoveIgnoreGenre(ctx, "VR")
		require.ErrorIs(t, err, ErrGenreConfigStoreNotConfigured)
		_, _, err = s.AddFavoriteGenre(ctx, "VR")
		require.ErrorIs(t, err, ErrGenreConfigStoreNotConfigured)
		_, _, err = s.RemoveFavoriteGenre(ctx, "VR")
		require.ErrorIs(t, err, ErrGenreConfigStoreNotConfigured)
	})
}

type racingGenreRepo struct {
	database.GenreReplacementRepositoryInterface
	calls    int
	existing *models.GenreReplacement
}

func (r *racingGenreRepo) FindByOriginal(context.Context, string) (*models.GenreReplacement, error) {
	r.calls++
	if r.calls == 1 {
		return nil, gorm.ErrRecordNotFound
	}
	return r.existing, nil
}
func (r *racingGenreRepo) Create(context.Context, *models.GenreReplacement) error {
	return gorm.ErrDuplicatedKey
}

type racingWordRepo struct {
	database.WordReplacementRepositoryInterface
	calls    int
	existing *models.WordReplacement
}

func (r *racingWordRepo) FindByOriginal(context.Context, string) (*models.WordReplacement, error) {
	r.calls++
	if r.calls == 1 {
		return nil, gorm.ErrRecordNotFound
	}
	return r.existing, nil
}
func (r *racingWordRepo) Create(context.Context, *models.WordReplacement) error {
	return gorm.ErrDuplicatedKey
}

func TestGenreReplacementCRUD(t *testing.T) {
	r, repos, _ := newRegisteredRouter(t)
	ctx := context.Background()
	require.NoError(t, repos.GenreReplacementRepo.Create(ctx, &models.GenreReplacement{Original: "HD", Replacement: "High Definition"}))
	require.NoError(t, repos.GenreReplacementRepo.Create(ctx, &models.GenreReplacement{Original: "VR", Replacement: "Virtual Reality"}))

	w := doHTTP(r, "GET", "/genres/replacements", "")
	assert.Equal(t, 200, w.Code)
	var list replacementListResponse[models.GenreReplacement]
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	assert.Equal(t, int64(2), list.Total)
	assert.Len(t, list.Replacements, 2)

	assert.Equal(t, 400, doHTTP(r, "POST", "/genres/replacements", `{"original":"","replacement":"High Definition"}`).Code)
	assert.Equal(t, 400, doHTTP(r, "PUT", "/genres/replacements", `{"original":"","replacement":"test"}`).Code)
	assert.Equal(t, 404, doHTTP(r, "PUT", "/genres/replacements", `{"original":"nonexistent","replacement":"test"}`).Code)
	w = doHTTP(r, "PUT", "/genres/replacements", `{"original":"HD","replacement":"HD Video"}`)
	assert.Equal(t, 200, w.Code)
	var upd models.GenreReplacement
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &upd))
	assert.Equal(t, "HD Video", upd.Replacement)

	w = doHTTP(r, "POST", "/genres/replacements/import", `{"replacements":[{"original":"HD","replacement":"HD Video"}]}`)
	assert.Equal(t, 200, w.Code)
	var sum importSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &sum))
	assert.Equal(t, importSummaryResponse{Skipped: 1}, sum)

	assert.Equal(t, 400, doHTTP(r, "DELETE", "/genres/replacements", "").Code)
	assert.Equal(t, 404, doHTTP(r, "DELETE", "/genres/replacements?original=nonexistent", "").Code)
	w = doHTTP(r, "DELETE", "/genres/replacements?original=HD", "")
	assert.Equal(t, 200, w.Code)
	var del map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &del))
	assert.Equal(t, "genre replacement deleted", del["message"])
	assert.Equal(t, "HD", del["original"])
}

func TestGenreReplacementErrorsAndRace(t *testing.T) {
	ctx, dbErr := context.Background(), errors.New("db error")
	deps := GenreDeps{ReplacementRepos: database.ReplacementRepos{GenreReplacementRepo: &racingGenreRepo{existing: &models.GenreReplacement{ID: 42, Original: "Drama", Replacement: "Existing"}}}}
	w := doHTTP(singleRouter("POST", "/genres/replacements", createGenreReplacement(deps, func() {})), "POST", "/genres/replacements", `{"original":"Drama","replacement":"New"}`)
	require.Equal(t, 200, w.Code)
	var got models.GenreReplacement
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	assert.Equal(t, "Existing", got.Replacement)

	for _, tc := range []struct {
		name, method, path, body, wantSub string
		code                              int
		setup                             func(*mocks.MockGenreReplacementRepositoryInterface)
		handler                           func(GenreDeps) gin.HandlerFunc
	}{
		{"update empty", "PUT", "/p", `{"original":"","replacement":"V"}`, "original is required", 400, func(*mocks.MockGenreReplacementRepositoryInterface) {}, func(d GenreDeps) gin.HandlerFunc { return updateGenreReplacement(d, func() {}) }},
		{"update find err", "PUT", "/p", `{"original":"HD","replacement":"V"}`, "internal server error", 500, func(m *mocks.MockGenreReplacementRepositoryInterface) {
			m.EXPECT().FindByOriginal(ctx, "HD").Return(nil, dbErr)
		}, func(d GenreDeps) gin.HandlerFunc { return updateGenreReplacement(d, func() {}) }},
		{"create invalid json", "POST", "/p", "not json", "", 400, func(*mocks.MockGenreReplacementRepositoryInterface) {}, func(d GenreDeps) gin.HandlerFunc { return createGenreReplacement(d, func() {}) }},
		{"create find err", "POST", "/p", `{"original":"HD","replacement":"V"}`, "internal server error", 500, func(m *mocks.MockGenreReplacementRepositoryInterface) {
			m.EXPECT().FindByOriginal(ctx, "HD").Return(nil, dbErr)
		}, func(d GenreDeps) gin.HandlerFunc { return createGenreReplacement(d, func() {}) }},
		{"create err", "POST", "/p", `{"original":"HD","replacement":"V"}`, "internal server error", 500, func(m *mocks.MockGenreReplacementRepositoryInterface) {
			m.EXPECT().FindByOriginal(ctx, "HD").Return(nil, database.ErrNotFound)
			m.EXPECT().Create(ctx, &models.GenreReplacement{Original: "HD", Replacement: "V"}).Return(dbErr)
		}, func(d GenreDeps) gin.HandlerFunc { return createGenreReplacement(d, func() {}) }},
		{"delete not found", "DELETE", "/p?original=NO", "", "", 404, func(m *mocks.MockGenreReplacementRepositoryInterface) {
			m.EXPECT().FindByOriginal(ctx, "NO").Return(nil, database.ErrNotFound)
		}, func(d GenreDeps) gin.HandlerFunc { return deleteGenreReplacement(d, func() {}) }},
		{"delete invalid id", "DELETE", "/p?id=abc", "", "id must be a number", 400, func(*mocks.MockGenreReplacementRepositoryInterface) {}, func(d GenreDeps) gin.HandlerFunc { return deleteGenreReplacement(d, func() {}) }},
		{"delete find orig err", "DELETE", "/p?original=HD", "", "internal server error", 500, func(m *mocks.MockGenreReplacementRepositoryInterface) {
			m.EXPECT().FindByOriginal(ctx, "HD").Return(nil, dbErr)
		}, func(d GenreDeps) gin.HandlerFunc { return deleteGenreReplacement(d, func() {}) }},
		{"delete id err", "DELETE", "/p?id=1", "", "internal server error", 500, func(m *mocks.MockGenreReplacementRepositoryInterface) {
			m.EXPECT().FindByID(ctx, uint(1)).Return(&models.GenreReplacement{Original: "HD", Replacement: "V"}, nil)
			m.EXPECT().DeleteByID(ctx, uint(1)).Return(dbErr)
		}, func(d GenreDeps) gin.HandlerFunc { return deleteGenreReplacement(d, func() {}) }},
		{"export err", "GET", "/p", "", "", 500, func(m *mocks.MockGenreReplacementRepositoryInterface) { m.EXPECT().List(ctx).Return(nil, dbErr) }, exportGenreReplacements},
		{"import bad json", "POST", "/p", "{bad", "", 400, func(*mocks.MockGenreReplacementRepositoryInterface) {}, func(d GenreDeps) gin.HandlerFunc { return importGenreReplacements(d, func() {}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mocks.NewMockGenreReplacementRepositoryInterface(t)
			tc.setup(m)
			d := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: m}, database.TranslationRepos{})
			w := doHTTP(singleRouter(tc.method, "/p", tc.handler(d)), tc.method, tc.path, tc.body)
			assert.Equal(t, tc.code, w.Code)
			if tc.wantSub != "" {
				assert.Contains(t, w.Body.String(), tc.wantSub)
			}
		})
	}
	for _, tc := range []struct {
		name, body string
		setup      func(*mocks.MockGenreReplacementRepositoryInterface)
	}{
		{"find err", `{"replacements":[{"original":"HD","replacement":"V"}]}`, func(m *mocks.MockGenreReplacementRepositoryInterface) {
			m.EXPECT().FindByOriginal(ctx, "HD").Return(nil, dbErr)
		}},
		{"create err", `{"replacements":[{"original":"HD","replacement":"V"}]}`, func(m *mocks.MockGenreReplacementRepositoryInterface) {
			m.EXPECT().FindByOriginal(ctx, "HD").Return(nil, database.ErrNotFound)
			m.EXPECT().Create(ctx, &models.GenreReplacement{Original: "HD", Replacement: "V"}).Return(dbErr)
		}},
		{"upsert err", `{"replacements":[{"original":"HD","replacement":"New"}]}`, func(m *mocks.MockGenreReplacementRepositoryInterface) {
			m.EXPECT().FindByOriginal(ctx, "HD").Return(&models.GenreReplacement{Original: "HD", Replacement: "Old"}, nil)
			m.EXPECT().Upsert(ctx, &models.GenreReplacement{Original: "HD", Replacement: "New"}).Return(dbErr)
		}},
		{"empty original", `{"replacements":[{"original":"","replacement":"V"}]}`, func(*mocks.MockGenreReplacementRepositoryInterface) {}},
	} {
		t.Run("import/"+tc.name, func(t *testing.T) {
			m := mocks.NewMockGenreReplacementRepositoryInterface(t)
			tc.setup(m)
			d := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: m}, database.TranslationRepos{})
			w := doHTTP(singleRouter("POST", "/i", importGenreReplacements(d, func() {})), "POST", "/i", tc.body)
			assert.Equal(t, 200, w.Code)
			var sum importSummaryResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &sum))
			assert.Equal(t, 1, sum.Errors)
			assert.Equal(t, 0, sum.Imported)
		})
	}
}

func TestWordReplacementCRUDAndErrors(t *testing.T) {
	r, repos, _ := newRegisteredRouter(t)
	ctx, dbErr := context.Background(), errors.New("db error")

	assert.Equal(t, 400, doHTTP(r, "POST", "/words/replacements", `{"original":"","replacement":"Test"}`).Code)
	assert.Equal(t, 400, doHTTP(r, "PUT", "/words/replacements", `{"original":"  ","replacement":"value"}`).Code)
	assert.Equal(t, 201, doHTTP(r, "POST", "/words/replacements", `{"original":"R**e","replacement":"Rape"}`).Code)
	assert.Equal(t, 200, doHTTP(r, "POST", "/words/replacements", `{"original":"R**e","replacement":"Rape"}`).Code)
	assert.Equal(t, 404, doHTTP(r, "DELETE", "/words/replacements?original=nonexistent", "").Code)

	w := doHTTP(r, "GET", "/words/replacements/export", "")
	assert.Equal(t, 200, w.Code)
	var exp []models.WordReplacement
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &exp))
	assert.Len(t, exp, 1)
	assert.Equal(t, "R**e", exp[0].Original)

	assert.Equal(t, 200, doHTTP(r, "DELETE", "/words/replacements?original=R**e", "").Code)
	require.NoError(t, repos.WordReplacementRepo.Create(ctx, &models.WordReplacement{Original: "CENSORED_X", Replacement: "UncensoredX"}))
	for _, tc := range []struct {
		name, body string
		want       importSummaryResponse
	}{
		{"import two", `{"replacements":[{"original":"C1","replacement":"U1"},{"original":"C2","replacement":"U2"}],"includeDefaults":false}`, importSummaryResponse{Imported: 2}},
		{"skip existing and empty", `{"replacements":[{"original":"R**e","replacement":"Rape"},{"original":"CENSORED_X","replacement":"UncensoredX"},{"original":"","replacement":"Empty"}],"includeDefaults":false}`, importSummaryResponse{Skipped: 2, Errors: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := doHTTP(r, "POST", "/words/replacements/import", tc.body)
			assert.Equal(t, 200, w.Code)
			var sum importSummaryResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &sum))
			assert.Equal(t, tc.want, sum)
		})
	}

	raceDeps := GenreDeps{ReplacementRepos: database.ReplacementRepos{WordReplacementRepo: &racingWordRepo{existing: &models.WordReplacement{ID: 7, Original: "foo", Replacement: "bar", MatchMode: models.MatchModeLiteral}}}}
	w = doHTTP(singleRouter("POST", "/words/replacements", createWordReplacement(raceDeps, func() {})), "POST", "/words/replacements", `{"original":"foo","replacement":"baz"}`)
	require.Equal(t, 200, w.Code)
	var wr models.WordReplacement
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &wr))
	assert.Equal(t, "bar", wr.Replacement)

	for _, tc := range []struct {
		name, method, path, body, wantSub string
		code                              int
		setup                             func(*mocks.MockWordReplacementRepositoryInterface)
		handler                           func(GenreDeps) gin.HandlerFunc
	}{
		{"list err", "GET", "/p", "", "internal server error", 500, func(m *mocks.MockWordReplacementRepositoryInterface) { m.EXPECT().List(ctx).Return(nil, dbErr) }, listWordReplacements},
		{"create find err", "POST", "/p", `{"original":"F***","replacement":"X"}`, "internal server error", 500, func(m *mocks.MockWordReplacementRepositoryInterface) {
			m.EXPECT().FindByOriginal(ctx, "F***").Return(nil, dbErr)
		}, func(d GenreDeps) gin.HandlerFunc { return createWordReplacement(d, func() {}) }},
		{"delete find err", "DELETE", "/p?original=F***", "", "internal server error", 500, func(m *mocks.MockWordReplacementRepositoryInterface) {
			m.EXPECT().FindByOriginal(ctx, "F***").Return(nil, dbErr)
		}, func(d GenreDeps) gin.HandlerFunc { return deleteWordReplacement(d, func() {}) }},
		{"update find err", "PUT", "/p", `{"original":"test","replacement":"new"}`, "internal server error", 500, func(m *mocks.MockWordReplacementRepositoryInterface) {
			m.EXPECT().FindByOriginal(ctx, "test").Return(nil, dbErr)
		}, func(d GenreDeps) gin.HandlerFunc { return updateWordReplacement(d, func() {}) }},
		{"update upsert err", "PUT", "/p", `{"original":"word","replacement":"new"}`, "internal server error", 500, func(m *mocks.MockWordReplacementRepositoryInterface) {
			m.EXPECT().FindByOriginal(ctx, "word").Return(&models.WordReplacement{Original: "word", Replacement: "old"}, nil)
			m.EXPECT().Upsert(ctx, &models.WordReplacement{Original: "word", Replacement: "new"}).Return(dbErr)
		}, func(d GenreDeps) gin.HandlerFunc { return updateWordReplacement(d, func() {}) }},
		{"update unknown mode", "PUT", "/p", `{"original":"チ*ポ","replacement":"new","match_mode":"regex"}`, "", 400, func(*mocks.MockWordReplacementRepositoryInterface) {}, func(d GenreDeps) gin.HandlerFunc { return updateWordReplacement(d, func() {}) }},
		{"update mode switch", "PUT", "/p", `{"original":"チ*ポ","replacement":"x","match_mode":"literal"}`, "", 200, func(m *mocks.MockWordReplacementRepositoryInterface) {
			st := &models.WordReplacement{ID: 9, Original: "チ*ポ", Replacement: "x", MatchMode: models.MatchModeWildcard}
			want := *st
			want.MatchMode = models.MatchModeLiteral
			m.EXPECT().FindByOriginal(ctx, "チ*ポ").Return(st, nil)
			m.EXPECT().Upsert(ctx, &want).Return(nil)
		}, func(d GenreDeps) gin.HandlerFunc { return updateWordReplacement(d, func() {}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mocks.NewMockWordReplacementRepositoryInterface(t)
			tc.setup(m)
			d := NewGenreDeps(database.ReplacementRepos{WordReplacementRepo: m}, database.TranslationRepos{})
			w := doHTTP(singleRouter(tc.method, "/p", tc.handler(d)), tc.method, tc.path, tc.body)
			assert.Equal(t, tc.code, w.Code)
			if tc.wantSub != "" {
				assert.Contains(t, w.Body.String(), tc.wantSub)
			}
		})
	}
	for _, tc := range []struct {
		name, body string
		want       importSummaryResponse
		setup      func(*mocks.MockWordReplacementRepositoryInterface)
	}{
		{"find err", `{"replacements":[{"original":"C","replacement":"U"}],"includeDefaults":false}`, importSummaryResponse{Errors: 1}, func(m *mocks.MockWordReplacementRepositoryInterface) {
			m.EXPECT().FindByOriginal(ctx, "C").Return(nil, dbErr)
		}},
		{"empty original", `{"replacements":[{"original":"","replacement":"V"}],"includeDefaults":false}`, importSummaryResponse{Errors: 1}, func(*mocks.MockWordReplacementRepositoryInterface) {}},
		{"unknown mode", `{"replacements":[{"original":"A","replacement":"B","match_mode":"bogus"}]}`, importSummaryResponse{Errors: 1}, func(*mocks.MockWordReplacementRepositoryInterface) {}},
		{"mode only change", `{"replacements":[{"original":"チ○ポ","replacement":"チンポ","match_mode":"wildcard"}]}`, importSummaryResponse{Imported: 1}, func(m *mocks.MockWordReplacementRepositoryInterface) {
			st := &models.WordReplacement{ID: 3, Original: "チ○ポ", Replacement: "チンポ", MatchMode: models.MatchModeLiteral}
			upd := *st
			upd.MatchMode = models.MatchModeWildcard
			m.EXPECT().FindByOriginal(ctx, "チ○ポ").Return(st, nil)
			m.EXPECT().Upsert(ctx, &upd).Return(nil)
		}},
	} {
		t.Run("import/"+tc.name, func(t *testing.T) {
			m := mocks.NewMockWordReplacementRepositoryInterface(t)
			tc.setup(m)
			d := NewGenreDeps(database.ReplacementRepos{WordReplacementRepo: m}, database.TranslationRepos{})
			w := doHTTP(singleRouter("POST", "/i", importWordReplacements(d, func() {})), "POST", "/i", tc.body)
			require.Equal(t, 200, w.Code)
			var sum importSummaryResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &sum))
			assert.Equal(t, tc.want, sum)
		})
	}
}

type errorGenreRepo struct{}

func (errorGenreRepo) FindOrCreate(context.Context, string) (*models.Genre, error) {
	return nil, assert.AnError
}
func (errorGenreRepo) List(context.Context) ([]models.Genre, error) { return nil, assert.AnError }

func TestListGenres(t *testing.T) {
	_, repos, db := newRegisteredRouter(t)
	deps := NewGenreDeps(repos.ReplacementRepos, repos.TranslationRepos)
	g, err := deps.GenreRepo.FindOrCreate(t.Context(), "Action")
	require.NoError(t, err)

	r := singleRouter("GET", "/genres", listGenres(deps))
	w := doHTTP(r, "GET", "/genres?include_translations=en", "")
	require.Equal(t, 200, w.Code)
	var body genreListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, 1, body.Count)

	require.NoError(t, db.Migrator().DropTable(&models.GenreTranslation{}))
	w = doHTTP(r, "GET", "/genres?include_translations=en", "")
	require.Equal(t, 200, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, 1, body.Count)
	require.Equal(t, g.ID, body.Genres[0].ID)
	require.Empty(t, body.Genres[0].Translations)

	errDeps := NewGenreDeps(database.ReplacementRepos{GenreRepo: errorGenreRepo{}}, database.TranslationRepos{})
	assert.Equal(t, 500, doHTTP(singleRouter("GET", "/genres", listGenres(errDeps)), "GET", "/genres", "").Code)

	res, err := (GenreDeps{}).safeFindTranslationsByIDsAndLanguage(context.Background(), []uint{1, 2}, "en")
	assert.NoError(t, err)
	assert.Nil(t, res)
}

type fakeGenreConfigStore struct {
	mu                 sync.Mutex
	ignored, favorites []string
	err, setErr        error
}

func (f *fakeGenreConfigStore) GetIgnoreGenres(context.Context) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	return cloneStrings(f.ignored), nil
}
func (f *fakeGenreConfigStore) SetIgnoreGenres(_ context.Context, g []string) error {
	if f.setErr != nil {
		return f.setErr
	}
	if f.err != nil {
		return f.err
	}
	f.ignored = cloneStrings(g)
	return nil
}
func (f *fakeGenreConfigStore) GetFavoriteGenres(context.Context) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	return cloneStrings(f.favorites), nil
}
func (f *fakeGenreConfigStore) SetFavoriteGenres(_ context.Context, g []string) error {
	if f.setErr != nil {
		return f.setErr
	}
	if f.err != nil {
		return f.err
	}
	f.favorites = cloneStrings(g)
	return nil
}
func (f *fakeGenreConfigStore) mutate(list *[]string, genre string, add bool) ([]string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, false, f.err
	}
	has := containsString(*list, genre)
	if has == add {
		return cloneStrings(*list), false, nil
	}
	if f.setErr != nil {
		return nil, false, f.setErr
	}
	if add {
		*list = append(cloneStrings(*list), genre)
	} else {
		*list = removeString(*list, genre)
	}
	return cloneStrings(*list), true, nil
}
func (f *fakeGenreConfigStore) AddIgnoreGenre(_ context.Context, g string) ([]string, bool, error) {
	return f.mutate(&f.ignored, g, true)
}
func (f *fakeGenreConfigStore) RemoveIgnoreGenre(_ context.Context, g string) ([]string, bool, error) {
	return f.mutate(&f.ignored, g, false)
}
func (f *fakeGenreConfigStore) AddFavoriteGenre(_ context.Context, g string) ([]string, bool, error) {
	return f.mutate(&f.favorites, g, true)
}
func (f *fakeGenreConfigStore) RemoveFavoriteGenre(_ context.Context, g string) ([]string, bool, error) {
	return f.mutate(&f.favorites, g, false)
}

func TestGenreListConfigRoutes(t *testing.T) {
	diskErr := &fakeGenreConfigStore{err: fmt.Errorf("disk full")}
	for _, tc := range []struct {
		name, method, path string
		store              GenreConfigStore
		body               any
		raw                string
		code               int
		want               []string
	}{
		{"ignored get nil", "GET", "/genres/ignored", nil, nil, "", 503, nil},
		{"ignored put nil", "PUT", "/genres/ignored", nil, genreListUpdateRequest{Genres: []string{"VR"}}, "", 503, nil},
		{"ignored post nil", "POST", "/genres/ignored", nil, genreAddRequest{Genre: "VR"}, "", 503, nil},
		{"ignored delete nil", "DELETE", "/genres/ignored?genre=VR", nil, nil, "", 503, nil},
		{"fav post noop", "POST", "/genres/favorites", noopGenreConfigStore{}, genreAddRequest{Genre: "VR"}, "", 503, nil},
		{"ignored get err", "GET", "/genres/ignored", diskErr, nil, "", 500, nil},
		{"ignored put err", "PUT", "/genres/ignored", diskErr, genreListUpdateRequest{Genres: []string{"VR"}}, "", 500, nil},
		{"ignored delete err", "DELETE", "/genres/ignored?genre=VR", diskErr, nil, "", 500, nil},
		{"ignored put bad json", "PUT", "/genres/ignored", &fakeGenreConfigStore{}, nil, "{bad", 400, nil},
		{"ignored post bad json", "POST", "/genres/ignored", &fakeGenreConfigStore{}, nil, "{bad", 400, nil},
		{"ignored post empty", "POST", "/genres/ignored", &fakeGenreConfigStore{}, genreAddRequest{Genre: "  "}, "", 400, nil},
		{"ignored delete missing", "DELETE", "/genres/ignored", &fakeGenreConfigStore{}, nil, "", 400, nil},
		{"ignored delete not found", "DELETE", "/genres/ignored?genre=Missing", &fakeGenreConfigStore{ignored: []string{"Sample"}}, nil, "", 404, nil},
		{"ignored get empty", "GET", "/genres/ignored", &fakeGenreConfigStore{}, nil, "", 200, []string{}},
		{"ignored delete ok", "DELETE", "/genres/ignored?genre=Trailer", &fakeGenreConfigStore{ignored: []string{"Sample", "Trailer"}}, nil, "", 200, []string{"Sample"}},
		{"ignored put dedupe trim", "PUT", "/genres/ignored", &fakeGenreConfigStore{}, genreListUpdateRequest{Genres: []string{"  VR ", "HD", "VR", ""}}, "", 200, []string{"VR", "HD"}},
		{"fav add idempotent", "POST", "/genres/favorites", &fakeGenreConfigStore{favorites: []string{"Drama"}}, genreAddRequest{Genre: "Drama"}, "", 200, []string{"Drama"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := setupListRouter(tc.store)
			var w *httptest.ResponseRecorder
			if tc.raw != "" {
				w = doHTTP(r, tc.method, tc.path, tc.raw)
			} else {
				w = doJSON(r, tc.method, tc.path, tc.body)
			}
			require.Equal(t, tc.code, w.Code)
			if tc.code == 200 && strings.Contains(tc.path, "ignored") {
				var resp ignoredGenresResponse
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
				if len(tc.want) == 0 {
					assert.Empty(t, resp.IgnoredGenres)
					assert.Equal(t, 0, resp.Count)
				} else {
					assert.Equal(t, tc.want, resp.IgnoredGenres)
				}
			}
			if tc.name == "fav add idempotent" {
				assert.Equal(t, tc.want, tc.store.(*fakeGenreConfigStore).favorites)
			}
		})
	}
}
