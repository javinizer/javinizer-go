package profile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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

func setupProfileTestRouter(t *testing.T, mutateCfg func(*config.Config)) (*gin.Engine, *core.APIDeps, *core.APIRuntime) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := config.DefaultConfig(nil, nil)
	cfg.Metadata.Translation.OpenAI.APIKey = "super-secret-openai-key"
	cfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{
		"main": {URL: "http://proxy.example:8080", Username: "u", Password: "secret-proxy-password"},
	}
	if mutateCfg != nil {
		mutateCfg(cfg)
	}
	deps := testkit.CreateTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	router := gin.New()
	v1 := router.Group("/api/v1")
	RegisterRoutes(v1, v1, rt)
	return router, deps, rt
}

func doProfileReq(router *gin.Engine, method, path, contentType, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestProfileCRUD_CloneAndEffectiveRedaction(t *testing.T) {
	router, _, rt := setupProfileTestRouter(t, nil)

	listEmpty := doProfileReq(router, http.MethodGet, "/api/v1/profiles", "", "")
	require.Equal(t, http.StatusOK, listEmpty.Code)
	var emptyResp ListProfilesResponse
	require.NoError(t, json.Unmarshal(listEmpty.Body.Bytes(), &emptyResp))
	assert.Empty(t, emptyResp.Profiles)
	assert.Equal(t, 0, emptyResp.Total)

	createBody := `{
		"name": "Anime 4K Set",
		"description": "4K rules",
		"source_dir": "/incoming/anime",
		"destination_dir": "/library/anime",
		"selected_scrapers": ["r18dev", "dmm"],
		"default_apply_plan": {"version":1,"video_operation":"organize","destination":"/library/anime","nfo_output":"write","media_policy":"missing"},
		"overrides": {
			"file_matching": {"regex_pattern": "(ANIME-\\d+)"},
			"output": {"folder_format": "<ID> [Anime]"}
		}
	}`
	createW := doProfileReq(router, http.MethodPost, "/api/v1/profiles", "application/json", createBody)
	require.Equal(t, http.StatusCreated, createW.Code, createW.Body.String())

	var created ProfileResponse
	require.NoError(t, json.Unmarshal(createW.Body.Bytes(), &created))
	assert.NotEmpty(t, created.ID)
	assert.Equal(t, "anime-4k-set", created.Slug)
	assert.Equal(t, "Anime 4K Set", created.Name)
	assert.Equal(t, uint64(1), created.Version)
	assert.Equal(t, []string{"r18dev", "dmm"}, created.SelectedScrapers)
	assert.ElementsMatch(t, []string{"file_matching", "output"}, created.OverriddenSections)
	require.NotNil(t, created.DefaultApplyPlan)
	assert.Equal(t, applyplan.VideoOperationOrganize, created.DefaultApplyPlan.VideoOperation)
	assert.Nil(t, created.EffectiveConfig)

	dupW := doProfileReq(router, http.MethodPost, "/api/v1/profiles", "application/json", `{"name":"Another","slug":"anime-4k-set"}`)
	assert.Equal(t, http.StatusConflict, dupW.Code)

	getEffectiveW := doProfileReq(router, http.MethodGet, "/api/v1/profiles/anime-4k-set?effective=true", "", "")
	require.Equal(t, http.StatusOK, getEffectiveW.Code, getEffectiveW.Body.String())
	var effective ProfileResponse
	require.NoError(t, json.Unmarshal(getEffectiveW.Body.Bytes(), &effective))
	assert.Equal(t, created.ID, effective.ID)
	require.NotNil(t, effective.EffectiveConfig)
	assert.Equal(t, "<ID> [Anime]", effective.EffectiveConfig.Output.Template.FolderFormat)
	assert.Equal(t, `(ANIME-\d+)`, effective.EffectiveConfig.Matching.RegexPattern)
	assert.Equal(t, models.RedactedValue, effective.EffectiveConfig.Metadata.Translation.OpenAI.APIKey)
	assert.Equal(t, models.RedactedValue, effective.EffectiveConfig.Scrapers.Proxy.Profiles["main"].Password)

	cloneBody := `{
		"name": "Anime Cloned",
		"clone_from": "anime-4k-set",
		"description": "Cloned rules",
		"default_apply_plan": null
	}`
	cloneW := doProfileReq(router, http.MethodPost, "/api/v1/profiles", "application/json", cloneBody)
	require.Equal(t, http.StatusCreated, cloneW.Code, cloneW.Body.String())
	var cloned ProfileResponse
	require.NoError(t, json.Unmarshal(cloneW.Body.Bytes(), &cloned))
	assert.NotEqual(t, created.ID, cloned.ID)
	assert.Equal(t, "anime-cloned", cloned.Slug)
	assert.Equal(t, "Cloned rules", cloned.Description)
	assert.Equal(t, "/incoming/anime", cloned.SourceDir)
	assert.Equal(t, []string{"r18dev", "dmm"}, cloned.SelectedScrapers)
	assert.Nil(t, cloned.DefaultApplyPlan)
	require.NotNil(t, cloned.Overrides.Output)
	assert.Equal(t, "<ID> [Anime]", *cloned.Overrides.Output.FolderFormat)

	cloneClearBody := `{
		"name": "Anime Cleared Overrides",
		"clone_from": "anime-4k-set",
		"overrides": null
	}`
	cloneClearW := doProfileReq(router, http.MethodPost, "/api/v1/profiles", "application/json", cloneClearBody)
	require.Equal(t, http.StatusCreated, cloneClearW.Code, cloneClearW.Body.String())
	var cloneCleared ProfileResponse
	require.NoError(t, json.Unmarshal(cloneClearW.Body.Bytes(), &cloneCleared))
	assert.Empty(t, cloneCleared.OverriddenSections)

	cloneMissingW := doProfileReq(router, http.MethodPost, "/api/v1/profiles", "application/json", `{"name":"X","clone_from":"nope"}`)
	assert.Equal(t, http.StatusNotFound, cloneMissingW.Code)

	_, err := rt.SnapshotForProfile(context.Background(), created.ID)
	require.NoError(t, err)

	updateBody := `{
		"name": "Anime Updated",
		"slug": "anime-updated",
		"description": "Updated",
		"source_dir": "/incoming/v2",
		"destination_dir": "/library/v2",
		"selected_scrapers": ["dmm"],
		"overrides": {"output": {"folder_format": "<ID> [V2]"}}
	}`
	putW := doProfileReq(router, http.MethodPut, "/api/v1/profiles/"+created.ID, "application/json", updateBody)
	require.Equal(t, http.StatusOK, putW.Code, putW.Body.String())
	var updated ProfileResponse
	require.NoError(t, json.Unmarshal(putW.Body.Bytes(), &updated))
	assert.Equal(t, created.ID, updated.ID)
	assert.Equal(t, uint64(2), updated.Version)
	assert.Equal(t, "anime-updated", updated.Slug)

	snapAfterUpdate, err := rt.SnapshotForProfile(context.Background(), created.ID)
	require.NoError(t, err)
	assert.Equal(t, "<ID> [V2]", snapAfterUpdate.Config().Output.Template.FolderFormat)

	putDupSlugW := doProfileReq(router, http.MethodPut, "/api/v1/profiles/"+cloned.ID, "application/json", `{"name":"Conflict","slug":"anime-updated"}`)
	assert.Equal(t, http.StatusConflict, putDupSlugW.Code)

	putMissingW := doProfileReq(router, http.MethodPut, "/api/v1/profiles/nonexistent", "application/json", `{"name":"Missing"}`)
	assert.Equal(t, http.StatusNotFound, putMissingW.Code)

	listW := doProfileReq(router, http.MethodGet, "/api/v1/profiles", "", "")
	require.Equal(t, http.StatusOK, listW.Code)
	var listed ListProfilesResponse
	require.NoError(t, json.Unmarshal(listW.Body.Bytes(), &listed))
	assert.Equal(t, 3, listed.Total)
}

func TestProfileValidationErrors(t *testing.T) {
	router, _, _ := setupProfileTestRouter(t, nil)

	cases := []struct {
		name string
		body string
	}{
		{"invalid json", `{`},
		{"invalid field type", `{"name":123}`},
		{"missing name", `{"slug":"valid-slug"}`},
		{"reserved default slug", `{"name":"Default","slug":"default"}`},
		{"invalid slug format", `{"name":"Valid","slug":"Invalid Slug!"}`},
		{"forbidden scraper extra", `{"name":"Bad Extra","overrides":{"scrapers":{"overrides":{"r18dev":{"extra":{"api_key":"secret"}}}}}}`},
		{"invalid scraper rate_limit", `{"name":"Bad Rate","overrides":{"scrapers":{"overrides":{"r18dev":{"extra":{"rate_limit":-1}}}}}}`},
		{"invalid operation_mode", `{"name":"Bad Mode","overrides":{"output":{"operation_mode":"bogus"}}}`},
		{"invalid default_apply_plan", `{"name":"Bad Plan","default_apply_plan":{"version":999}}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := doProfileReq(router, http.MethodPost, "/api/v1/profiles", "application/json", tc.body)
			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		})
	}
}

func TestProfileDelete_RunningJobConflictAndCleanup(t *testing.T) {
	router, deps, _ := setupProfileTestRouter(t, nil)

	createW := doProfileReq(router, http.MethodPost, "/api/v1/profiles", "application/json", `{"name":"In Use"}`)
	require.Equal(t, http.StatusCreated, createW.Code)
	var created ProfileResponse
	require.NoError(t, json.Unmarshal(createW.Body.Bytes(), &created))

	job := deps.JobStore.CreateJob([]string{"/tmp/IPX-001.mp4"}, &worker.JobConfig{
		ProfileID: created.ID,
	})
	job.SetJobStatus(models.JobStatusRunning)

	delRunningW := doProfileReq(router, http.MethodDelete, "/api/v1/profiles/"+created.ID, "", "")
	assert.Equal(t, http.StatusConflict, delRunningW.Code)

	job.SetJobStatus(models.JobStatusCompleted)
	delCompletedW := doProfileReq(router, http.MethodDelete, "/api/v1/profiles/"+created.ID, "", "")
	assert.Equal(t, http.StatusOK, delCompletedW.Code)

	getAfterDel := doProfileReq(router, http.MethodGet, "/api/v1/profiles/"+created.ID, "", "")
	assert.Equal(t, http.StatusNotFound, getAfterDel.Code)

	delMissingW := doProfileReq(router, http.MethodDelete, "/api/v1/profiles/"+created.ID, "", "")
	assert.Equal(t, http.StatusNotFound, delMissingW.Code)
}

func TestProfileExportAndImportYAML(t *testing.T) {
	router, deps, _ := setupProfileTestRouter(t, nil)

	createW := doProfileReq(router, http.MethodPost, "/api/v1/profiles", "application/json", `{
		"name": "Exportable",
		"slug": "exportable",
		"description": "YAML roundtrip",
		"selected_scrapers": ["r18dev"],
		"overrides": {"metadata": {"nfo": {"display_title": "<ID> [YAML]"}}}
	}`)
	require.Equal(t, http.StatusCreated, createW.Code)
	var created ProfileResponse
	require.NoError(t, json.Unmarshal(createW.Body.Bytes(), &created))

	exportW := doProfileReq(router, http.MethodGet, "/api/v1/profiles/exportable/export", "", "")
	require.Equal(t, http.StatusOK, exportW.Code)
	assert.Equal(t, "application/x-yaml", exportW.Header().Get("Content-Type"))
	assert.Equal(t, `attachment; filename="exportable.yaml"`, exportW.Header().Get("Content-Disposition"))
	exportedYAML := exportW.Body.String()
	assert.Contains(t, exportedYAML, "slug: exportable")

	dupImportW := doProfileReq(router, http.MethodPost, "/api/v1/profiles/import", "application/x-yaml", exportedYAML)
	assert.Equal(t, http.StatusConflict, dupImportW.Code)

	require.Equal(t, http.StatusOK, doProfileReq(router, http.MethodDelete, "/api/v1/profiles/"+created.ID, "", "").Code)

	importRawW := doProfileReq(router, http.MethodPost, "/api/v1/profiles/import", "application/x-yaml", exportedYAML)
	require.Equal(t, http.StatusCreated, importRawW.Code, importRawW.Body.String())
	var importedRaw ProfileResponse
	require.NoError(t, json.Unmarshal(importRawW.Body.Bytes(), &importedRaw))
	assert.Equal(t, "exportable", importedRaw.Slug)
	assert.NotEqual(t, created.ID, importedRaw.ID)

	jsonImportYAML := strings.ReplaceAll(exportedYAML, "exportable", "exportable-json")
	jsonPayload, err := json.Marshal(ImportProfileRequest{YAML: jsonImportYAML})
	require.NoError(t, err)
	importJSONW := doProfileReq(router, http.MethodPost, "/api/v1/profiles/import", "application/json", string(jsonPayload))
	require.Equal(t, http.StatusCreated, importJSONW.Code, importJSONW.Body.String())
	var importedJSON ProfileResponse
	require.NoError(t, json.Unmarshal(importJSONW.Body.Bytes(), &importedJSON))
	assert.Equal(t, "exportable-json", importedJSON.Slug)

	noCTYAML := strings.ReplaceAll(exportedYAML, "exportable", "exportable-noct")
	noCTPayload, err := json.Marshal(ImportProfileRequest{YAML: noCTYAML})
	require.NoError(t, err)
	importNoCTW := doProfileReq(router, http.MethodPost, "/api/v1/profiles/import", "", string(noCTPayload))
	require.Equal(t, http.StatusCreated, importNoCTW.Code, importNoCTW.Body.String())

	invalidYAMLW := doProfileReq(router, http.MethodPost, "/api/v1/profiles/import", "application/x-yaml", "unknown_key: 123")
	assert.Equal(t, http.StatusBadRequest, invalidYAMLW.Code)

	emptyJSONW := doProfileReq(router, http.MethodPost, "/api/v1/profiles/import", "application/json", `{"yaml":""}`)
	assert.Equal(t, http.StatusBadRequest, emptyJSONW.Code)

	exportMissingW := doProfileReq(router, http.MethodGet, "/api/v1/profiles/missing/export", "", "")
	assert.Equal(t, http.StatusNotFound, exportMissingW.Code)

	require.NoError(t, deps.Repos.ProfileRepo.Create(context.Background(), &models.Profile{
		ID:   "no-slug-export",
		Slug: "",
		Name: "No Slug Export",
	}))
	exportNoSlugW := doProfileReq(router, http.MethodGet, "/api/v1/profiles/no-slug-export/export", "", "")
	require.Equal(t, http.StatusOK, exportNoSlugW.Code)
	assert.Equal(t, `attachment; filename="profile.yaml"`, exportNoSlugW.Header().Get("Content-Disposition"))

	badTypeNoCTW := doProfileReq(router, http.MethodPost, "/api/v1/profiles/import", "", `{"yaml":123}`)
	assert.Equal(t, http.StatusBadRequest, badTypeNoCTW.Code)

	oversizeW := doProfileReq(router, http.MethodPost, "/api/v1/profiles/import", "application/x-yaml", strings.Repeat("a", maxProfileBodyBytes+1))
	assert.Equal(t, http.StatusBadRequest, oversizeW.Code)
}

func TestProfileHandlers_MissingRepoReturns500(t *testing.T) {
	gin.SetMode(gin.TestMode)
	assert.Nil(t, profileRepoFromRuntime(nil))
	rt := core.NewAPIRuntime(&core.APIDeps{})
	router := gin.New()
	v1 := router.Group("/api/v1")
	RegisterRoutes(v1, v1, rt)

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/profiles", ""},
		{http.MethodGet, "/api/v1/profiles/id1", ""},
		{http.MethodGet, "/api/v1/profiles/id1/export", ""},
		{http.MethodPost, "/api/v1/profiles", `{}`},
		{http.MethodPut, "/api/v1/profiles/id1", `{}`},
		{http.MethodDelete, "/api/v1/profiles/id1", ""},
		{http.MethodPost, "/api/v1/profiles/import", "name: x"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusInternalServerError, w.Code, "%s %s", tc.method, tc.path)
		var errResp contracts.ErrorResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &errResp))
		assert.Equal(t, "internal server error", errResp.Error)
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

func TestIsUniqueConstraintErr(t *testing.T) {
	assert.False(t, isUniqueConstraintErr(nil))
	assert.True(t, isUniqueConstraintErr(fmt.Errorf("wrapped: %w", gorm.ErrDuplicatedKey)))
	assert.True(t, isUniqueConstraintErr(fmt.Errorf("wrapped: %w", database.ErrDuplicateKey)))
	assert.True(t, isUniqueConstraintErr(sqlite3.Error{Code: sqlite3.ErrConstraint}))
	assert.True(t, isUniqueConstraintErr(errors.New("UNIQUE constraint failed: profiles.slug")))
	assert.True(t, isUniqueConstraintErr(errors.New("duplicate entry")))
	assert.False(t, isUniqueConstraintErr(errors.New("connection refused")))
}

func TestProfileHandlers_UpdateDeleteImportAndRepoFaultPaths(t *testing.T) {
	router, deps, rt := setupProfileTestRouter(t, nil)
	baseRepo := deps.Repos.ProfileRepo
	faultRepo := &faultProfileRepo{ProfileRepositoryInterface: baseRepo}
	deps.Repos.ProfileRepo = faultRepo

	createW := doProfileReq(router, http.MethodPost, "/api/v1/profiles", "application/json", `{"name":"Keep Slug","slug":"keep-slug"}`)
	require.Equal(t, http.StatusCreated, createW.Code)
	var keep ProfileResponse
	require.NoError(t, json.Unmarshal(createW.Body.Bytes(), &keep))

	sameSlugPut := doProfileReq(router, http.MethodPut, "/api/v1/profiles/"+keep.ID, "application/json", `{"name":"Renamed","slug":"keep-slug"}`)
	require.Equal(t, http.StatusOK, sameSlugPut.Code, sameSlugPut.Body.String())

	autoSlugPut := doProfileReq(router, http.MethodPut, "/api/v1/profiles/"+keep.ID, "application/json", `{"name":"Auto Derived Slug"}`)
	require.Equal(t, http.StatusOK, autoSlugPut.Code, autoSlugPut.Body.String())
	var autoSlugResp ProfileResponse
	require.NoError(t, json.Unmarshal(autoSlugPut.Body.Bytes(), &autoSlugResp))
	assert.Equal(t, "auto-derived-slug", autoSlugResp.Slug)

	assert.Equal(t, http.StatusBadRequest, doProfileReq(router, http.MethodPut, "/api/v1/profiles/"+keep.ID, "application/json", `{`).Code)
	assert.Equal(t, http.StatusBadRequest, doProfileReq(router, http.MethodPut, "/api/v1/profiles/"+keep.ID, "application/json", `{"name":""}`).Code)

	otherJob := deps.JobStore.CreateJob([]string{"/tmp/A-001.mp4"}, &worker.JobConfig{ProfileID: "different-profile"})
	otherJob.SetJobStatus(models.JobStatusRunning)
	tempCreate := doProfileReq(router, http.MethodPost, "/api/v1/profiles", "application/json", `{"name":"Safe Delete"}`)
	require.Equal(t, http.StatusCreated, tempCreate.Code)
	var tempProf ProfileResponse
	require.NoError(t, json.Unmarshal(tempCreate.Body.Bytes(), &tempProf))
	assert.Equal(t, http.StatusOK, doProfileReq(router, http.MethodDelete, "/api/v1/profiles/"+tempProf.ID, "", "").Code)

	importAutoSlugYAML := "name: Imported Auto Slug\ndescription: from text/yaml\n"
	wTextYAML := doProfileReq(router, http.MethodPost, "/api/v1/profiles/import", "text/yaml", importAutoSlugYAML)
	require.Equal(t, http.StatusCreated, wTextYAML.Code, wTextYAML.Body.String())
	var importedAuto ProfileResponse
	require.NoError(t, json.Unmarshal(wTextYAML.Body.Bytes(), &importedAuto))
	assert.Equal(t, "imported-auto-slug", importedAuto.Slug)

	assert.Equal(t, http.StatusBadRequest, doProfileReq(router, http.MethodPost, "/api/v1/profiles/import", "application/x-yaml", "   ").Code)
	assert.Equal(t, http.StatusBadRequest, doProfileReq(router, http.MethodPost, "/api/v1/profiles/import", "application/json", `{`).Code)
	assert.Equal(t, http.StatusBadRequest, doProfileReq(router, http.MethodPost, "/api/v1/profiles/import", "", `{"yaml":""}`).Code)
	assert.Equal(t, http.StatusBadRequest, doProfileReq(router, http.MethodPost, "/api/v1/profiles/import", "", `{"yaml":"{bad"}`).Code)

	dbErr := errors.New("db unavailable")

	faultRepo.listFn = func(context.Context) ([]models.Profile, error) { return nil, dbErr }
	assert.Equal(t, http.StatusInternalServerError, doProfileReq(router, http.MethodGet, "/api/v1/profiles", "", "").Code)
	faultRepo.listFn = func(context.Context) ([]models.Profile, error) {
		return []models.Profile{{ID: "corrupt", Slug: "corrupt", Name: "Corrupt", Overrides: "{bad"}}, nil
	}
	assert.Equal(t, http.StatusInternalServerError, doProfileReq(router, http.MethodGet, "/api/v1/profiles", "", "").Code)
	faultRepo.listFn = nil

	faultRepo.findByIDOrSlugNameFn = func(context.Context, string) (*models.Profile, error) { return nil, dbErr }
	assert.Equal(t, http.StatusInternalServerError, doProfileReq(router, http.MethodGet, "/api/v1/profiles/"+keep.ID, "", "").Code)
	assert.Equal(t, http.StatusInternalServerError, doProfileReq(router, http.MethodGet, "/api/v1/profiles/"+keep.ID+"/export", "", "").Code)
	assert.Equal(t, http.StatusInternalServerError, doProfileReq(router, http.MethodPost, "/api/v1/profiles", "application/json", `{"name":"CloneErr","clone_from":"x"}`).Code)
	faultRepo.findByIDOrSlugNameFn = func(context.Context, string) (*models.Profile, error) {
		return &models.Profile{ID: "corrupt", Slug: "corrupt", Name: "Corrupt", Overrides: "{bad"}, nil
	}
	assert.Equal(t, http.StatusInternalServerError, doProfileReq(router, http.MethodGet, "/api/v1/profiles/corrupt", "", "").Code)
	assert.Equal(t, http.StatusInternalServerError, doProfileReq(router, http.MethodGet, "/api/v1/profiles/corrupt/export", "", "").Code)
	assert.Equal(t, http.StatusInternalServerError, doProfileReq(router, http.MethodPost, "/api/v1/profiles", "application/json", `{"name":"CloneCorrupt","clone_from":"corrupt"}`).Code)
	faultRepo.findByIDOrSlugNameFn = nil

	faultRepo.findBySlugFn = func(context.Context, string) (*models.Profile, error) { return nil, dbErr }
	assert.Equal(t, http.StatusInternalServerError, doProfileReq(router, http.MethodPost, "/api/v1/profiles", "application/json", `{"name":"SlugErr"}`).Code)
	assert.Equal(t, http.StatusInternalServerError, doProfileReq(router, http.MethodPut, "/api/v1/profiles/"+keep.ID, "application/json", `{"name":"SlugErr"}`).Code)
	faultRepo.findBySlugFn = nil

	faultRepo.createFn = func(context.Context, *models.Profile) error { return sqlite3.Error{Code: sqlite3.ErrConstraint} }
	assert.Equal(t, http.StatusConflict, doProfileReq(router, http.MethodPost, "/api/v1/profiles", "application/json", `{"name":"Race Constraint"}`).Code)
	faultRepo.createFn = func(context.Context, *models.Profile) error { return dbErr }
	assert.Equal(t, http.StatusInternalServerError, doProfileReq(router, http.MethodPost, "/api/v1/profiles", "application/json", `{"name":"Create Err"}`).Code)
	faultRepo.createFn = nil

	faultRepo.findByIDFn = func(context.Context, string) (*models.Profile, error) { return nil, dbErr }
	assert.Equal(t, http.StatusInternalServerError, doProfileReq(router, http.MethodPut, "/api/v1/profiles/"+keep.ID, "application/json", `{"name":"FindErr"}`).Code)
	assert.Equal(t, http.StatusInternalServerError, doProfileReq(router, http.MethodDelete, "/api/v1/profiles/"+keep.ID, "", "").Code)
	faultRepo.findByIDFn = nil

	faultRepo.updateFn = func(context.Context, *models.Profile) error { return gorm.ErrRecordNotFound }
	assert.Equal(t, http.StatusNotFound, doProfileReq(router, http.MethodPut, "/api/v1/profiles/"+keep.ID, "application/json", `{"name":"UpdNotFound"}`).Code)
	faultRepo.updateFn = func(context.Context, *models.Profile) error { return sqlite3.Error{Code: sqlite3.ErrConstraint} }
	assert.Equal(t, http.StatusConflict, doProfileReq(router, http.MethodPut, "/api/v1/profiles/"+keep.ID, "application/json", `{"name":"UpdDup"}`).Code)
	faultRepo.updateFn = func(context.Context, *models.Profile) error { return dbErr }
	assert.Equal(t, http.StatusInternalServerError, doProfileReq(router, http.MethodPut, "/api/v1/profiles/"+keep.ID, "application/json", `{"name":"UpdErr"}`).Code)
	faultRepo.updateFn = nil

	faultRepo.deleteFn = func(context.Context, string) error { return dbErr }
	assert.Equal(t, http.StatusInternalServerError, doProfileReq(router, http.MethodDelete, "/api/v1/profiles/"+keep.ID, "", "").Code)
	faultRepo.deleteFn = nil

	rtNoCfg := core.NewAPIRuntime(&core.APIDeps{Repos: deps.Repos})
	noCfgRouter := gin.New()
	v1NoCfg := noCfgRouter.Group("/api/v1")
	RegisterRoutes(v1NoCfg, v1NoCfg, rtNoCfg)
	assert.Equal(t, http.StatusInternalServerError, doProfileReq(noCfgRouter, http.MethodGet, "/api/v1/profiles/"+keep.ID+"?effective=true", "", "").Code)
	_ = rt.Deps().CoreDeps.Close()
}
