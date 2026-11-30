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
	"github.com/google/uuid"
	"github.com/mattn/go-sqlite3"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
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

func validateAndEncodeProfile(rt *core.APIRuntime, p *profile.Profile) (*models.Profile, error) {
	if err := profile.Validate(p); err != nil {
		return nil, err
	}
	if _, err := rt.EffectiveProfileConfig(p); err != nil {
		return nil, err
	}
	return profile.EncodeModel(p)
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, gorm.ErrDuplicatedKey) || errors.Is(err, database.ErrDuplicateKey) {
		return true
	}
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) && sqliteErr.Code == sqlite3.ErrConstraint {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") || strings.Contains(msg, "duplicate")
}

func persistNewProfile(ctx context.Context, c *gin.Context, rt *core.APIRuntime, repo database.ProfileRepositoryInterface, p *profile.Profile) {
	model, err := validateAndEncodeProfile(rt, p)
	if err != nil {
		c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
		return
	}

	dup, dupErr := repo.FindBySlug(ctx, p.Slug)
	if dupErr != nil && !database.IsNotFound(dupErr) {
		core.RespondInternalError(c, dupErr)
		return
	}
	if dup != nil {
		c.JSON(http.StatusConflict, contracts.ErrorResponse{Error: fmt.Sprintf("profile slug %q already exists", p.Slug)})
		return
	}

	if err := repo.Create(ctx, model); err != nil {
		if isUniqueConstraintErr(err) {
			c.JSON(http.StatusConflict, contracts.ErrorResponse{Error: fmt.Sprintf("profile slug %q already exists", p.Slug)})
			return
		}
		core.RespondInternalError(c, err)
		return
	}

	created, err := profile.DecodeModel(model)
	if err != nil {
		core.RespondInternalError(c, err)
		return
	}
	c.JSON(http.StatusCreated, toProfileResponse(created))
}

func listProfiles(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		repo := profileRepoFromRuntime(rt)
		if repo == nil {
			core.RespondInternalError(c, errors.New("profile repository unavailable"))
			return
		}

		rows, err := repo.List(c.Request.Context())
		if err != nil {
			core.RespondInternalError(c, err)
			return
		}

		items := make([]ProfileResponse, 0, len(rows))
		for i := range rows {
			p, err := profile.DecodeModel(&rows[i])
			if err != nil {
				core.RespondInternalError(c, err)
				return
			}
			items = append(items, toProfileResponse(p))
		}

		c.JSON(http.StatusOK, ListProfilesResponse{
			Profiles: items,
			Total:    len(items),
		})
	}
}

func getProfile(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		repo := profileRepoFromRuntime(rt)
		if repo == nil {
			core.RespondInternalError(c, errors.New("profile repository unavailable"))
			return
		}

		row, err := repo.FindByIDOrSlugOrName(c.Request.Context(), c.Param("id"))
		if err != nil {
			if database.IsNotFound(err) {
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: profileNotFoundMessage})
				return
			}
			core.RespondInternalError(c, err)
			return
		}

		p, err := profile.DecodeModel(row)
		if err != nil {
			core.RespondInternalError(c, err)
			return
		}

		resp := toProfileResponse(p)
		if c.Query("effective") == "true" {
			mergedCfg, err := rt.EffectiveProfileConfig(p)
			if err != nil {
				core.RespondInternalError(c, err)
				return
			}
			resp.EffectiveConfig = mergedCfg.Redact()
		}
		c.JSON(http.StatusOK, resp)
	}
}

func createProfile(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		repo := profileRepoFromRuntime(rt)
		if repo == nil {
			core.RespondInternalError(c, errors.New("profile repository unavailable"))
			return
		}

		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxProfileBodyBytes)
		var req CreateProfileRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		ctx := c.Request.Context()
		p := &profile.Profile{}

		if cloneKey := strings.TrimSpace(req.CloneFrom); cloneKey != "" {
			srcModel, err := repo.FindByIDOrSlugOrName(ctx, cloneKey)
			if err != nil {
				if database.IsNotFound(err) {
					c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: "source profile not found"})
					return
				}
				core.RespondInternalError(c, err)
				return
			}
			src, err := profile.DecodeModel(srcModel)
			if err != nil {
				core.RespondInternalError(c, err)
				return
			}
			p.Description = src.Description
			p.SourceDir = src.SourceDir
			p.DestinationDir = src.DestinationDir
			p.DefaultApplyPlan = applyplan.Clone(src.DefaultApplyPlan)
			if len(src.SelectedScrapers) > 0 {
				p.SelectedScrapers = append([]string(nil), src.SelectedScrapers...)
			}
			p.Overrides = src.Overrides
		}

		if req.Name != nil {
			p.Name = strings.TrimSpace(*req.Name)
		}
		if req.Slug != nil {
			p.Slug = strings.TrimSpace(*req.Slug)
		}
		if p.Slug == "" && p.Name != "" {
			p.Slug = profile.NormalizeSlug(p.Name)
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

		p.ID = uuid.New().String()
		p.Version = 1

		persistNewProfile(ctx, c, rt, repo, p)
	}
}

func updateProfile(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		repo := profileRepoFromRuntime(rt)
		if repo == nil {
			core.RespondInternalError(c, errors.New("profile repository unavailable"))
			return
		}

		ctx := c.Request.Context()
		id := c.Param("id")
		existingModel, err := repo.FindByID(ctx, id)
		if err != nil {
			if database.IsNotFound(err) {
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: profileNotFoundMessage})
				return
			}
			core.RespondInternalError(c, err)
			return
		}

		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxProfileBodyBytes)
		var req UpdateProfileRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		name := strings.TrimSpace(req.Name)
		slug := strings.TrimSpace(req.Slug)
		if slug == "" && name != "" {
			slug = profile.NormalizeSlug(name)
		}

		p := &profile.Profile{
			ID:               existingModel.ID,
			Slug:             slug,
			Name:             name,
			Description:      req.Description,
			SourceDir:        req.SourceDir,
			DestinationDir:   req.DestinationDir,
			DefaultApplyPlan: applyplan.Clone(req.DefaultApplyPlan),
			SelectedScrapers: append([]string(nil), req.SelectedScrapers...),
			Overrides:        req.Overrides,
		}

		model, err := validateAndEncodeProfile(rt, p)
		if err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		dup, dupErr := repo.FindBySlug(ctx, p.Slug)
		if dupErr != nil && !database.IsNotFound(dupErr) {
			core.RespondInternalError(c, dupErr)
			return
		}
		if dup != nil && dup.ID != existingModel.ID {
			c.JSON(http.StatusConflict, contracts.ErrorResponse{Error: fmt.Sprintf("profile slug %q already exists", p.Slug)})
			return
		}

		if err := repo.Update(ctx, model); err != nil {
			if database.IsNotFound(err) {
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: profileNotFoundMessage})
				return
			}
			if isUniqueConstraintErr(err) {
				c.JSON(http.StatusConflict, contracts.ErrorResponse{Error: fmt.Sprintf("profile slug %q already exists", p.Slug)})
				return
			}
			core.RespondInternalError(c, err)
			return
		}

		rt.InvalidateProfileCache(existingModel.ID)

		updated, err := profile.DecodeModel(model)
		if err != nil {
			core.RespondInternalError(c, err)
			return
		}
		c.JSON(http.StatusOK, toProfileResponse(updated))
	}
}

func deleteProfile(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		repo := profileRepoFromRuntime(rt)
		if repo == nil {
			core.RespondInternalError(c, errors.New("profile repository unavailable"))
			return
		}

		ctx := c.Request.Context()
		id := c.Param("id")
		if _, err := repo.FindByID(ctx, id); err != nil {
			if database.IsNotFound(err) {
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: profileNotFoundMessage})
				return
			}
			core.RespondInternalError(c, err)
			return
		}

		if store := rt.Deps().GetJobStore(); store != nil {
			for _, job := range store.ListJobs() {
				if job != nil && job.Status == models.JobStatusRunning && job.ProfileID == id {
					c.JSON(http.StatusConflict, contracts.ErrorResponse{Error: "profile is in use by a running job"})
					return
				}
			}
		}

		if err := repo.Delete(ctx, id); err != nil {
			core.RespondInternalError(c, err)
			return
		}

		rt.InvalidateProfileCache(id)
		c.JSON(http.StatusOK, gin.H{"message": "Profile deleted successfully"})
	}
}

func exportProfile(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		repo := profileRepoFromRuntime(rt)
		if repo == nil {
			core.RespondInternalError(c, errors.New("profile repository unavailable"))
			return
		}

		row, err := repo.FindByIDOrSlugOrName(c.Request.Context(), c.Param("id"))
		if err != nil {
			if database.IsNotFound(err) {
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: profileNotFoundMessage})
				return
			}
			core.RespondInternalError(c, err)
			return
		}

		p, err := profile.DecodeModel(row)
		if err != nil {
			core.RespondInternalError(c, err)
			return
		}

		yamlBytes, err := profile.MarshalYAML(p)
		if err != nil {
			core.RespondInternalError(c, err)
			return
		}

		filename := p.Slug
		if filename == "" {
			filename = "profile"
		}
		c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.yaml\"", filename))
		c.Data(http.StatusOK, "application/x-yaml", yamlBytes)
	}
}

func extractImportYAML(contentType string, body []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("profile YAML is empty")
	}
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "application/json") {
		var req ImportProfileRequest
		if err := json.Unmarshal(trimmed, &req); err != nil {
			return nil, fmt.Errorf("invalid JSON payload: %w", err)
		}
		if strings.TrimSpace(req.YAML) == "" {
			return nil, fmt.Errorf("yaml field is required")
		}
		return []byte(req.YAML), nil
	}
	if ct == "" && bytes.HasPrefix(trimmed, []byte("{")) {
		var raw map[string]json.RawMessage
		if json.Unmarshal(trimmed, &raw) == nil {
			if _, hasYAML := raw["yaml"]; hasYAML {
				var req ImportProfileRequest
				if err := json.Unmarshal(trimmed, &req); err != nil {
					return nil, fmt.Errorf("invalid JSON payload: %w", err)
				}
				if strings.TrimSpace(req.YAML) == "" {
					return nil, fmt.Errorf("yaml field is required")
				}
				return []byte(req.YAML), nil
			}
		}
	}
	return body, nil
}

func importProfile(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		repo := profileRepoFromRuntime(rt)
		if repo == nil {
			core.RespondInternalError(c, errors.New("profile repository unavailable"))
			return
		}

		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxProfileBodyBytes)
		body, err := io.ReadAll(c.Request.Body)
		if err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		yamlBytes, err := extractImportYAML(c.GetHeader("Content-Type"), body)
		if err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		p, err := profile.UnmarshalYAML(yamlBytes)
		if err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		p.Name = strings.TrimSpace(p.Name)
		p.Slug = strings.TrimSpace(p.Slug)
		if p.Slug == "" && p.Name != "" {
			p.Slug = profile.NormalizeSlug(p.Name)
		}
		p.ID = uuid.New().String()
		p.Version = 1

		persistNewProfile(c.Request.Context(), c, rt, repo, p)
	}
}
