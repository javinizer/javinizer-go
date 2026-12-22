package profile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/profile"
)

const (
	maxProfileBodyBytes    = 1 << 20
	profileNotFoundMessage = "profile not found"
)

func profileRepoFromRuntime(rt *core.APIRuntime) database.ProfileRepositoryInterface {
	if rt == nil || rt.Deps() == nil {
		return nil
	}
	return rt.Deps().Repos.ProfileRepo
}

func requireProfileRepo(c *gin.Context, rt *core.APIRuntime) (database.ProfileRepositoryInterface, bool) {
	repo := profileRepoFromRuntime(rt)
	if repo == nil {
		core.RespondInternalError(c, errors.New("profile repository unavailable"))
		return nil, false
	}
	return repo, true
}

func toProfileResponse(p *profile.Profile) ProfileResponse {
	selectedScrapers := []string{}
	if len(p.SelectedScrapers) > 0 {
		selectedScrapers = append([]string(nil), p.SelectedScrapers...)
	}
	sections := profile.OverriddenSections(p.Overrides)
	if sections == nil {
		sections = []string{}
	}
	return ProfileResponse{
		ID:                 p.ID,
		Slug:               p.Slug,
		Name:               p.Name,
		Description:        p.Description,
		SourceDir:          p.SourceDir,
		DestinationDir:     p.DestinationDir,
		DefaultApplyPlan:   applyplan.Clone(p.DefaultApplyPlan),
		SelectedScrapers:   selectedScrapers,
		Overrides:          p.Overrides,
		OverriddenSections: sections,
		Version:            p.Version,
		CreatedAt:          p.CreatedAt,
		UpdatedAt:          p.UpdatedAt,
	}
}

func runtimeProfileValidator(rt *core.APIRuntime) func(*profile.Profile) error {
	return func(p *profile.Profile) error {
		_, err := rt.EffectiveProfileConfig(p)
		return err
	}
}

func respondProfileWriteError(c *gin.Context, err error) {
	var valErr *profile.ValidationError
	switch {
	case errors.As(err, &valErr):
		core.WriteError(c, http.StatusBadRequest, valErr.Error())
	case database.IsNotFound(err):
		core.WriteError(c, http.StatusNotFound, profileNotFoundMessage)
	case errors.Is(err, profile.ErrSlugConflict):
		core.WriteError(c, http.StatusConflict, err.Error())
	default:
		core.RespondInternalError(c, err)
	}
}

func persistNewProfile(ctx context.Context, c *gin.Context, rt *core.APIRuntime, repo database.ProfileRepositoryInterface, p *profile.Profile) {
	if err := profile.Create(ctx, repo, p, runtimeProfileValidator(rt)); err != nil {
		respondProfileWriteError(c, err)
		return
	}
	c.JSON(http.StatusCreated, toProfileResponse(p))
}

func findProfileByKey(c *gin.Context, repo database.ProfileRepositoryInterface, key, notFoundMsg string) (*profile.Profile, bool) {
	row, err := repo.FindByIDOrSlugOrName(c.Request.Context(), key)
	if err != nil {
		core.WriteLookupError(c, err, notFoundMsg)
		return nil, false
	}
	p, err := profile.DecodeModel(row)
	if core.WriteInternalErrorIf(c, err) {
		return nil, false
	}
	return p, true
}

func findProfileModelByID(c *gin.Context, repo database.ProfileRepositoryInterface, id string) (*models.Profile, bool) {
	row, err := repo.FindByID(c.Request.Context(), id)
	if err != nil {
		core.WriteLookupError(c, err, profileNotFoundMessage)
		return nil, false
	}
	return row, true
}

func loadProfileByKey(c *gin.Context, rt *core.APIRuntime) (*profile.Profile, bool) {
	repo, ok := requireProfileRepo(c, rt)
	if !ok {
		return nil, false
	}
	return findProfileByKey(c, repo, c.Param("id"), profileNotFoundMessage)
}

func listProfiles(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		repo, ok := requireProfileRepo(c, rt)
		if !ok {
			return
		}
		rows, err := repo.List(c.Request.Context())
		if core.WriteInternalErrorIf(c, err) {
			return
		}
		items := make([]ProfileResponse, 0, len(rows))
		for i := range rows {
			p, err := profile.DecodeModel(&rows[i])
			if core.WriteInternalErrorIf(c, err) {
				return
			}
			items = append(items, toProfileResponse(p))
		}
		c.JSON(http.StatusOK, ListProfilesResponse{Profiles: items, Total: len(items)})
	}
}

func getProfile(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		p, ok := loadProfileByKey(c, rt)
		if !ok {
			return
		}
		resp := toProfileResponse(p)
		if c.Query("effective") == "true" {
			mergedCfg, err := rt.EffectiveProfileConfig(p)
			if core.WriteInternalErrorIf(c, err) {
				return
			}
			resp.EffectiveConfig = mergedCfg.Redact()
		}
		c.JSON(http.StatusOK, resp)
	}
}

func createProfile(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		repo, ok := requireProfileRepo(c, rt)
		if !ok {
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxProfileBodyBytes)
		req, ok := core.BindJSON[CreateProfileRequest](c)
		if !ok {
			return
		}

		p := &profile.Profile{}
		if cloneKey := strings.TrimSpace(req.CloneFrom); cloneKey != "" {
			src, ok := findProfileByKey(c, repo, cloneKey, "source profile not found")
			if !ok {
				return
			}
			p.CopyDefaultsFrom(src)
		}

		if req.Name != nil {
			p.Name = *req.Name
		}
		if req.Slug != nil {
			p.Slug = *req.Slug
		}
		if req.Description != nil {
			p.Description = *req.Description
		}
		if req.SourceDir != nil {
			p.SourceDir = *req.SourceDir
		}
		if req.DestinationDir != nil {
			p.DestinationDir = *req.DestinationDir
		}
		if req.has("default_apply_plan") {
			p.DefaultApplyPlan = applyplan.Clone(req.DefaultApplyPlan)
		}
		if req.SelectedScrapers != nil {
			p.SelectedScrapers = append([]string(nil), (*req.SelectedScrapers)...)
		}
		if req.has("overrides") {
			if req.Overrides != nil {
				p.Overrides = *req.Overrides
			} else {
				p.Overrides = profile.ProfileOverrides{}
			}
		}

		profile.PrepareNew(p)
		persistNewProfile(c.Request.Context(), c, rt, repo, p)
	}
}

func updateProfile(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		repo, ok := requireProfileRepo(c, rt)
		if !ok {
			return
		}
		existingModel, ok := findProfileModelByID(c, repo, c.Param("id"))
		if !ok {
			return
		}

		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxProfileBodyBytes)
		req, ok := core.BindJSON[UpdateProfileRequest](c)
		if !ok {
			return
		}

		p := &profile.Profile{
			ID:               existingModel.ID,
			Slug:             req.Slug,
			Name:             req.Name,
			Description:      req.Description,
			SourceDir:        req.SourceDir,
			DestinationDir:   req.DestinationDir,
			DefaultApplyPlan: applyplan.Clone(req.DefaultApplyPlan),
			SelectedScrapers: append([]string(nil), req.SelectedScrapers...),
			Overrides:        req.Overrides,
		}
		p.NormalizeIdentity()

		if err := profile.Update(c.Request.Context(), repo, p, runtimeProfileValidator(rt)); err != nil {
			respondProfileWriteError(c, err)
			return
		}
		rt.InvalidateProfileCache(existingModel.ID)
		c.JSON(http.StatusOK, toProfileResponse(p))
	}
}

func deleteProfile(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		repo, ok := requireProfileRepo(c, rt)
		if !ok {
			return
		}
		id := c.Param("id")
		if _, ok := findProfileModelByID(c, repo, id); !ok {
			return
		}
		if store := rt.Deps().GetJobStore(); store != nil {
			for _, job := range store.ListJobs() {
				if job != nil && job.Status == models.JobStatusRunning && job.ProfileID == id {
					core.WriteError(c, http.StatusConflict, "profile is in use by a running job")
					return
				}
			}
		}
		if core.WriteInternalErrorIf(c, repo.Delete(c.Request.Context(), id)) {
			return
		}
		rt.InvalidateProfileCache(id)
		core.WriteOKMessage(c, "Profile deleted successfully")
	}
}

func exportProfile(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		p, ok := loadProfileByKey(c, rt)
		if !ok {
			return
		}
		yamlBytes, _ := profile.MarshalYAML(p)
		filename := p.Slug
		if filename == "" {
			filename = "profile"
		}
		c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.yaml\"", filename))
		c.Data(http.StatusOK, "application/x-yaml", yamlBytes)
	}
}

func decodeJSONImportYAML(trimmed []byte) ([]byte, error) {
	var req ImportProfileRequest
	if err := json.Unmarshal(trimmed, &req); err != nil {
		return nil, fmt.Errorf("invalid JSON payload: %w", err)
	}
	if strings.TrimSpace(req.YAML) == "" {
		return nil, fmt.Errorf("yaml field is required")
	}
	return []byte(req.YAML), nil
}

func extractImportYAML(contentType string, body []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("profile YAML is empty")
	}
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "application/json") {
		return decodeJSONImportYAML(trimmed)
	}
	if ct == "" && bytes.HasPrefix(trimmed, []byte("{")) {
		var raw map[string]json.RawMessage
		if json.Unmarshal(trimmed, &raw) == nil {
			if _, hasYAML := raw["yaml"]; hasYAML {
				return decodeJSONImportYAML(trimmed)
			}
		}
	}
	return body, nil
}

func importProfile(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		repo, ok := requireProfileRepo(c, rt)
		if !ok {
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxProfileBodyBytes)
		body, err := io.ReadAll(c.Request.Body)
		if core.WriteErrorIf(c, http.StatusBadRequest, err) {
			return
		}
		yamlBytes, err := extractImportYAML(c.GetHeader("Content-Type"), body)
		if core.WriteErrorIf(c, http.StatusBadRequest, err) {
			return
		}
		p, err := profile.UnmarshalYAML(yamlBytes)
		if core.WriteErrorIf(c, http.StatusBadRequest, err) {
			return
		}
		profile.PrepareNew(p)
		persistNewProfile(c.Request.Context(), c, rt, repo, p)
	}
}
