package actress

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

func TestMain(m *testing.M) { gin.SetMode(gin.TestMode); os.Exit(m.Run()) }

func uid(v uint) string { return strconv.FormatUint(uint64(v), 10) }

func openActressDB(t *testing.T, dsn string) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "silent"})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	return db
}

func newActressDB(t *testing.T) (*database.DB, database.Repositories, *gin.Engine) {
	t.Helper()
	db := openActressDB(t, ":memory:")
	t.Cleanup(func() { _ = db.Close() })
	repos := db.Repositories()
	r := gin.New()
	v1 := r.Group("/api/v1")
	RegisterRoutes(v1, v1, NewActressDeps(repos.ContentRepos, repos.TranslationRepos))
	return db, repos, r
}

func singleRouter(method, path string, h gin.HandlerFunc) *gin.Engine {
	r := gin.New()
	r.Handle(method, path, h)
	return r
}

func doReq(r http.Handler, method, target, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" || method == http.MethodPost || method == http.MethodPut {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func depsFor(repo database.ActressRepositoryInterface) ActressDeps {
	return ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repo}}
}

type failingActressRepo struct {
	database.ActressRepositoryInterface
	createErr, updateErr, findByIDErr, dmmErr, deleteErr, searchErr, countErr, listSortedErr, previewMergeErr, mergeErr error
	record                                                                                                              models.Actress
	findByIDResult                                                                                                      *models.Actress
	updates, listCalls, failList                                                                                        int
	chunks                                                                                                              [][]models.Actress
}

func (r *failingActressRepo) Create(context.Context, *models.Actress) error { return r.createErr }
func (r *failingActressRepo) Update(_ context.Context, a *models.Actress) error {
	if r.updateErr != nil {
		return r.updateErr
	}
	r.updates++
	r.record = *a
	return nil
}
func (r *failingActressRepo) FindByID(context.Context, uint) (*models.Actress, error) {
	if r.findByIDErr != nil {
		return nil, r.findByIDErr
	}
	if r.findByIDResult != nil {
		return r.findByIDResult, nil
	}
	if r.record.ID != 0 {
		cp := r.record
		return &cp, nil
	}
	return &models.Actress{DMMID: 1, FirstName: "Fallback"}, nil
}
func (r *failingActressRepo) FindByDMMID(context.Context, int) (*models.Actress, error) {
	if r.dmmErr != nil {
		return nil, r.dmmErr
	}
	return nil, database.ErrNotFound
}
func (r *failingActressRepo) Delete(context.Context, uint) error { return r.deleteErr }
func (r *failingActressRepo) Search(context.Context, string) ([]models.Actress, error) {
	return nil, r.searchErr
}
func (r *failingActressRepo) Count(context.Context) (int64, error) { return 0, r.countErr }
func (r *failingActressRepo) CountCatalog(context.Context, database.ActressCatalogQuery) (int64, error) {
	return 0, r.countErr
}
func (r *failingActressRepo) ListCatalog(context.Context, database.ActressCatalogQuery) ([]models.Actress, error) {
	return nil, r.listSortedErr
}
func (r *failingActressRepo) PreviewMerge(context.Context, uint, uint) (*database.ActressMergePreview, error) {
	if r.previewMergeErr != nil {
		return nil, r.previewMergeErr
	}
	return &database.ActressMergePreview{Target: models.Actress{ID: 1}, Source: models.Actress{ID: 2}, ProposedMerged: models.Actress{ID: 1}}, nil
}
func (r *failingActressRepo) Merge(context.Context, uint, uint, map[string]string) (*database.ActressMergeResult, error) {
	if r.mergeErr != nil {
		return nil, r.mergeErr
	}
	return &database.ActressMergeResult{MergedActress: models.Actress{ID: 1}}, nil
}
func (r *failingActressRepo) List(context.Context, int, int) ([]models.Actress, error) {
	r.listCalls++
	if r.listCalls == r.failList {
		return nil, errors.New("stream repository unavailable")
	}
	if r.listCalls > len(r.chunks) {
		return nil, nil
	}
	return r.chunks[r.listCalls-1], nil
}

type failingTransRepo struct {
	database.ActressTranslationRepositoryInterface
	err error
}

func (r *failingTransRepo) FindByActressIDsAndLanguage(context.Context, []uint, string) (map[uint][]models.ActressTranslation, error) {
	return nil, r.err
}

type disconnectedExportWriter struct {
	*httptest.ResponseRecorder
	failAt, calls int
}

func (w *disconnectedExportWriter) Write(p []byte) (int, error) {
	w.calls++
	if w.calls >= w.failAt {
		return 0, errors.New("client disconnected")
	}
	return w.ResponseRecorder.Write(p)
}

func TestActressCRUDAndErrorPaths(t *testing.T) {
	t.Run("search special chars", func(t *testing.T) {
		repo := testkit.NewMockActressRepo(t)
		require.NoError(t, repo.Create(t.Context(), &models.Actress{DMMID: 1, FirstName: "Yui", LastName: "Hatano"}))
		r := singleRouter("GET", "/actresses/search", searchActresses(depsFor(repo)))
		for _, q := range []string{"%", "_", "*", "../", "<script>", "';alert(1)//"} {
			w := doReq(r, "GET", "/actresses/search?q="+q, "")
			assert.True(t, w.Code == 200 || w.Code == 400)
		}
	})
	t.Run("delete table", func(t *testing.T) {
		for _, tc := range []struct {
			id, want string
			code     int
		}{
			{"1", "actress deleted", 200}, {"999", "actress not found", 404},
			{"abc", "invalid actress id", 400}, {"0", "invalid actress id", 400}, {"-1", "invalid actress id", 400},
		} {
			repo := testkit.NewMockActressRepo(t)
			if tc.id == "1" {
				require.NoError(t, repo.Create(t.Context(), &models.Actress{DMMID: 100, FirstName: "Test"}))
			}
			w := doReq(singleRouter("DELETE", "/actresses/:id", deleteActress(depsFor(repo))), "DELETE", "/actresses/"+tc.id, "")
			assert.Equal(t, tc.code, w.Code)
			assert.Contains(t, w.Body.String(), tc.want)
		}
	})
	t.Run("handler errors", func(t *testing.T) {
		for _, tc := range []struct {
			name, method, route, target, body, want string
			code                                    int
			repo                                    *failingActressRepo
			h                                       func(ActressDeps) gin.HandlerFunc
		}{
			{"import bad json", "POST", "/actresses/import", "/actresses/import", "invalid json", "", 400, &failingActressRepo{}, importActresses},
			{"create bad json", "POST", "/actresses", "/actresses", "not json", "", 400, &failingActressRepo{}, createActress},
			{"create neg dmm", "POST", "/actresses", "/actresses", `{"dmm_id":-1,"first_name":"T"}`, "dmm_id must be greater than or equal to 0", 400, &failingActressRepo{}, createActress},
			{"create repo err", "POST", "/actresses", "/actresses", `{"dmm_id":1,"first_name":"T"}`, "db write failed", 500, &failingActressRepo{createErr: errors.New("db write failed")}, createActress},
			{"update invalid id", "PUT", "/actresses/:id", "/actresses/abc", `{"dmm_id":1,"first_name":"X"}`, "invalid actress id", 400, &failingActressRepo{}, updateActress},
			{"update not found", "PUT", "/actresses/:id", "/actresses/9999", `{"dmm_id":999,"first_name":"U"}`, "", 404, &failingActressRepo{findByIDErr: database.ErrNotFound}, updateActress},
			{"update find err", "PUT", "/actresses/:id", "/actresses/1", `{"dmm_id":1,"first_name":"X"}`, "connection lost", 500, &failingActressRepo{findByIDErr: errors.New("connection lost")}, updateActress},
			{"update bad json", "PUT", "/actresses/:id", "/actresses/1", "{bad", "", 400, &failingActressRepo{}, updateActress},
			{"update missing names", "PUT", "/actresses/:id", "/actresses/1", `{"dmm_id":0}`, "either first_name or japanese_name is required", 400, &failingActressRepo{}, updateActress},
			{"update repo err", "PUT", "/actresses/:id", "/actresses/1", `{"dmm_id":1,"first_name":"X"}`, "update failed", 500, &failingActressRepo{updateErr: errors.New("update failed")}, updateActress},
			{"delete find err", "DELETE", "/actresses/:id", "/actresses/1", "", "db error", 500, &failingActressRepo{findByIDErr: errors.New("db error")}, deleteActress},
			{"delete repo err", "DELETE", "/actresses/:id", "/actresses/1", "", "delete constraint", 500, &failingActressRepo{deleteErr: errors.New("delete constraint")}, deleteActress},
			{"list err", "GET", "/actresses", "/actresses", "", "list fail", 500, &failingActressRepo{listSortedErr: errors.New("list fail")}, listActresses},
			{"search err", "GET", "/actresses/search", "/actresses/search?q=test", "", "internal server error", 500, &failingActressRepo{searchErr: errors.New("search fail")}, searchActresses},
			{"get err", "GET", "/actresses/:id", "/actresses/1", "", "lookup unavailable", 500, &failingActressRepo{findByIDErr: errors.New("lookup unavailable")}, getActress},
			{"preview bad json", "POST", "/p", "/p", "not json", "", 400, &failingActressRepo{}, previewActressMerge},
			{"preview not found", "POST", "/p", "/p", `{"target_id":1,"source_id":999}`, "", 404, &failingActressRepo{previewMergeErr: database.ErrNotFound}, previewActressMerge},
			{"merge bad json", "POST", "/m", "/m", "not json", "", 400, &failingActressRepo{}, mergeActresses},
			{"merge unique conflict", "POST", "/m", "/m", `{"target_id":1,"source_id":2,"resolutions":{"dmm_id":"source"}}`, "", 409, &failingActressRepo{mergeErr: database.ErrActressMergeUniqueConstraint}, mergeActresses},
		} {
			t.Run(tc.name, func(t *testing.T) {
				w := doReq(singleRouter(tc.method, tc.route, tc.h(depsFor(tc.repo))), tc.method, tc.target, tc.body)
				assert.Equal(t, tc.code, w.Code)
				if tc.want != "" {
					assert.Contains(t, w.Body.String(), tc.want)
				}
			})
		}
	})
	t.Run("update dmm lookup failure and duplicate conflict", func(t *testing.T) {
		orig := models.Actress{ID: 1, DMMID: 10, FirstName: "Original"}
		fr := &failingActressRepo{record: orig, dmmErr: errors.New("DMM lookup unavailable")}
		w := doReq(singleRouter("PUT", "/actresses/:id", updateActress(depsFor(fr))), "PUT", "/actresses/1", `{"first_name":"Changed","dmm_id":20}`)
		require.Equal(t, 500, w.Code)
		require.Contains(t, w.Body.String(), "DMM lookup unavailable")
		require.Zero(t, fr.updates)
		require.Equal(t, orig, fr.record)

		repo := testkit.NewMockActressRepo(t)
		a1 := models.Actress{DMMID: 10, FirstName: "Original"}
		a2 := models.Actress{DMMID: 20, FirstName: "Other"}
		require.NoError(t, repo.Create(t.Context(), &a1))
		require.NoError(t, repo.Create(t.Context(), &a2))
		w = doReq(singleRouter("PUT", "/actresses/:id", updateActress(depsFor(repo))), "PUT", "/actresses/"+uid(a1.ID), `{"first_name":"Changed","dmm_id":20}`)
		require.Equal(t, 409, w.Code)
		require.Contains(t, w.Body.String(), "already used")
		s1, err := repo.FindByID(t.Context(), a1.ID)
		require.NoError(t, err)
		assert.Equal(t, "Original", s1.FirstName)
		s2, err := repo.FindByID(t.Context(), a2.ID)
		require.NoError(t, err)
		assert.Equal(t, "Other", s2.FirstName)
	})
	t.Run("real db list get create and translations", func(t *testing.T) {
		_, repos, r := newActressDB(t)
		act := &models.Actress{DMMID: 1, FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣"}
		require.NoError(t, repos.ActressRepo.Create(t.Context(), act))
		require.NoError(t, repos.ActressTranslationRepo.Upsert(t.Context(), &models.ActressTranslation{ActressID: act.ID, Language: "en", FirstName: "Yui EN", LastName: "Hatano EN"}))

		w := doReq(r, "GET", "/api/v1/actresses?include_translations=en&limit=10", "")
		assert.Equal(t, 200, w.Code)
		var list actressesResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
		require.Len(t, list.Actresses, 1)
		assert.Equal(t, "Yui EN", list.Actresses[0].Translations[0].FirstName)

		nilTrans := depsFor(repos.ActressRepo)
		w = doReq(singleRouter("GET", "/actresses", listActresses(nilTrans)), "GET", "/actresses?include_translations=en&limit=10", "")
		list = actressesResponse{}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
		assert.Empty(t, list.Actresses[0].Translations)

		errTrans := ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repos.ActressRepo}, TranslationRepos: database.TranslationRepos{ActressTranslationRepo: &failingTransRepo{err: errors.New("fail")}}}
		assert.Equal(t, 200, doReq(singleRouter("GET", "/actresses", listActresses(errTrans)), "GET", "/actresses?include_translations=en", "").Code)

		assert.Equal(t, 404, doReq(r, "GET", "/api/v1/actresses/99999", "").Code)
		assert.Equal(t, 400, doReq(r, "GET", "/api/v1/actresses/abc", "").Code)
		w = doReq(singleRouter("GET", "/actresses/:id", getActress(nilTrans)), "GET", "/actresses/"+uid(act.ID)+"?include_translations=en", "")
		assert.Equal(t, 200, w.Code)
		var fetched models.Actress
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &fetched))
		assert.Empty(t, fetched.Translations)

		w = doReq(r, "POST", "/api/v1/actresses", `{"dmm_id":100,"first_name":"Test","last_name":"Actress","japanese_name":"テスト","thumb_url":"https://example.com/img.jpg","aliases":"Alias1"}`)
		assert.Equal(t, 201, w.Code)
		var created models.Actress
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
		assert.True(t, created.Verified)
		assert.Equal(t, database.ActressOriginUser, created.Origin)
	})
}

type stubActressAliasRepo struct {
	database.ActressAliasRepositoryInterface
	getAliasGroup func(context.Context, string) (database.AliasGroup, error)
}

func (r *stubActressAliasRepo) GetAliasGroup(ctx context.Context, name string) (database.AliasGroup, error) {
	return r.getAliasGroup(ctx, name)
}

type stubActressRepo struct {
	database.ActressRepositoryInterface
	importUpsertWithOptions func(context.Context, *models.Actress, database.ActressImportOptions) (*database.ActressImportResult, error)
	listCandidates          func(context.Context, int, int) ([]models.Actress, error)
	countCandidates         func(context.Context) (int64, error)
	findByID                func(context.Context, uint) (*models.Actress, error)
	promoteCandidate        func(context.Context, uint, string, string, string, string) error
}

func (r *stubActressRepo) ImportUpsertWithOptions(ctx context.Context, a *models.Actress, opts database.ActressImportOptions) (*database.ActressImportResult, error) {
	return r.importUpsertWithOptions(ctx, a, opts)
}
func (r *stubActressRepo) ListCandidates(ctx context.Context, limit, offset int) ([]models.Actress, error) {
	return r.listCandidates(ctx, limit, offset)
}
func (r *stubActressRepo) CountCandidates(ctx context.Context) (int64, error) {
	return r.countCandidates(ctx)
}
func (r *stubActressRepo) FindByID(ctx context.Context, id uint) (*models.Actress, error) {
	return r.findByID(ctx, id)
}
func (r *stubActressRepo) PromoteCandidate(ctx context.Context, id uint, f, l, j, th string) error {
	return r.promoteCandidate(ctx, id, f, l, j, th)
}

func TestGetAliasGroupAndCatalogFilters(t *testing.T) {
	_, repos, r := newActressDB(t)
	for _, a := range []models.ActressAlias{
		{AliasName: "青木桃", CanonicalName: "新セリナ"}, {AliasName: "朝日芹奈", CanonicalName: "新セリナ"},
		{AliasName: "堤セリナ", CanonicalName: "新セリナ"}, {AliasName: "与田さくら", CanonicalName: "尾崎えりか"},
	} {
		require.NoError(t, repos.ActressAliasRepo.Create(t.Context(), &a))
	}
	for _, tc := range []struct {
		query, wantCanon string
		code, wantLen    int
	}{
		{"?name=" + url.QueryEscape("朝日芹奈"), "新セリナ", 200, 4},
		{"?name=" + url.QueryEscape("新セリナ"), "新セリナ", 200, 4},
		{"?name=" + url.QueryEscape("弥生みづき"), "", 200, 0},
		{"", "", 400, 0}, {"?name=%20%20%20", "", 400, 0},
	} {
		w := doReq(r, "GET", "/api/v1/actresses/alias-group"+tc.query, "")
		assert.Equal(t, tc.code, w.Code)
		if tc.code == 200 {
			var resp aliasGroupResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			assert.Equal(t, tc.wantCanon, resp.Canonical)
			assert.Len(t, resp.Names, tc.wantLen)
		}
	}
	w := doReq(singleRouter("GET", "/actresses/alias-group", getAliasGroup(ActressDeps{})), "GET", "/actresses/alias-group?name=x", "")
	require.Equal(t, 200, w.Code)
	var empty aliasGroupResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &empty))
	assert.Empty(t, empty.Canonical)

	aliasErrRepo := &stubActressAliasRepo{
		getAliasGroup: func(_ context.Context, name string) (database.AliasGroup, error) {
			assert.Equal(t, "朝日芹奈", name)
			return database.AliasGroup{}, errors.New("db unavailable")
		},
	}
	assert.Equal(t, 500, doReq(singleRouter("GET", "/actresses/alias-group", getAliasGroup(ActressDeps{ContentRepos: database.ContentRepos{ActressAliasRepo: aliasErrRepo}})), "GET", "/actresses/alias-group?name="+url.QueryEscape("朝日芹奈"), "").Code)

	for _, p := range []url.Values{
		{"filter": {"unknown"}}, {"filter": {"has_dmm OR 1=1"}}, {"filter": {"has_dmm,missing_thumbnail"}},
		{"filter": {"has_dmm"}, "sort_by": {"unknown"}}, {"filter": {"has_dmm"}, "sort_order": {"sideways"}},
	} {
		assert.Equal(t, 400, doReq(singleRouter("GET", "/actresses", listActresses(ActressDeps{})), "GET", "/actresses?"+p.Encode(), "").Code)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, q := range []string{"", "23"} {
		w := httptest.NewRecorder()
		singleRouter("GET", "/actresses", listActresses(depsFor(repos.ActressRepo))).ServeHTTP(w, httptest.NewRequest("GET", "/actresses?"+url.Values{"filter": {"has_dmm"}, "q": {q}}.Encode(), nil).WithContext(ctx))
		assert.Equal(t, 500, w.Code)
		assert.Contains(t, w.Body.String(), "context canceled")
	}
}

func TestExportActressesFailures(t *testing.T) {
	records := []models.Actress{{ID: 1, FirstName: "First"}, {ID: 2, FirstName: "Second"}}
	first, _ := json.Marshal(records[0])
	second, _ := json.Marshal(records[1])
	for _, tc := range []struct {
		name              string
		failAt, listCalls int
		prefix            string
	}{
		{"opening bracket", 1, 1, ""}, {"first record", 2, 1, "["},
		{"separator", 3, 1, "[" + string(first) + "\n"},
		{"closing bracket", 5, 2, "[" + string(first) + "\n," + string(second) + "\n"},
	} {
		t.Run("writer/"+tc.name, func(t *testing.T) {
			repo := &failingActressRepo{chunks: [][]models.Actress{records}}
			w := &disconnectedExportWriter{ResponseRecorder: httptest.NewRecorder(), failAt: tc.failAt}
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("GET", "/actresses/export", nil)
			exportActresses(depsFor(repo))(c)
			require.Equal(t, tc.failAt, w.calls)
			require.Equal(t, tc.listCalls, repo.listCalls)
			require.Equal(t, tc.prefix, w.Body.String())
			require.False(t, json.Valid(w.Body.Bytes()))
		})
	}
	for _, after := range []bool{false, true} {
		failAt := 1
		var chunks [][]models.Actress
		if after {
			failAt, chunks = 2, [][]models.Actress{{{ID: 1, FirstName: "First"}}}
		}
		repo := &failingActressRepo{chunks: chunks, failList: failAt}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest("GET", "/actresses/export", nil)
		exportActresses(depsFor(repo))(c)
		require.Equal(t, failAt, repo.listCalls)
		if after {
			require.False(t, json.Valid(rec.Body.Bytes()))
			require.Contains(t, rec.Body.String(), "First")
		} else {
			require.Equal(t, 500, rec.Code)
			require.True(t, json.Valid(rec.Body.Bytes()))
		}
	}
}

func TestImportActressesOptionsAndLegacyOverride(t *testing.T) {
	importCalls := 0
	importRepo := &stubActressRepo{
		importUpsertWithOptions: func(_ context.Context, a *models.Actress, opts database.ActressImportOptions) (*database.ActressImportResult, error) {
			importCalls++
			assert.Equal(t, 123, a.DMMID)
			assert.Empty(t, a.FirstName)
			assert.Equal(t, database.ActressImportOptions{OverwriteNames: true}, opts)
			return &database.ActressImportResult{Outcome: "unchanged"}, nil
		},
	}
	w := doReq(singleRouter("POST", "/actresses/import", importActresses(depsFor(importRepo))), "POST", "/actresses/import", `{"overwrite_names":true,"actresses":[{"dmm_id":123},{"dmm_id":-1},{}]}`)
	require.Equal(t, 1, importCalls)
	require.Equal(t, 200, w.Code)
	var sum importSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &sum))
	assert.Equal(t, importSummaryResponse{Skipped: 1, Errors: 2, Unchanged: 1}, sum)

	repo := testkit.NewMockActressRepo(t)
	r := gin.New()
	r.POST("/import", importActresses(depsFor(repo)))
	r.PUT("/actresses/:id", updateActress(depsFor(repo)))
	legacy := models.Actress{DMMID: 9732, FirstName: "Legacy", LastName: "Keep", ThumbURL: "keep.jpg", Origin: database.ActressOriginImport, Verified: true}
	require.NoError(t, repo.GetDB().Create(&legacy).Error)
	call := func(method, path, body string, code int) importSummaryResponse {
		res := doReq(r, method, path, body)
		require.Equal(t, code, res.Code, res.Body.String())
		var s importSummaryResponse
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &s))
		return s
	}
	require.Equal(t, 1, call("POST", "/import", `{"overwrite_names":true,"actresses":[{"dmm_id":9732,"first_name":"Forbidden","aliases":"Replacement","managed":true,"import_names_managed":true,"origin":"import"}]}`, 200).Updated)
	got, err := repo.FindByID(t.Context(), legacy.ID)
	require.NoError(t, err)
	require.Equal(t, "Legacy", got.FirstName)
	require.Equal(t, "Replacement", got.Aliases)
	require.Equal(t, 1, call("POST", "/import", `{"overwrite_names":true,"overwrite_legacy_names":true,"actresses":[{"dmm_id":9732,"first_name":"Allowed","aliases":"Replacement"}]}`, 200).Updated)
	got, err = repo.FindByID(t.Context(), legacy.ID)
	require.NoError(t, err)
	require.Equal(t, "Allowed", got.FirstName)
	require.Equal(t, 1, call("POST", "/import", `{"overwrite_names":true,"actresses":[{"dmm_id":9732,"last_name":"Forbidden","aliases":"Replacement"}]}`, 200).Protected)
	call("PUT", "/actresses/"+uid(legacy.ID), `{"dmm_id":9732,"first_name":"Manual","last_name":"Keep","thumb_url":"keep.jpg","aliases":"Replacement"}`, 200)
	require.Equal(t, 1, call("POST", "/import", `{"overwrite_names":true,"overwrite_legacy_names":true,"actresses":[{"dmm_id":9732,"first_name":"Forbidden","aliases":"Replacement"}]}`, 200).Protected)
	got, err = repo.FindByID(t.Context(), legacy.ID)
	require.NoError(t, err)
	require.Equal(t, "Manual", got.FirstName)
	require.Equal(t, database.ActressOriginUser, got.Origin)
	call("POST", "/import", `{"overwrite_legacy_names":true,"actresses":[{"dmm_id":98765,"first_name":"Must not create"}]}`, 400)
	_, err = repo.FindByDMMID(t.Context(), 98765)
	require.Error(t, err)
}

func TestCreditEndpointsAndCollisions(t *testing.T) {
	t.Run("validation and missing db", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			h    func(ActressDeps) gin.HandlerFunc
		}{{"promote", PromoteCandidate}, {"resolve", ResolveCollision}, {"override", UpdateCreditOverride}, {"suppress", SuppressCredit}} {
			r := singleRouter("POST", "/:id", tc.h(ActressDeps{}))
			assert.Equal(t, 400, doReq(r, "POST", "/bad", "{}").Code)
			assert.Equal(t, 400, doReq(r, "POST", "/1", "{").Code)
			if tc.name != "promote" {
				w := doReq(r, "POST", "/1", "{}")
				assert.Equal(t, 500, w.Code)
				assert.Contains(t, w.Body.String(), "database not configured")
			}
		}
		_, repos, _ := newActressDB(t)
		deps := NewActressDeps(repos.ContentRepos, repos.TranslationRepos)
		deps.DB = nil
		w := doReq(singleRouter("GET", "/collisions", ListCollisions(deps)), "GET", "/collisions?movie_id=missing", "")
		assert.Equal(t, 500, w.Code)
		assert.Contains(t, w.Body.String(), databaseNotConfiguredError)
	})
	t.Run("lifecycle", func(t *testing.T) {
		db, _, r := newActressDB(t)
		act := models.Actress{FirstName: "Candidate", LastName: "Name", ThumbURL: "original", Origin: "scrape"}
		movie := models.Movie{ContentID: "api-credit", ID: "api-credit", Title: "Test"}
		require.NoError(t, db.Create(&act).Error)
		require.NoError(t, db.Create(&movie).Error)
		credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: act.ID, Origin: "scrape"}
		require.NoError(t, db.Create(&credit).Error)
		col := models.CreditCollision{MovieContentID: movie.ContentID, CreditID: credit.ID, Field: models.CreditFieldCreditedName, ReportedValue: "Reported", Status: models.CollisionStatusOpen}
		require.NoError(t, db.Create(&col).Error)

		assert.Equal(t, 400, doReq(r, "GET", "/api/v1/actresses/collisions", "").Code)
		assert.Contains(t, doReq(r, "GET", "/api/v1/actresses/collisions?movie_id=api-credit", "").Body.String(), "Reported")
		assert.Equal(t, 404, doReq(r, "POST", "/api/v1/actresses/candidates/999/promote", "{}").Code)
		assert.Equal(t, 200, doReq(r, "POST", "/api/v1/actresses/candidates/"+uid(act.ID)+"/promote", "{}").Code)
		require.NoError(t, db.First(&movie, "content_id = ?", movie.ContentID).Error)
		afterPromo := movie.RenderGeneration
		assert.Equal(t, 200, doReq(r, "PUT", "/api/v1/actresses/"+uid(act.ID), `{"first_name":"Candidate","last_name":"Name","thumb_url":"original","aliases":"Matching Evidence"}`).Code)
		require.NoError(t, db.First(&movie, "content_id = ?", movie.ContentID).Error)
		assert.Equal(t, afterPromo, movie.RenderGeneration)
		assert.Equal(t, 409, doReq(r, "POST", "/api/v1/actresses/candidates/"+uid(act.ID)+"/promote", "{}").Code)
		assert.Equal(t, 400, doReq(r, "POST", "/api/v1/actresses/collisions/"+uid(col.ID)+"/resolve", `{"resolution":"invalid"}`).Code)
		for _, a := range []string{"override", "suppress"} {
			assert.Equal(t, 404, doReq(r, "POST", "/api/v1/actresses/credits/999/"+a, "{}").Code)
		}
		assert.Equal(t, 200, doReq(r, "POST", "/api/v1/actresses/credits/"+uid(credit.ID)+"/override", `{"override_name":"Per movie","user_override":true}`).Code)
		require.NoError(t, db.First(&movie, "content_id = ?", movie.ContentID).Error)
		afterOvr := movie.RenderGeneration
		assert.Equal(t, 200, doReq(r, "POST", "/api/v1/actresses/credits/"+uid(credit.ID)+"/override", `{"override_name":"Per movie","user_override":true}`).Code)
		require.NoError(t, db.First(&movie, "content_id = ?", movie.ContentID).Error)
		assert.Equal(t, afterOvr, movie.RenderGeneration)
		assert.Equal(t, 200, doReq(r, "POST", "/api/v1/actresses/credits/"+uid(credit.ID)+"/suppress", `{"suppressed":true}`).Code)
		assert.Equal(t, 409, doReq(r, "POST", "/api/v1/actresses/collisions/"+uid(col.ID)+"/resolve", `{"resolution":"keep_identity"}`).Code)
		require.NoError(t, db.Close())
		for _, p := range []struct{ m, u, b string }{
			{"GET", "/api/v1/actresses/candidates", ""}, {"GET", "/api/v1/actresses/collisions?movie_id=api-credit", ""},
			{"POST", "/api/v1/actresses/credits/" + uid(credit.ID) + "/override", "{}"},
			{"POST", "/api/v1/actresses/credits/" + uid(credit.ID) + "/suppress", "{}"},
		} {
			assert.Equal(t, 500, doReq(r, p.m, p.u, p.b).Code)
		}
	})
	t.Run("collision keep identity and allowed resolutions", func(t *testing.T) {
		db, repos, r := newActressDB(t)
		require.NoError(t, repos.ActressRepo.Create(t.Context(), &models.Actress{DMMID: 42, JapaneseName: "正規アイドル", Verified: true, Origin: "user"}))
		m := &models.Movie{ContentID: "mov-1", ID: "mov-1", Credits: []models.MovieCredit{{MovieContentID: "mov-1", CreditedName: "まったく違う名前", Source: "dmm", Origin: "scrape", Scraped: models.Actress{DMMID: 42}}}}
		_, err := repos.MovieRepo.UpsertWithTranslations(t.Context(), m, nil, nil)
		require.NoError(t, err)
		open, err := repos.CreditCollisionRepo.ListOpenByMovie(t.Context(), "mov-1")
		require.NoError(t, err)
		require.Len(t, open, 1)
		w := doReq(r, "POST", "/api/v1/actresses/collisions/"+uid(open[0].ID)+"/resolve", `{"resolution":"keep_identity"}`)
		require.Equal(t, 200, w.Code)
		var resp struct {
			RemainingOpen int `json:"remaining_open"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, 0, resp.RemainingOpen)
		stillOpen, err := repos.CreditCollisionRepo.HasOpenForMovie(t.Context(), "mov-1")
		require.NoError(t, err)
		assert.False(t, stillOpen)

		cand := models.Actress{FirstName: "Candidate", LastName: "Identity", Origin: "scrape"}
		other := models.Actress{DMMID: 1034095, FirstName: "Nagisa", LastName: "Hazuki", JapaneseName: "葉月渚", Verified: true, Origin: "user"}
		mov := models.Movie{ContentID: "allowed-actions", ID: "allowed-actions"}
		require.NoError(t, db.Create(&cand).Error)
		require.NoError(t, db.Create(&other).Error)
		require.NoError(t, db.Create(&mov).Error)
		cr := models.MovieCredit{MovieContentID: mov.ContentID, ActressID: cand.ID, CreditedName: "Identity Candidate"}
		require.NoError(t, db.Create(&cr).Error)
		col := models.CreditCollision{CreditID: cr.ID, MovieContentID: mov.ContentID, Field: models.CreditFieldIdentityLink, ReportedValue: "Identity Candidate", CanonicalValue: "Identity Candidate", Status: models.CollisionStatusOpen}
		require.NoError(t, db.Create(&col).Error)
		w = doReq(r, "GET", "/api/v1/actresses/collisions?movie_id=allowed-actions", "")
		require.Equal(t, 200, w.Code)
		var lr struct {
			Collisions []struct {
				Allowed          []string        `json:"allowed_resolutions"`
				CurrentActressID uint            `json:"current_actress_id"`
				CurrentActress   *models.Actress `json:"current_actress"`
			} `json:"collisions"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &lr))
		require.Len(t, lr.Collisions, 1)
		assert.ElementsMatch(t, []string{models.CollisionResolutionAdoptCanonical, models.CollisionResolutionReassign}, lr.Collisions[0].Allowed)
		require.NotNil(t, lr.Collisions[0].CurrentActress)
		assert.Equal(t, cand.ID, lr.Collisions[0].CurrentActressID)
		require.NoError(t, db.Model(&cr).Update("actress_id", other.ID).Error)
		assert.Equal(t, 200, doReq(r, "GET", "/api/v1/actresses/collisions?movie_id=allowed-actions", "").Code)
		require.NoError(t, db.Model(&cr).Update("actress_id", cand.ID).Error)
		assert.Equal(t, 400, doReq(r, "POST", "/api/v1/actresses/collisions/"+uid(col.ID)+"/resolve", `{"resolution":"keep_identity"}`).Code)

		orphan := models.CreditCollision{CreditID: 999, MovieContentID: "orphan-policy", Field: models.CreditFieldCreditedName, Status: models.CollisionStatusOpen}
		require.NoError(t, db.Create(&orphan).Error)
		w = doReq(r, "GET", "/api/v1/actresses/collisions?movie_id=orphan-policy", "")
		assert.Equal(t, 500, w.Code)
		assert.Contains(t, w.Body.String(), "load collision credit 999")
		assert.Equal(t, 404, doReq(r, "POST", "/api/v1/actresses/collisions/"+uid(orphan.ID)+"/resolve", `{"resolution":"keep_identity"}`).Code)

		ownerA := models.Actress{JapaneseName: "Owner A", Verified: true, Origin: database.ActressOriginUser}
		ownerB := models.Actress{JapaneseName: "Owner B", Verified: true, Origin: database.ActressOriginUser}
		require.NoError(t, db.Create(&ownerA).Error)
		require.NoError(t, db.Create(&ownerB).Error)
		require.NoError(t, repos.ActressAliasRepo.Create(t.Context(), &models.ActressAlias{AliasName: "Stage Name", CanonicalName: ownerA.JapaneseName}))
		am := models.Movie{ContentID: "alias-conflict", ID: "alias-conflict", RenderGeneration: 9}
		require.NoError(t, db.Create(&am).Error)
		acr := models.MovieCredit{MovieContentID: am.ContentID, ActressID: ownerB.ID, CreditedName: "Ｓｔａｇｅ　Ｎａｍｅ"}
		require.NoError(t, db.Create(&acr).Error)
		acol := models.CreditCollision{CreditID: acr.ID, MovieContentID: am.ContentID, Field: models.CreditFieldCreditedName, ReportedValue: acr.CreditedName, CanonicalValue: ownerB.JapaneseName, Status: models.CollisionStatusOpen}
		require.NoError(t, db.Create(&acol).Error)
		assert.Equal(t, 409, doReq(r, "POST", "/api/v1/actresses/collisions/"+uid(acol.ID)+"/resolve", `{"resolution":"adopt_alias"}`).Code)
		found, err := repos.ActressAliasRepo.FindByAliasName(t.Context(), "stage name")
		require.NoError(t, err)
		assert.Equal(t, ownerA.JapaneseName, found.CanonicalName)
	})
}

func TestCandidateDismissalAndPromotion(t *testing.T) {
	t.Run("dismissal routes pagination and validation", func(t *testing.T) {
		db, _, r := newActressDB(t)
		ts := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		cands := []models.Actress{
			{FirstName: "First", Origin: database.ActressOriginScrape, UpdatedAt: ts},
			{FirstName: "Second", Origin: database.ActressOriginScrape, UpdatedAt: ts},
			{FirstName: "Third", Origin: database.ActressOriginScrape, UpdatedAt: ts},
			{FirstName: "Verified", Verified: true, Origin: database.ActressOriginUser, UpdatedAt: ts},
		}
		require.NoError(t, db.Create(&cands).Error)
		for _, c := range cands[:2] {
			for range 2 {
				w := doReq(r, "POST", "/api/v1/actresses/candidates/"+uid(c.ID)+"/dismiss", "")
				require.Equal(t, 200, w.Code)
				require.JSONEq(t, `{"ok":true}`, w.Body.String())
			}
		}
		for _, tc := range []struct {
			q     string
			total int64
			id    uint
		}{{"", 1, cands[2].ID}, {"?dismissed=false", 1, cands[2].ID}, {"?dismissed=true&limit=1&offset=0", 2, cands[0].ID}, {"?dismissed=true&limit=1&offset=1", 2, cands[1].ID}} {
			w := doReq(r, "GET", "/api/v1/actresses/candidates"+tc.q, "")
			require.Equal(t, 200, w.Code)
			var res candidateListResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
			assert.Equal(t, tc.total, res.Total)
			assert.Equal(t, tc.id, res.Candidates[0].ID)
		}
		assert.Equal(t, 409, doReq(r, "POST", "/api/v1/actresses/candidates/"+uid(cands[0].ID)+"/promote", "").Code)
		for range 2 {
			assert.Equal(t, 200, doReq(r, "POST", "/api/v1/actresses/candidates/"+uid(cands[0].ID)+"/restore", "").Code)
		}
		assert.Equal(t, 200, doReq(r, "POST", "/api/v1/actresses/candidates/"+uid(cands[0].ID)+"/promote", "").Code)
		for _, action := range []string{"dismiss", "restore"} {
			for _, tc := range []struct {
				id   string
				code int
			}{{"0", 400}, {"-1", 400}, {"abc", 400}, {"18446744073709551616", 400}, {"99999", 404}, {uid(cands[3].ID), 409}} {
				assert.Equal(t, tc.code, doReq(r, "POST", "/api/v1/actresses/candidates/"+tc.id+"/"+action, "").Code)
			}
		}
		for _, q := range []string{"?dismissed=oops", "?dismissed="} {
			assert.Equal(t, 400, doReq(r, "GET", "/api/v1/actresses/candidates"+q, "").Code)
		}
		mr := singleRouter("GET", "/c", ListCandidates(ActressDeps{}))
		mr.POST("/c/:id/dismiss", DismissCandidate(ActressDeps{}))
		mr.POST("/c/:id/restore", RestoreCandidate(ActressDeps{}))
		for _, tc := range []struct{ m, p string }{{"GET", "/c?dismissed=true"}, {"POST", "/c/1/dismiss"}, {"POST", "/c/1/restore"}} {
			assert.Equal(t, 500, doReq(mr, tc.m, tc.p, "").Code)
		}
	})
	t.Run("list count error and promote status mapping", func(t *testing.T) {
		mr := &stubActressRepo{
			listCandidates: func(_ context.Context, limit, offset int) ([]models.Actress, error) {
				assert.Equal(t, 7, limit)
				assert.Equal(t, 3, offset)
				return []models.Actress{}, nil
			},
			countCandidates: func(context.Context) (int64, error) { return 0, errors.New("count failed") },
		}
		assert.Equal(t, 500, doReq(singleRouter("GET", "/candidates", ListCandidates(depsFor(mr))), "GET", "/candidates?limit=7&offset=3", "").Code)

		for _, tc := range []struct {
			name  string
			code  int
			setup func(*testing.T, *stubActressRepo)
		}{
			{"missing", 404, func(t *testing.T, r *stubActressRepo) {
				r.findByID = func(_ context.Context, id uint) (*models.Actress, error) {
					assert.Equal(t, uint(1), id)
					return nil, database.ErrNotFound
				}
			}},
			{"lookup err", 500, func(t *testing.T, r *stubActressRepo) {
				r.findByID = func(_ context.Context, id uint) (*models.Actress, error) {
					assert.Equal(t, uint(1), id)
					return nil, errors.New("err")
				}
			}},
			{"invalid", 400, func(t *testing.T, r *stubActressRepo) {
				r.findByID = func(_ context.Context, id uint) (*models.Actress, error) {
					assert.Equal(t, uint(1), id)
					return &models.Actress{ID: 1, FirstName: "V"}, nil
				}
				r.promoteCandidate = func(_ context.Context, id uint, f, l, j, th string) error {
					assert.Equal(t, []any{uint(1), "V", "", "", ""}, []any{id, f, l, j, th})
					return database.ErrInvalidLookup
				}
			}},
			{"already verified", 409, func(t *testing.T, r *stubActressRepo) {
				r.findByID = func(_ context.Context, id uint) (*models.Actress, error) {
					assert.Equal(t, uint(1), id)
					return &models.Actress{ID: 1, FirstName: "V"}, nil
				}
				r.promoteCandidate = func(_ context.Context, id uint, f, l, j, th string) error {
					assert.Equal(t, []any{uint(1), "V", "", "", ""}, []any{id, f, l, j, th})
					return database.ErrCandidateAlreadyVerified
				}
			}},
			{"promote err", 500, func(t *testing.T, r *stubActressRepo) {
				r.findByID = func(_ context.Context, id uint) (*models.Actress, error) {
					assert.Equal(t, uint(1), id)
					return &models.Actress{ID: 1, JapaneseName: "n"}, nil
				}
				r.promoteCandidate = func(_ context.Context, id uint, f, l, j, th string) error {
					assert.Equal(t, []any{uint(1), "", "", "n", ""}, []any{id, f, l, j, th})
					return errors.New("err")
				}
			}},
			{"refetch err", 500, func(t *testing.T, r *stubActressRepo) {
				calls := 0
				r.findByID = func(_ context.Context, id uint) (*models.Actress, error) {
					assert.Equal(t, uint(1), id)
					calls++
					if calls == 1 {
						return &models.Actress{ID: 1, JapaneseName: "n"}, nil
					}
					return nil, errors.New("err")
				}
				r.promoteCandidate = func(_ context.Context, id uint, f, l, j, th string) error {
					assert.Equal(t, []any{uint(1), "", "", "n", ""}, []any{id, f, l, j, th})
					return nil
				}
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := &stubActressRepo{}
				tc.setup(t, r)
				assert.Equal(t, tc.code, doReq(singleRouter("POST", "/candidates/:id/promote", PromoteCandidate(depsFor(r))), "POST", "/candidates/1/promote", "{}").Code)
			})
		}
	})
	t.Run("promote normalizes canonical fields", func(t *testing.T) {
		for _, tc := range []struct {
			name, body, wantF, wantL, wantJ, wantT string
			cand                                   models.Actress
			code                                   int
		}{
			{"clear all", `{"first_name":" ","last_name":"\t","japanese_name":"  ","thumb_url":"\n"}`, "", "", "", "", models.Actress{FirstName: "S", LastName: "P", JapaneseName: "候", ThumbURL: "https://e.t/s.jpg"}, 400},
			{"omitted kept", `{"first_name":"  O  "}`, "O", "P", "候", "https://e.t/s.jpg", models.Actress{FirstName: "S", LastName: "P", JapaneseName: "候", ThumbURL: "https://e.t/s.jpg"}, 200},
			{"clear optional", `{"last_name":"","japanese_name":"","thumb_url":""}`, "S", "", "", "", models.Actress{FirstName: "S", LastName: "P", JapaneseName: "候", ThumbURL: "https://e.t/s.jpg"}, 200},
			{"clear first keep jp", `{"first_name":""}`, "", "P", "候", "https://e.t/s.jpg", models.Actress{FirstName: "S", LastName: "P", JapaneseName: "候", ThumbURL: "https://e.t/s.jpg"}, 200},
			{"clear first no jp", `{"first_name":""}`, "", "", "", "", models.Actress{FirstName: "S", LastName: "P"}, 400},
			{"bad thumb", `{"thumb_url":"not a url"}`, "", "", "", "", models.Actress{FirstName: "S"}, 400},
			{"ftp thumb", `{"thumb_url":"ftp://e.t/i.jpg"}`, "", "", "", "", models.Actress{FirstName: "S"}, 400},
			{"http thumb", `{"thumb_url":"http://e.t/i.jpg"}`, "S", "", "", "http://e.t/i.jpg", models.Actress{FirstName: "S"}, 200},
			{"trim overrides", `{"first_name":" A ","last_name":" B ","thumb_url":" https://e.t/o.jpg "}`, "A", "B", "", "https://e.t/o.jpg", models.Actress{FirstName: "S"}, 200},
			{"id only empty", `{}`, "", "", "", "", models.Actress{DMMID: 701}, 400},
			{"id only ws", "  \n\t", "", "", "", "", models.Actress{DMMID: 702}, 400},
			{"last only", `{}`, "", "", "", "", models.Actress{LastName: "Only"}, 400},
			{"jp only", `{"japanese_name":"  日本名  "}`, "", "", "日本名", "", models.Actress{}, 200},
			{"first only", `{"first_name":"  First  "}`, "First", "", "", "", models.Actress{}, 200},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db, _, r := newActressDB(t)
				tc.cand.Origin = database.ActressOriginScrape
				tc.cand.AmbiguityQuarantined = true
				require.NoError(t, db.Create(&tc.cand).Error)
				w := doReq(r, "POST", "/api/v1/actresses/candidates/"+uid(tc.cand.ID)+"/promote", tc.body)
				require.Equal(t, tc.code, w.Code, w.Body.String())
				var stored models.Actress
				require.NoError(t, db.First(&stored, tc.cand.ID).Error)
				if tc.code == 200 {
					assert.True(t, stored.Verified)
					assert.Equal(t, models.Actress{FirstName: tc.wantF, LastName: tc.wantL, JapaneseName: tc.wantJ, ThumbURL: tc.wantT}.FirstName, stored.FirstName)
					assert.Equal(t, tc.wantL, stored.LastName)
					assert.Equal(t, tc.wantJ, stored.JapaneseName)
					assert.Equal(t, tc.wantT, stored.ThumbURL)
				} else {
					assert.False(t, stored.Verified)
					assert.True(t, stored.AmbiguityQuarantined)
				}
			})
		}
	})
}

func TestMergeTranslationsPoliciesAndQuarantine(t *testing.T) {
	t.Run("merge source canonical translation sync", func(t *testing.T) {
		for _, withSrcTrans := range []bool{true, false} {
			db, _, r := newActressDB(t)
			tgt := models.Actress{FirstName: "Target", LastName: "Person", Verified: true, Origin: database.ActressOriginUser}
			src := models.Actress{FirstName: "Source", LastName: "Person", Verified: true, Origin: database.ActressOriginUser}
			require.NoError(t, db.Create(&tgt).Error)
			require.NoError(t, db.Create(&src).Error)
			require.NoError(t, db.Create(&models.ActressTranslation{ActressID: tgt.ID, Language: "en", DisplayName: "Stale", SourceName: tgt.FullName()}).Error)
			var srcTrID uint
			if withSrcTrans {
				tr := models.ActressTranslation{ActressID: src.ID, Language: "en", DisplayName: "Fresh", SourceName: src.FullName()}
				require.NoError(t, db.Create(&tr).Error)
				srcTrID = tr.ID
			}
			body := fmt.Sprintf(`{"target_id":%d,"source_id":%d,"resolutions":{"first_name":"source","last_name":"source"}}`, tgt.ID, src.ID)
			require.Equal(t, 200, doReq(r, "POST", "/api/v1/actresses/merge", body).Code)
			w := doReq(r, "GET", "/api/v1/actresses/"+uid(tgt.ID)+"?include_translations=en", "")
			require.Equal(t, 200, w.Code)
			var ret models.Actress
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ret))
			if withSrcTrans {
				require.Len(t, ret.Translations, 1)
				assert.Equal(t, srcTrID, ret.Translations[0].ID)
			} else {
				assert.Empty(t, ret.Translations)
			}
		}
	})
	t.Run("merge policy preview apply and invalid options", func(t *testing.T) {
		for _, policy := range []string{"", "fill_empty", "preserve_target"} {
			repo := testkit.NewMockActressRepo(t)
			tgt, src := models.Actress{FirstName: "桜"}, models.Actress{FirstName: "Source", LastName: "Example", DMMID: 781}
			require.NoError(t, repo.Create(t.Context(), &tgt))
			require.NoError(t, repo.Create(t.Context(), &src))
			r := gin.New()
			r.POST("/preview", previewActressMerge(depsFor(repo)))
			r.POST("/merge", mergeActresses(depsFor(repo)))
			body := fmt.Sprintf(`{"target_id":%d,"source_id":%d,"policy":%q,"resolutions":{"first_name":"source"}}`, tgt.ID, src.ID, policy)
			w := doReq(r, "POST", "/preview", body)
			require.Equal(t, 200, w.Code)
			var prev contracts.ActressMergePreviewResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &prev))
			assert.Contains(t, w.Body.String(), `"target_value":""`)
			if policy == "preserve_target" {
				assert.Empty(t, prev.ProposedMerged.LastName)
				assert.Zero(t, prev.ProposedMerged.DMMID)
			} else {
				assert.Equal(t, "Example", prev.ProposedMerged.LastName)
				assert.Equal(t, 781, prev.ProposedMerged.DMMID)
			}
			w = doReq(r, "POST", "/merge", body)
			require.Equal(t, 200, w.Code)
			var res contracts.ActressMergeResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
			assert.Equal(t, prev.ProposedMerged.DMMID, res.MergedActress.DMMID)
		}
		r := gin.New()
		d := depsFor(testkit.NewMockActressRepo(t))
		r.POST("/preview", previewActressMerge(d))
		r.POST("/merge", mergeActresses(d))
		for _, p := range []string{"/preview", "/merge"} {
			for _, opt := range []string{`"policy":"invalid"`, `"resolutions":{"aliases":"source"}`, `"resolutions":{"last_name":"invalid"}`} {
				assert.Equal(t, 400, doReq(r, "POST", p, `{"target_id":1,"source_id":2,`+opt+`}`).Code)
			}
		}
	})
	t.Run("ambiguity retained across restart and retries", func(t *testing.T) {
		ctx := context.Background()
		dsn := filepath.Join(t.TempDir(), "merge-amb.db")
		movieInput := func(id string) *models.Movie {
			return &models.Movie{ContentID: id, ID: id, Title: id, Credits: []models.MovieCredit{{MovieContentID: id, CreditedName: "Reported Alpha", Origin: string(models.CreditOriginScrape), Scraped: models.Actress{DMMID: 88201, FirstName: "Alpha", LastName: "Reported"}}}}
		}
		db := openActressDB(t, dsn)
		canonical := models.Actress{FirstName: "Beta", LastName: "Canonical", Verified: true, Origin: database.ActressOriginUser}
		require.NoError(t, db.Create(&canonical).Error)
		require.NoError(t, db.Create(&models.ActressAlias{AliasName: "Reported Alpha", CanonicalName: "Canonical Beta"}).Error)
		movies := database.NewMovieRepository(db)
		first, err := movies.Upsert(ctx, movieInput("merge-api-same"))
		require.NoError(t, err)
		candID := first.Credits[0].ActressID
		otherCand := models.Actress{FirstName: "Other", LastName: "Candidate", Origin: database.ActressOriginScrape}
		require.NoError(t, db.Create(&otherCand).Error)
		post := func(d *database.DB, tgt, src uint, res string) int {
			r := gin.New()
			g := r.Group("/api/v1")
			RegisterRoutes(g, g, depsFor(database.NewActressRepository(d)))
			return doReq(r, "POST", "/api/v1/actresses/merge", fmt.Sprintf(`{"target_id":%d,"source_id":%d,"resolutions":%s}`, tgt, src, res)).Code
		}
		require.Equal(t, 200, post(db, candID, otherCand.ID, "null"))
		require.NoError(t, db.Close())

		db = openActressDB(t, dsn)
		t.Cleanup(func() { _ = db.Close() })
		movies = database.NewMovieRepository(db)
		resolved, outcome, err := database.ResolveActressIdentityTx(db.DB, &models.Actress{DMMID: 88201, FirstName: "Alpha", LastName: "Reported"})
		require.NoError(t, err)
		require.Equal(t, database.ResolutionAmbiguous, outcome)
		require.Equal(t, candID, resolved.ID)
		same, err := movies.Upsert(ctx, movieInput("merge-api-same"))
		require.NoError(t, err)
		other, err := movies.Upsert(ctx, movieInput("merge-api-other"))
		require.NoError(t, err)
		for _, m := range []*models.Movie{same, other} {
			require.ErrorIs(t, movies.WithApplyArtifactPublicationFence(ctx, m.ContentID, m.RenderGeneration, func(*models.Movie) error { return nil }), database.ErrApplyArtifactPublicationBlocked)
		}
		counts, err := database.NewCreditCollisionRepository(db).CountOpenByMovieBatch(ctx, []string{same.ContentID, other.ContentID})
		require.NoError(t, err)
		require.EqualValues(t, 1, counts[same.ContentID])
		require.EqualValues(t, 1, counts[other.ContentID])
		require.Equal(t, 200, post(db, canonical.ID, candID, "null"))
		for _, m := range []*models.Movie{same, other} {
			after, err := movies.FindByContentID(ctx, m.ContentID)
			require.NoError(t, err)
			require.Equal(t, canonical.ID, after.Actresses[0].ID)
			require.Equal(t, m.RenderGeneration+1, after.RenderGeneration)
			require.NoError(t, movies.WithApplyArtifactPublicationFence(ctx, m.ContentID, after.RenderGeneration, func(*models.Movie) error { return nil }))
		}
	})
	t.Run("verified source closes identity gates and trigger rollback", func(t *testing.T) {
		ctx := context.Background()
		db, _, r := newActressDB(t)
		verified := models.Actress{FirstName: "Beta", LastName: "Canonical", Verified: true, Origin: database.ActressOriginUser}
		require.NoError(t, db.Create(&verified).Error)
		require.NoError(t, db.Create(&models.ActressAlias{AliasName: "Reported Alpha", CanonicalName: "Canonical Beta"}).Error)
		movies := database.NewMovieRepository(db)
		m1, err := movies.Upsert(ctx, &models.Movie{ContentID: "rev-1", ID: "rev-1", Credits: []models.MovieCredit{{MovieContentID: "rev-1", CreditedName: "Reported Alpha", Origin: "scrape", Scraped: models.Actress{DMMID: 88202, FirstName: "Alpha", LastName: "Reported"}}}})
		require.NoError(t, err)
		unrelatedCanon := models.Actress{JapaneseName: "Unrelated Canonical", Verified: true, Origin: database.ActressOriginUser}
		require.NoError(t, db.Create(&unrelatedCanon).Error)
		require.NoError(t, db.Create(&models.ActressAlias{AliasName: "Unrelated Reported", CanonicalName: "Unrelated Canonical"}).Error)
		_, err = movies.Upsert(ctx, &models.Movie{ContentID: "rev-u", ID: "rev-u", Credits: []models.MovieCredit{{MovieContentID: "rev-u", CreditedName: "Unrelated Reported", Origin: "scrape", Scraped: models.Actress{DMMID: 88203, JapaneseName: "Unrelated Reported"}}}})
		require.NoError(t, err)
		candID := m1.Credits[0].ActressID
		require.Equal(t, 200, doReq(r, "POST", "/api/v1/actresses/merge", fmt.Sprintf(`{"target_id":%d,"source_id":%d,"resolutions":{"first_name":"source","last_name":"source"}}`, candID, verified.ID)).Code)
		var surv models.Actress
		require.NoError(t, db.First(&surv, candID).Error)
		assert.True(t, surv.Verified)
		assert.Equal(t, 88202, surv.DMMID)
		assert.Equal(t, "Beta", surv.FirstName)
		after, err := movies.FindByContentID(ctx, m1.ContentID)
		require.NoError(t, err)
		require.NoError(t, movies.WithApplyArtifactPublicationFence(ctx, m1.ContentID, after.RenderGeneration, func(*models.Movie) error { return nil }))

		db2, _, r2 := newActressDB(t)
		v2 := models.Actress{FirstName: "Beta", LastName: "Canonical", Verified: true, Origin: database.ActressOriginUser}
		require.NoError(t, db2.Create(&v2).Error)
		require.NoError(t, db2.Create(&models.ActressAlias{AliasName: "Reported Alpha", CanonicalName: "Canonical Beta"}).Error)
		m2, err := database.NewMovieRepository(db2).Upsert(ctx, &models.Movie{ContentID: "rb-1", ID: "rb-1", Credits: []models.MovieCredit{{MovieContentID: "rb-1", CreditedName: "Reported Alpha", Origin: "scrape", Scraped: models.Actress{DMMID: 88204, FirstName: "Alpha", LastName: "Reported"}}}})
		require.NoError(t, err)
		require.NoError(t, db2.Exec(`CREATE TRIGGER fail_close BEFORE UPDATE OF status ON credit_collisions WHEN OLD.status = 'open' AND NEW.status = 'resolved' BEGIN SELECT RAISE(FAIL, 'boom'); END`).Error)
		assert.Equal(t, 500, doReq(r2, "POST", "/api/v1/actresses/merge", fmt.Sprintf(`{"target_id":%d,"source_id":%d}`, v2.ID, m2.Credits[0].ActressID)).Code)
		var v2a models.Actress
		require.NoError(t, db2.First(&v2a, v2.ID).Error)
		assert.Zero(t, v2a.DMMID)
	})
}
