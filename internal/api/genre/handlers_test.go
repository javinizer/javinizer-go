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
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func TestMain(m *testing.M) { gin.SetMode(gin.TestMode); os.Exit(m.Run()) }

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
	return v
}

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
	for path, hs := range map[string][4]gin.HandlerFunc{
		"/genres/ignored":   {listIgnoredGenres(deps), addIgnoredGenre(deps), replaceIgnoredGenres(deps), deleteIgnoredGenre(deps)},
		"/genres/favorites": {listFavoriteGenres(deps), addFavoriteGenre(deps), replaceFavoriteGenres(deps), deleteFavoriteGenre(deps)},
	} {
		g := r.Group(path)
		g.GET("", hs[0])
		g.POST("", hs[1])
		g.PUT("", hs[2])
		g.DELETE("", hs[3])
	}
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

		for _, tc := range []struct {
			fn   func() ([]string, bool, error)
			ch   bool
			want []string
		}{
			{func() ([]string, bool, error) { return store.AddFavoriteGenre(ctx, "Drama") }, true, []string{"Comedy", "Drama"}},
			{func() ([]string, bool, error) { return store.AddFavoriteGenre(ctx, "Drama") }, false, []string{"Comedy", "Drama"}},
			{func() ([]string, bool, error) { return store.RemoveFavoriteGenre(ctx, "Comedy") }, true, []string{"Drama"}},
			{func() ([]string, bool, error) { return store.RemoveFavoriteGenre(ctx, "Missing") }, false, []string{"Drama"}},
		} {
			res, ch, err := tc.fn()
			require.NoError(t, err)
			assert.Equal(t, tc.ch, ch)
			assert.Equal(t, tc.want, res)
		}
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
		require.ErrorContains(t, NewRuntimeGenreConfigStore(rt, p).SetIgnoreGenres(ctx, []string{"VR"}), "failed to save genre config")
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
		require.ErrorContains(t, NewRuntimeGenreConfigStore(rt, filepath.Join(t.TempDir(), "config.yaml")).SetIgnoreGenres(ctx, []string{"VR"}), "failed to prepare genre config save")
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
					if _, _, err := store.AddIgnoreGenre(ctx, fmt.Sprintf("g-%d-%d", i, j)); err != nil {
						t.Errorf("add %d-%d: %v", i, j, err)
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
		for _, fn := range []func() ([]string, error){func() ([]string, error) { return s.GetIgnoreGenres(ctx) }, func() ([]string, error) { return s.GetFavoriteGenres(ctx) }} {
			g, err := fn()
			require.NoError(t, err)
			assert.Empty(t, g)
		}
		require.Error(t, s.SetIgnoreGenres(ctx, []string{"VR"}))
		require.Error(t, s.SetFavoriteGenres(ctx, []string{"VR"}))
		for _, fn := range []func() ([]string, bool, error){
			func() ([]string, bool, error) { return s.AddIgnoreGenre(ctx, "VR") },
			func() ([]string, bool, error) { return s.RemoveIgnoreGenre(ctx, "VR") },
			func() ([]string, bool, error) { return s.AddFavoriteGenre(ctx, "VR") },
			func() ([]string, bool, error) { return s.RemoveFavoriteGenre(ctx, "VR") },
		} {
			_, _, err := fn()
			require.ErrorIs(t, err, ErrGenreConfigStoreNotConfigured)
		}
	})
}

type stubGenreRepo struct {
	database.GenreReplacementRepositoryInterface
	found, foundID       *models.GenreReplacement
	findErr, findIDErr   error
	raceSecond           *models.GenreReplacement
	calls                int
	createErr, upsertErr error
	delErr, listErr      error
}

func (r *stubGenreRepo) FindByOriginal(context.Context, string) (*models.GenreReplacement, error) {
	r.calls++
	if r.raceSecond != nil {
		if r.calls == 1 {
			return nil, gorm.ErrRecordNotFound
		}
		return r.raceSecond, nil
	}
	return r.found, r.findErr
}
func (r *stubGenreRepo) FindByID(context.Context, uint) (*models.GenreReplacement, error) {
	return r.foundID, r.findIDErr
}
func (r *stubGenreRepo) Create(context.Context, *models.GenreReplacement) error { return r.createErr }
func (r *stubGenreRepo) Upsert(context.Context, *models.GenreReplacement) error { return r.upsertErr }
func (r *stubGenreRepo) DeleteByID(context.Context, uint) error                 { return r.delErr }
func (r *stubGenreRepo) List(context.Context) ([]models.GenreReplacement, error) {
	return nil, r.listErr
}

type stubWordRepo struct {
	database.WordReplacementRepositoryInterface
	found                *models.WordReplacement
	findErr              error
	raceSecond           *models.WordReplacement
	calls                int
	createErr, upsertErr error
	listErr              error
	gotUpsert            *models.WordReplacement
}

func (r *stubWordRepo) FindByOriginal(context.Context, string) (*models.WordReplacement, error) {
	r.calls++
	if r.raceSecond != nil {
		if r.calls == 1 {
			return nil, gorm.ErrRecordNotFound
		}
		return r.raceSecond, nil
	}
	return r.found, r.findErr
}
func (r *stubWordRepo) Create(context.Context, *models.WordReplacement) error { return r.createErr }
func (r *stubWordRepo) Upsert(_ context.Context, w *models.WordReplacement) error {
	cp := *w
	r.gotUpsert = &cp
	return r.upsertErr
}
func (r *stubWordRepo) List(context.Context) ([]models.WordReplacement, error) { return nil, r.listErr }

func TestGenreReplacementCRUD(t *testing.T) {
	r, repos, _ := newRegisteredRouter(t)
	ctx := context.Background()
	require.NoError(t, repos.GenreReplacementRepo.Create(ctx, &models.GenreReplacement{Original: "HD", Replacement: "High Definition"}))
	require.NoError(t, repos.GenreReplacementRepo.Create(ctx, &models.GenreReplacement{Original: "VR", Replacement: "Virtual Reality"}))

	list := decode[replacementListResponse[models.GenreReplacement]](t, doHTTP(r, "GET", "/genres/replacements", ""))
	assert.Equal(t, int64(2), list.Total)
	assert.Len(t, list.Replacements, 2)

	for _, tc := range []struct {
		method, path, body string
		code               int
	}{
		{"POST", "/genres/replacements", `{"original":"","replacement":"High Definition"}`, 400},
		{"PUT", "/genres/replacements", `{"original":"","replacement":"test"}`, 400},
		{"PUT", "/genres/replacements", `{"original":"nonexistent","replacement":"test"}`, 404},
		{"DELETE", "/genres/replacements", "", 400},
		{"DELETE", "/genres/replacements?original=nonexistent", "", 404},
	} {
		assert.Equal(t, tc.code, doHTTP(r, tc.method, tc.path, tc.body).Code)
	}
	w := doHTTP(r, "PUT", "/genres/replacements", `{"original":"HD","replacement":"HD Video"}`)
	assert.Equal(t, 200, w.Code)
	assert.Equal(t, "HD Video", decode[models.GenreReplacement](t, w).Replacement)

	w = doHTTP(r, "POST", "/genres/replacements/import", `{"replacements":[{"original":"HD","replacement":"HD Video"}]}`)
	assert.Equal(t, 200, w.Code)
	assert.Equal(t, importSummaryResponse{Skipped: 1}, decode[importSummaryResponse](t, w))

	w = doHTTP(r, "DELETE", "/genres/replacements?original=HD", "")
	assert.Equal(t, 200, w.Code)
	del := decode[map[string]any](t, w)
	assert.Equal(t, "genre replacement deleted", del["message"])
	assert.Equal(t, "HD", del["original"])
}

func TestGenreReplacementErrorsAndRace(t *testing.T) {
	dbErr := errors.New("db error")
	raceDeps := GenreDeps{ReplacementRepos: database.ReplacementRepos{GenreReplacementRepo: &stubGenreRepo{raceSecond: &models.GenreReplacement{ID: 42, Original: "Drama", Replacement: "Existing"}, createErr: gorm.ErrDuplicatedKey}}}
	w := doHTTP(singleRouter("POST", "/genres/replacements", createGenreReplacement(raceDeps, func() {})), "POST", "/genres/replacements", `{"original":"Drama","replacement":"New"}`)
	require.Equal(t, 200, w.Code)
	assert.Equal(t, "Existing", decode[models.GenreReplacement](t, w).Replacement)

	noop := func() {}
	for _, tc := range []struct {
		name, method, path, body, wantSub string
		code                              int
		repo                              *stubGenreRepo
		handler                           func(GenreDeps) gin.HandlerFunc
	}{
		{"update empty", "PUT", "/p", `{"original":"","replacement":"V"}`, "original is required", 400, &stubGenreRepo{}, func(d GenreDeps) gin.HandlerFunc { return updateGenreReplacement(d, noop) }},
		{"update find err", "PUT", "/p", `{"original":"HD","replacement":"V"}`, "internal server error", 500, &stubGenreRepo{findErr: dbErr}, func(d GenreDeps) gin.HandlerFunc { return updateGenreReplacement(d, noop) }},
		{"create invalid json", "POST", "/p", "not json", "", 400, &stubGenreRepo{}, func(d GenreDeps) gin.HandlerFunc { return createGenreReplacement(d, noop) }},
		{"create find err", "POST", "/p", `{"original":"HD","replacement":"V"}`, "internal server error", 500, &stubGenreRepo{findErr: dbErr}, func(d GenreDeps) gin.HandlerFunc { return createGenreReplacement(d, noop) }},
		{"create err", "POST", "/p", `{"original":"HD","replacement":"V"}`, "internal server error", 500, &stubGenreRepo{findErr: database.ErrNotFound, createErr: dbErr}, func(d GenreDeps) gin.HandlerFunc { return createGenreReplacement(d, noop) }},
		{"delete not found", "DELETE", "/p?original=NO", "", "", 404, &stubGenreRepo{findErr: database.ErrNotFound}, func(d GenreDeps) gin.HandlerFunc { return deleteGenreReplacement(d, noop) }},
		{"delete invalid id", "DELETE", "/p?id=abc", "", "id must be a number", 400, &stubGenreRepo{}, func(d GenreDeps) gin.HandlerFunc { return deleteGenreReplacement(d, noop) }},
		{"delete find orig err", "DELETE", "/p?original=HD", "", "internal server error", 500, &stubGenreRepo{findErr: dbErr}, func(d GenreDeps) gin.HandlerFunc { return deleteGenreReplacement(d, noop) }},
		{"delete id err", "DELETE", "/p?id=1", "", "internal server error", 500, &stubGenreRepo{foundID: &models.GenreReplacement{Original: "HD", Replacement: "V"}, delErr: dbErr}, func(d GenreDeps) gin.HandlerFunc { return deleteGenreReplacement(d, noop) }},
		{"export err", "GET", "/p", "", "", 500, &stubGenreRepo{listErr: dbErr}, exportGenreReplacements},
		{"import bad json", "POST", "/p", "{bad", "", 400, &stubGenreRepo{}, func(d GenreDeps) gin.HandlerFunc { return importGenreReplacements(d, noop) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: tc.repo}, database.TranslationRepos{})
			w := doHTTP(singleRouter(tc.method, "/p", tc.handler(d)), tc.method, tc.path, tc.body)
			assert.Equal(t, tc.code, w.Code)
			if tc.wantSub != "" {
				assert.Contains(t, w.Body.String(), tc.wantSub)
			}
		})
	}
	for _, tc := range []struct {
		name, body string
		repo       *stubGenreRepo
	}{
		{"find err", `{"replacements":[{"original":"HD","replacement":"V"}]}`, &stubGenreRepo{findErr: dbErr}},
		{"create err", `{"replacements":[{"original":"HD","replacement":"V"}]}`, &stubGenreRepo{findErr: database.ErrNotFound, createErr: dbErr}},
		{"upsert err", `{"replacements":[{"original":"HD","replacement":"New"}]}`, &stubGenreRepo{found: &models.GenreReplacement{Original: "HD", Replacement: "Old"}, upsertErr: dbErr}},
		{"empty original", `{"replacements":[{"original":"","replacement":"V"}]}`, &stubGenreRepo{}},
	} {
		t.Run("import/"+tc.name, func(t *testing.T) {
			d := NewGenreDeps(database.ReplacementRepos{GenreReplacementRepo: tc.repo}, database.TranslationRepos{})
			w := doHTTP(singleRouter("POST", "/i", importGenreReplacements(d, noop)), "POST", "/i", tc.body)
			assert.Equal(t, 200, w.Code)
			assert.Equal(t, importSummaryResponse{Errors: 1}, decode[importSummaryResponse](t, w))
		})
	}
}

func TestWordReplacementCRUDAndErrors(t *testing.T) {
	r, repos, _ := newRegisteredRouter(t)
	dbErr, noop := errors.New("db error"), func() {}

	for _, tc := range []struct {
		method, path, body string
		code               int
	}{
		{"POST", "/words/replacements", `{"original":"","replacement":"Test"}`, 400},
		{"PUT", "/words/replacements", `{"original":"  ","replacement":"value"}`, 400},
		{"POST", "/words/replacements", `{"original":"R**e","replacement":"Rape"}`, 201},
		{"POST", "/words/replacements", `{"original":"R**e","replacement":"Rape"}`, 200},
		{"DELETE", "/words/replacements?original=nonexistent", "", 404},
	} {
		assert.Equal(t, tc.code, doHTTP(r, tc.method, tc.path, tc.body).Code)
	}
	w := doHTTP(r, "GET", "/words/replacements/export", "")
	assert.Equal(t, 200, w.Code)
	exp := decode[[]models.WordReplacement](t, w)
	assert.Len(t, exp, 1)
	assert.Equal(t, "R**e", exp[0].Original)

	assert.Equal(t, 200, doHTTP(r, "DELETE", "/words/replacements?original=R**e", "").Code)
	require.NoError(t, repos.WordReplacementRepo.Create(context.Background(), &models.WordReplacement{Original: "CENSORED_X", Replacement: "UncensoredX"}))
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
			assert.Equal(t, tc.want, decode[importSummaryResponse](t, w))
		})
	}

	raceDeps := GenreDeps{ReplacementRepos: database.ReplacementRepos{WordReplacementRepo: &stubWordRepo{raceSecond: &models.WordReplacement{ID: 7, Original: "foo", Replacement: "bar", MatchMode: models.MatchModeLiteral}, createErr: gorm.ErrDuplicatedKey}}}
	w = doHTTP(singleRouter("POST", "/words/replacements", createWordReplacement(raceDeps, noop)), "POST", "/words/replacements", `{"original":"foo","replacement":"baz"}`)
	require.Equal(t, 200, w.Code)
	assert.Equal(t, "bar", decode[models.WordReplacement](t, w).Replacement)

	for _, tc := range []struct {
		name, method, path, body, wantSub string
		code                              int
		repo                              *stubWordRepo
		wantUpsert                        *models.WordReplacement
		handler                           func(GenreDeps) gin.HandlerFunc
	}{
		{"list err", "GET", "/p", "", "internal server error", 500, &stubWordRepo{listErr: dbErr}, nil, listWordReplacements},
		{"create find err", "POST", "/p", `{"original":"F***","replacement":"X"}`, "internal server error", 500, &stubWordRepo{findErr: dbErr}, nil, func(d GenreDeps) gin.HandlerFunc { return createWordReplacement(d, noop) }},
		{"delete find err", "DELETE", "/p?original=F***", "", "internal server error", 500, &stubWordRepo{findErr: dbErr}, nil, func(d GenreDeps) gin.HandlerFunc { return deleteWordReplacement(d, noop) }},
		{"update find err", "PUT", "/p", `{"original":"test","replacement":"new"}`, "internal server error", 500, &stubWordRepo{findErr: dbErr}, nil, func(d GenreDeps) gin.HandlerFunc { return updateWordReplacement(d, noop) }},
		{"update upsert err", "PUT", "/p", `{"original":"word","replacement":"new"}`, "internal server error", 500, &stubWordRepo{found: &models.WordReplacement{Original: "word", Replacement: "old"}, upsertErr: dbErr}, nil, func(d GenreDeps) gin.HandlerFunc { return updateWordReplacement(d, noop) }},
		{"update unknown mode", "PUT", "/p", `{"original":"チ*ポ","replacement":"new","match_mode":"regex"}`, "", 400, &stubWordRepo{}, nil, func(d GenreDeps) gin.HandlerFunc { return updateWordReplacement(d, noop) }},
		{"update mode switch", "PUT", "/p", `{"original":"チ*ポ","replacement":"x","match_mode":"literal"}`, "", 200, &stubWordRepo{found: &models.WordReplacement{ID: 9, Original: "チ*ポ", Replacement: "x", MatchMode: models.MatchModeWildcard}}, &models.WordReplacement{ID: 9, Original: "チ*ポ", Replacement: "x", MatchMode: models.MatchModeLiteral}, func(d GenreDeps) gin.HandlerFunc { return updateWordReplacement(d, noop) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := NewGenreDeps(database.ReplacementRepos{WordReplacementRepo: tc.repo}, database.TranslationRepos{})
			w := doHTTP(singleRouter(tc.method, "/p", tc.handler(d)), tc.method, tc.path, tc.body)
			assert.Equal(t, tc.code, w.Code)
			if tc.wantSub != "" {
				assert.Contains(t, w.Body.String(), tc.wantSub)
			}
			if tc.wantUpsert != nil {
				assert.Equal(t, tc.wantUpsert, tc.repo.gotUpsert)
			}
		})
	}
	for _, tc := range []struct {
		name, body string
		want       importSummaryResponse
		repo       *stubWordRepo
		wantUpsert *models.WordReplacement
	}{
		{"find err", `{"replacements":[{"original":"C","replacement":"U"}],"includeDefaults":false}`, importSummaryResponse{Errors: 1}, &stubWordRepo{findErr: dbErr}, nil},
		{"empty original", `{"replacements":[{"original":"","replacement":"V"}],"includeDefaults":false}`, importSummaryResponse{Errors: 1}, &stubWordRepo{}, nil},
		{"unknown mode", `{"replacements":[{"original":"A","replacement":"B","match_mode":"bogus"}]}`, importSummaryResponse{Errors: 1}, &stubWordRepo{}, nil},
		{"mode only change", `{"replacements":[{"original":"チ○ポ","replacement":"チンポ","match_mode":"wildcard"}]}`, importSummaryResponse{Imported: 1}, &stubWordRepo{found: &models.WordReplacement{ID: 3, Original: "チ○ポ", Replacement: "チンポ", MatchMode: models.MatchModeLiteral}}, &models.WordReplacement{ID: 3, Original: "チ○ポ", Replacement: "チンポ", MatchMode: models.MatchModeWildcard}},
	} {
		t.Run("import/"+tc.name, func(t *testing.T) {
			d := NewGenreDeps(database.ReplacementRepos{WordReplacementRepo: tc.repo}, database.TranslationRepos{})
			w := doHTTP(singleRouter("POST", "/i", importWordReplacements(d, noop)), "POST", "/i", tc.body)
			require.Equal(t, 200, w.Code)
			assert.Equal(t, tc.want, decode[importSummaryResponse](t, w))
			if tc.wantUpsert != nil {
				assert.Equal(t, tc.wantUpsert, tc.repo.gotUpsert)
			}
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
	assert.Equal(t, 1, decode[genreListResponse](t, w).Count)

	require.NoError(t, db.Migrator().DropTable(&models.GenreTranslation{}))
	w = doHTTP(r, "GET", "/genres?include_translations=en", "")
	require.Equal(t, 200, w.Code)
	body := decode[genreListResponse](t, w)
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

func (f *fakeGenreConfigStore) get(list []string) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	return cloneStrings(list), nil
}
func (f *fakeGenreConfigStore) set(dst *[]string, g []string) error {
	if f.setErr != nil {
		return f.setErr
	}
	if f.err != nil {
		return f.err
	}
	*dst = cloneStrings(g)
	return nil
}
func (f *fakeGenreConfigStore) mutate(list *[]string, genre string, add bool) ([]string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, false, f.err
	}
	if containsString(*list, genre) == add {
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
func (f *fakeGenreConfigStore) GetIgnoreGenres(context.Context) ([]string, error) {
	return f.get(f.ignored)
}
func (f *fakeGenreConfigStore) SetIgnoreGenres(_ context.Context, g []string) error {
	return f.set(&f.ignored, g)
}
func (f *fakeGenreConfigStore) GetFavoriteGenres(context.Context) ([]string, error) {
	return f.get(f.favorites)
}
func (f *fakeGenreConfigStore) SetFavoriteGenres(_ context.Context, g []string) error {
	return f.set(&f.favorites, g)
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
				resp := decode[ignoredGenresResponse](t, w)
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
