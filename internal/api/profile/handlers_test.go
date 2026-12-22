package profile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker"
)

func setupProfileRouter(t *testing.T) (*gin.Engine, *core.APIDeps, *core.APIRuntime) {
	t.Helper()
	cfg := config.DefaultConfig(nil, nil)
	cfg.Metadata.Translation.OpenAI.APIKey = "super-secret-openai-key"
	cfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{"main": {URL: "http://proxy.example:8080", Username: "u", Password: "secret-proxy-password"}}
	deps := testkit.CreateTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	r := gin.New()
	v1 := r.Group("/api/v1")
	RegisterRoutes(v1, v1, rt)
	return r, deps, rt
}

func doProfileReq(r *gin.Engine, method, path, ct, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
	return v
}

func TestProfileCRUD_CloneAndEffectiveRedaction(t *testing.T) {
	r, _, rt := setupProfileRouter(t)
	const p, jsonCT = "/api/v1/profiles", "application/json"

	emptyResp := decode[ListProfilesResponse](t, doProfileReq(r, "GET", p, "", ""))
	assert.Empty(t, emptyResp.Profiles)
	assert.Equal(t, 0, emptyResp.Total)

	w := doProfileReq(r, "POST", p, jsonCT, `{"name":"Anime 4K Set","description":"4K rules","source_dir":"/incoming/anime","destination_dir":"/library/anime","selected_scrapers":["r18dev","dmm"],"default_apply_plan":{"version":1,"video_operation":"organize","destination":"/library/anime","nfo_output":"write","media_policy":"missing"},"overrides":{"file_matching":{"regex_pattern":"(ANIME-\\d+)"},"output":{"folder_format":"<ID> [Anime]"}}}`)
	require.Equal(t, 201, w.Code, w.Body.String())
	created := decode[ProfileResponse](t, w)
	assert.NotEmpty(t, created.ID)
	assert.Equal(t, "anime-4k-set", created.Slug)
	assert.Equal(t, uint64(1), created.Version)
	assert.Equal(t, []string{"r18dev", "dmm"}, created.SelectedScrapers)
	assert.ElementsMatch(t, []string{"file_matching", "output"}, created.OverriddenSections)
	require.NotNil(t, created.DefaultApplyPlan)
	assert.Equal(t, applyplan.VideoOperationOrganize, created.DefaultApplyPlan.VideoOperation)
	assert.Nil(t, created.EffectiveConfig)
	assert.Equal(t, 409, doProfileReq(r, "POST", p, jsonCT, `{"name":"Another","slug":"anime-4k-set"}`).Code)

	eff := decode[ProfileResponse](t, doProfileReq(r, "GET", p+"/anime-4k-set?effective=true", "", ""))
	require.NotNil(t, eff.EffectiveConfig)
	assert.Equal(t, "<ID> [Anime]", eff.EffectiveConfig.Output.Template.FolderFormat)
	assert.Equal(t, `(ANIME-\d+)`, eff.EffectiveConfig.Matching.RegexPattern)
	assert.Equal(t, models.RedactedValue, eff.EffectiveConfig.Metadata.Translation.OpenAI.APIKey)
	assert.Equal(t, models.RedactedValue, eff.EffectiveConfig.Scrapers.Proxy.Profiles["main"].Password)

	w = doProfileReq(r, "POST", p, jsonCT, `{"name":"Anime Cloned","clone_from":"anime-4k-set","description":"Cloned rules","default_apply_plan":null}`)
	require.Equal(t, 201, w.Code, w.Body.String())
	cloned := decode[ProfileResponse](t, w)
	assert.NotEqual(t, created.ID, cloned.ID)
	assert.Equal(t, "anime-cloned", cloned.Slug)
	assert.Equal(t, "/incoming/anime", cloned.SourceDir)
	assert.Nil(t, cloned.DefaultApplyPlan)
	assert.Equal(t, "<ID> [Anime]", *cloned.Overrides.Output.FolderFormat)

	w = doProfileReq(r, "POST", p, jsonCT, `{"name":"Anime Cleared Overrides","clone_from":"anime-4k-set","overrides":null}`)
	require.Equal(t, 201, w.Code, w.Body.String())
	assert.Empty(t, decode[ProfileResponse](t, w).OverriddenSections)
	assert.Equal(t, 404, doProfileReq(r, "POST", p, jsonCT, `{"name":"X","clone_from":"nope"}`).Code)

	_, err := rt.SnapshotForProfile(context.Background(), created.ID)
	require.NoError(t, err)
	w = doProfileReq(r, "PUT", p+"/"+created.ID, jsonCT, `{"name":"Anime Updated","slug":"anime-updated","description":"Updated","source_dir":"/incoming/v2","destination_dir":"/library/v2","selected_scrapers":["dmm"],"overrides":{"output":{"folder_format":"<ID> [V2]"}}}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	updated := decode[ProfileResponse](t, w)
	assert.Equal(t, uint64(2), updated.Version)
	assert.Equal(t, "anime-updated", updated.Slug)
	snap, err := rt.SnapshotForProfile(context.Background(), created.ID)
	require.NoError(t, err)
	assert.Equal(t, "<ID> [V2]", snap.Config().Output.Template.FolderFormat)

	assert.Equal(t, 409, doProfileReq(r, "PUT", p+"/"+cloned.ID, jsonCT, `{"name":"Conflict","slug":"anime-updated"}`).Code)
	assert.Equal(t, 404, doProfileReq(r, "PUT", p+"/nonexistent", jsonCT, `{"name":"Missing"}`).Code)
	assert.Equal(t, 3, decode[ListProfilesResponse](t, doProfileReq(r, "GET", p, "", "")).Total)
}

func TestProfileValidationErrors(t *testing.T) {
	r, _, _ := setupProfileRouter(t)
	for _, tc := range []struct{ name, body string }{
		{"invalid json", `{`},
		{"invalid field type", `{"name":123}`},
		{"missing name", `{"slug":"valid-slug"}`},
		{"reserved default slug", `{"name":"Default","slug":"default"}`},
		{"invalid slug format", `{"name":"Valid","slug":"Invalid Slug!"}`},
		{"forbidden scraper extra", `{"name":"Bad Extra","overrides":{"scrapers":{"overrides":{"r18dev":{"extra":{"api_key":"secret"}}}}}}`},
		{"invalid scraper rate_limit", `{"name":"Bad Rate","overrides":{"scrapers":{"overrides":{"r18dev":{"extra":{"rate_limit":-1}}}}}}`},
		{"invalid operation_mode", `{"name":"Bad Mode","overrides":{"output":{"operation_mode":"bogus"}}}`},
		{"invalid default_apply_plan", `{"name":"Bad Plan","default_apply_plan":{"version":999}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, 400, doProfileReq(r, "POST", "/api/v1/profiles", "application/json", tc.body).Code)
		})
	}
}

func TestProfileDelete_AndYAML(t *testing.T) {
	r, deps, _ := setupProfileRouter(t)
	const p, yamlCT = "/api/v1/profiles", "application/x-yaml"
	created := decode[ProfileResponse](t, doProfileReq(r, "POST", p, "application/json", `{"name":"Exportable","slug":"exportable","description":"YAML roundtrip","selected_scrapers":["r18dev"],"overrides":{"metadata":{"nfo":{"display_title":"<ID> [YAML]"}}}}`))

	job := deps.JobStore.CreateJob([]string{"/tmp/IPX-001.mp4"}, &worker.JobConfig{ProfileID: created.ID})
	job.SetJobStatus(models.JobStatusRunning)
	assert.Equal(t, 409, doProfileReq(r, "DELETE", p+"/"+created.ID, "", "").Code)
	job.SetJobStatus(models.JobStatusCompleted)

	exportW := doProfileReq(r, "GET", p+"/exportable/export", "", "")
	require.Equal(t, 200, exportW.Code)
	assert.Equal(t, yamlCT, exportW.Header().Get("Content-Type"))
	assert.Equal(t, `attachment; filename="exportable.yaml"`, exportW.Header().Get("Content-Disposition"))
	exportedYAML := exportW.Body.String()
	assert.Contains(t, exportedYAML, "slug: exportable")

	assert.Equal(t, 409, doProfileReq(r, "POST", p+"/import", yamlCT, exportedYAML).Code)
	require.Equal(t, 200, doProfileReq(r, "DELETE", p+"/"+created.ID, "", "").Code)
	assert.Equal(t, 404, doProfileReq(r, "GET", p+"/"+created.ID, "", "").Code)
	assert.Equal(t, 404, doProfileReq(r, "DELETE", p+"/"+created.ID, "", "").Code)

	rawW := doProfileReq(r, "POST", p+"/import", yamlCT, exportedYAML)
	require.Equal(t, 201, rawW.Code, rawW.Body.String())
	imported := decode[ProfileResponse](t, rawW)
	assert.Equal(t, "exportable", imported.Slug)
	assert.NotEqual(t, created.ID, imported.ID)

	for _, tc := range []struct{ ct, slug string }{{"application/json", "exportable-json"}, {"", "exportable-noct"}} {
		payload, err := json.Marshal(ImportProfileRequest{YAML: strings.ReplaceAll(exportedYAML, "exportable", tc.slug)})
		require.NoError(t, err)
		w := doProfileReq(r, "POST", p+"/import", tc.ct, string(payload))
		require.Equal(t, 201, w.Code, w.Body.String())
		assert.Equal(t, tc.slug, decode[ProfileResponse](t, w).Slug)
	}

	assert.Equal(t, 404, doProfileReq(r, "GET", p+"/missing/export", "", "").Code)
	require.NoError(t, deps.Repos.ProfileRepo.Create(context.Background(), &models.Profile{ID: "no-slug-export", Name: "No Slug Export"}))
	noSlugW := doProfileReq(r, "GET", p+"/no-slug-export/export", "", "")
	require.Equal(t, 200, noSlugW.Code)
	assert.Equal(t, `attachment; filename="profile.yaml"`, noSlugW.Header().Get("Content-Disposition"))

	for _, tc := range []struct{ ct, body string }{
		{yamlCT, "unknown_key: 123"}, {yamlCT, "   "}, {yamlCT, strings.Repeat("a", maxProfileBodyBytes+1)},
		{"application/json", `{"yaml":""}`}, {"application/json", `{`},
		{"", `{"yaml":""}`}, {"", `{"yaml":"{bad"}`}, {"", `{"yaml":123}`},
	} {
		assert.Equal(t, 400, doProfileReq(r, "POST", p+"/import", tc.ct, tc.body).Code)
	}
}

func TestProfileHandlers_MissingRepoReturns500(t *testing.T) {
	assert.Nil(t, profileRepoFromRuntime(nil))
	r := gin.New()
	v1 := r.Group("/api/v1")
	RegisterRoutes(v1, v1, core.NewAPIRuntime(&core.APIDeps{}))
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/api/v1/profiles", ""}, {"GET", "/api/v1/profiles/id1", ""},
		{"GET", "/api/v1/profiles/id1/export", ""}, {"POST", "/api/v1/profiles", `{}`},
		{"PUT", "/api/v1/profiles/id1", `{}`}, {"DELETE", "/api/v1/profiles/id1", ""},
		{"POST", "/api/v1/profiles/import", "name: x"},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body)))
		assert.Equal(t, 500, w.Code, "%s %s", tc.method, tc.path)
		assert.Equal(t, "internal server error", decode[contracts.ErrorResponse](t, w).Error)
	}
}

type faultProfileRepo struct {
	database.ProfileRepositoryInterface
	listFn               func(context.Context) ([]models.Profile, error)
	findByIDFn           func(context.Context, string) (*models.Profile, error)
	findBySlugFn         func(context.Context, string) (*models.Profile, error)
	findByIDOrSlugNameFn func(context.Context, string) (*models.Profile, error)
	createFn             func(context.Context, *models.Profile) error
	updateFn             func(context.Context, *models.Profile) error
	deleteFn             func(context.Context, string) error
}

func (f *faultProfileRepo) List(ctx context.Context) ([]models.Profile, error) {
	if f.listFn != nil {
		return f.listFn(ctx)
	}
	return f.ProfileRepositoryInterface.List(ctx)
}
func (f *faultProfileRepo) FindByID(ctx context.Context, id string) (*models.Profile, error) {
	if f.findByIDFn != nil {
		return f.findByIDFn(ctx, id)
	}
	return f.ProfileRepositoryInterface.FindByID(ctx, id)
}
func (f *faultProfileRepo) FindBySlug(ctx context.Context, slug string) (*models.Profile, error) {
	if f.findBySlugFn != nil {
		return f.findBySlugFn(ctx, slug)
	}
	return f.ProfileRepositoryInterface.FindBySlug(ctx, slug)
}
func (f *faultProfileRepo) FindByIDOrSlugOrName(ctx context.Context, q string) (*models.Profile, error) {
	if f.findByIDOrSlugNameFn != nil {
		return f.findByIDOrSlugNameFn(ctx, q)
	}
	return f.ProfileRepositoryInterface.FindByIDOrSlugOrName(ctx, q)
}
func (f *faultProfileRepo) Create(ctx context.Context, p *models.Profile) error {
	if f.createFn != nil {
		return f.createFn(ctx, p)
	}
	return f.ProfileRepositoryInterface.Create(ctx, p)
}
func (f *faultProfileRepo) Update(ctx context.Context, p *models.Profile) error {
	if f.updateFn != nil {
		return f.updateFn(ctx, p)
	}
	return f.ProfileRepositoryInterface.Update(ctx, p)
}
func (f *faultProfileRepo) Delete(ctx context.Context, id string) error {
	if f.deleteFn != nil {
		return f.deleteFn(ctx, id)
	}
	return f.ProfileRepositoryInterface.Delete(ctx, id)
}

func TestProfileHandlers_RepoFaultPaths(t *testing.T) {
	r, deps, rt := setupProfileRouter(t)
	fault := &faultProfileRepo{ProfileRepositoryInterface: deps.Repos.ProfileRepo}
	deps.Repos.ProfileRepo = fault
	const p, jsonCT = "/api/v1/profiles", "application/json"

	keep := decode[ProfileResponse](t, doProfileReq(r, "POST", p, jsonCT, `{"name":"Keep Slug","slug":"keep-slug"}`))
	require.Equal(t, 200, doProfileReq(r, "PUT", p+"/"+keep.ID, jsonCT, `{"name":"Renamed","slug":"keep-slug"}`).Code)
	assert.Equal(t, "auto-derived-slug", decode[ProfileResponse](t, doProfileReq(r, "PUT", p+"/"+keep.ID, jsonCT, `{"name":"Auto Derived Slug"}`)).Slug)
	assert.Equal(t, 400, doProfileReq(r, "PUT", p+"/"+keep.ID, jsonCT, `{`).Code)
	assert.Equal(t, 400, doProfileReq(r, "PUT", p+"/"+keep.ID, jsonCT, `{"name":""}`).Code)

	deps.JobStore.CreateJob([]string{"/tmp/A-001.mp4"}, &worker.JobConfig{ProfileID: "different-profile"}).SetJobStatus(models.JobStatusRunning)
	tmp := decode[ProfileResponse](t, doProfileReq(r, "POST", p, jsonCT, `{"name":"Safe Delete"}`))
	assert.Equal(t, 200, doProfileReq(r, "DELETE", p+"/"+tmp.ID, "", "").Code)
	assert.Equal(t, "imported-auto-slug", decode[ProfileResponse](t, doProfileReq(r, "POST", p+"/import", "text/yaml", "name: Imported Auto Slug\ndescription: from text/yaml\n")).Slug)

	dbErr := errors.New("db unavailable")
	corrupt := &models.Profile{ID: "corrupt", Slug: "corrupt", Name: "Corrupt", Overrides: "{bad"}

	for _, fn := range []func(context.Context) ([]models.Profile, error){
		func(context.Context) ([]models.Profile, error) { return nil, dbErr },
		func(context.Context) ([]models.Profile, error) { return []models.Profile{*corrupt}, nil },
	} {
		fault.listFn = fn
		assert.Equal(t, 500, doProfileReq(r, "GET", p, "", "").Code)
	}
	fault.listFn = nil

	for _, fn := range []func(context.Context, string) (*models.Profile, error){
		func(context.Context, string) (*models.Profile, error) { return nil, dbErr },
		func(context.Context, string) (*models.Profile, error) { return corrupt, nil },
	} {
		fault.findByIDOrSlugNameFn = fn
		assert.Equal(t, 500, doProfileReq(r, "GET", p+"/"+keep.ID, "", "").Code)
		assert.Equal(t, 500, doProfileReq(r, "GET", p+"/"+keep.ID+"/export", "", "").Code)
		assert.Equal(t, 500, doProfileReq(r, "POST", p, jsonCT, `{"name":"CloneErr","clone_from":"x"}`).Code)
	}
	fault.findByIDOrSlugNameFn = nil

	fault.findBySlugFn = func(context.Context, string) (*models.Profile, error) { return nil, dbErr }
	assert.Equal(t, 500, doProfileReq(r, "POST", p, jsonCT, `{"name":"SlugErr"}`).Code)
	assert.Equal(t, 500, doProfileReq(r, "PUT", p+"/"+keep.ID, jsonCT, `{"name":"SlugErr"}`).Code)
	fault.findBySlugFn = nil

	for _, tc := range []struct {
		err  error
		code int
	}{{sqlite3.Error{Code: sqlite3.ErrConstraint}, 409}, {dbErr, 500}} {
		fault.createFn = func(context.Context, *models.Profile) error { return tc.err }
		assert.Equal(t, tc.code, doProfileReq(r, "POST", p, jsonCT, `{"name":"Race"}`).Code)
	}
	fault.createFn = nil

	fault.findByIDFn = func(context.Context, string) (*models.Profile, error) { return nil, dbErr }
	assert.Equal(t, 500, doProfileReq(r, "PUT", p+"/"+keep.ID, jsonCT, `{"name":"FindErr"}`).Code)
	assert.Equal(t, 500, doProfileReq(r, "DELETE", p+"/"+keep.ID, "", "").Code)
	fault.findByIDFn = nil

	for _, tc := range []struct {
		err  error
		code int
	}{{gorm.ErrRecordNotFound, 404}, {sqlite3.Error{Code: sqlite3.ErrConstraint}, 409}, {dbErr, 500}} {
		fault.updateFn = func(context.Context, *models.Profile) error { return tc.err }
		assert.Equal(t, tc.code, doProfileReq(r, "PUT", p+"/"+keep.ID, jsonCT, `{"name":"Upd"}`).Code)
	}
	fault.updateFn = nil

	fault.deleteFn = func(context.Context, string) error { return dbErr }
	assert.Equal(t, 500, doProfileReq(r, "DELETE", p+"/"+keep.ID, "", "").Code)
	fault.deleteFn = nil

	noCfgR := gin.New()
	v1 := noCfgR.Group("/api/v1")
	RegisterRoutes(v1, v1, core.NewAPIRuntime(&core.APIDeps{Repos: deps.Repos}))
	assert.Equal(t, 500, doProfileReq(noCfgR, "GET", p+"/"+keep.ID+"?effective=true", "", "").Code)
	_ = rt.Deps().CoreDeps.Close()
}
