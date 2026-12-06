package actress

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

const databaseNotConfiguredError = "database not configured"

type candidateListResponse struct {
	Candidates []models.Actress `json:"candidates"`
	Total      int64            `json:"total"`
}

// CandidatePromotionRequest is the presence-aware candidate promotion payload:
// omitted fields keep the candidate's scraped value while present empty fields
// clear it.
type CandidatePromotionRequest struct {
	FirstName    *string `json:"first_name,omitempty"`
	LastName     *string `json:"last_name,omitempty"`
	JapaneseName *string `json:"japanese_name,omitempty"`
	ThumbURL     *string `json:"thumb_url,omitempty"`
}

type collisionResponse struct {
	models.CreditCollision
	AllowedResolutions []string                          `json:"allowed_resolutions"`
	CurrentActressID   uint                              `json:"current_actress_id"`
	CurrentActress     *database.CollisionActressSummary `json:"current_actress,omitempty"`
}

type collisionListResponse struct {
	Collisions []collisionResponse `json:"collisions"`
}

// ListCandidates handles GET /actresses/candidates — quarantined scrape-created identities.
//
//	@Summary		List candidate identities
//	@Description	Returns quarantined identities created by scrape resolution misses.
//	@Tags			actresses
//	@Produce		json
//	@Param			limit	query		int	false	"Max results"	default(50)
//	@Param			offset	query		int	false	"Skip results"	default(0)
//	@Param			dismissed	query		bool	false	"List dismissed candidates instead of pending candidates"	default(false)
//	@Success		200		{object}	candidateListResponse
//	@Failure		400		{object}	contracts.ErrorResponse
//	@Failure		500		{object}	contracts.ErrorResponse
//	@Router			/api/v1/actresses/candidates [get]
func ListCandidates(deps ActressDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		dismissed, err := strconv.ParseBool(c.DefaultQuery("dismissed", "false"))
		if err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "dismissed must be a boolean"})
			return
		}
		limit, offset := core.ParsePagination(c, 50, 500)
		var list func(context.Context, int, int) ([]models.Actress, error)
		var countCandidates func(context.Context) (int64, error)
		if dismissed {
			if deps.DB == nil {
				c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: databaseNotConfiguredError})
				return
			}
			repo := database.NewActressRepository(deps.DB)
			list = repo.ListDismissedCandidates
			countCandidates = repo.CountDismissedCandidates
		} else {
			list = deps.ActressRepo.ListCandidates
			countCandidates = deps.ActressRepo.CountCandidates
		}
		candidates, err := list(c.Request.Context(), limit, offset)
		if err != nil {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: err.Error()})
			return
		}
		count, err := countCandidates(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: err.Error()})
			return
		}
		c.JSON(http.StatusOK, candidateListResponse{Candidates: candidates, Total: count})
	}
}

// PromoteCandidate handles POST /actresses/candidates/:id/promote — user confirms
// canonical fields; the candidate becomes a verified user-owned identity.
//
//	@Summary		Promote a candidate identity
//	@Description	Confirms canonical fields and marks the candidate verified and user-owned. Omitted fields keep scraped values; present empty fields clear them. The resolved first_name or japanese_name must remain non-empty, and a present non-empty thumb_url must use HTTP or HTTPS.
//	@Tags			actresses
//	@Accept			json
//	@Produce		json
//	@Param			id		path		int					true	"Candidate ID"
//	@Param			request	body		CandidatePromotionRequest	false	"Canonical fields (omitted = keep scraped value, present empty = clear)"
//	@Success		200		{object}	models.Actress
//	@Failure		400		{object}	contracts.ErrorResponse
//	@Failure		404		{object}	contracts.ErrorResponse
//	@Failure		409		{object}	contracts.ErrorResponse
//	@Failure		500		{object}	contracts.ErrorResponse
//	@Router			/api/v1/actresses/candidates/{id}/promote [post]
func PromoteCandidate(deps ActressDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := strconv.ParseUint(c.Param("id"), 10, 64)
		if err != nil || id == 0 {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "invalid candidate id"})
			return
		}
		var req CandidatePromotionRequest
		if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}
		existing, err := deps.ActressRepo.FindByID(c.Request.Context(), uint(id))
		if err != nil {
			if database.IsNotFound(err) {
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: "candidate not found"})
				return
			}
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: err.Error()})
			return
		}
		if existing.Verified {
			c.JSON(http.StatusConflict, contracts.ErrorResponse{Error: "identity is already verified"})
			return
		}
		first := resolveCandidatePromotionField(req.FirstName, existing.FirstName)
		last := resolveCandidatePromotionField(req.LastName, existing.LastName)
		jp := resolveCandidatePromotionField(req.JapaneseName, existing.JapaneseName)
		thumb := resolveCandidatePromotionField(req.ThumbURL, existing.ThumbURL)
		resolved := actressRequest{FirstName: first, LastName: last, JapaneseName: jp, ThumbURL: thumb}
		if err := validateActressRequest(&resolved); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}
		if req.ThumbURL != nil && thumb != "" && !isHTTPURL(thumb) {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "thumb_url must be a valid HTTP or HTTPS URL"})
			return
		}
		if err := deps.ActressRepo.PromoteCandidate(c.Request.Context(), uint(id), first, last, jp, thumb); err != nil {
			writeCandidateMutationError(c, err,
				candidateMutationErrorRule{database.ErrInvalidLookup, http.StatusBadRequest},
				candidateMutationErrorRule{database.ErrCandidateAlreadyVerified, http.StatusConflict},
				candidateMutationErrorRule{database.ErrCandidateDismissed, http.StatusConflict},
			)
			return
		}
		updated, err := deps.ActressRepo.FindByID(c.Request.Context(), uint(id))
		if err != nil {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: err.Error()})
			return
		}
		c.JSON(http.StatusOK, updated)
	}
}

type candidateMutationErrorRule struct {
	target error
	status int
}

// writeCandidateMutationError applies the route's rules in priority order, so
// the route keeps its original precedence for wrapped or joined errors.
func writeCandidateMutationError(c *gin.Context, err error, rules ...candidateMutationErrorRule) {
	status := http.StatusInternalServerError
	for _, rule := range rules {
		if errors.Is(err, rule.target) {
			status = rule.status
			break
		}
	}
	c.JSON(status, contracts.ErrorResponse{Error: err.Error()})
}

func resolveCandidatePromotionField(requested *string, current string) string {
	if requested == nil {
		return strings.TrimSpace(current)
	}
	return strings.TrimSpace(*requested)
}

func isHTTPURL(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && parsed.Host != "" && (parsed.Scheme == "http" || parsed.Scheme == "https")
}

// ResolveCollision handles POST /actresses/collisions/:id/resolve — user-only
// collision resolution with the four outcomes, applied atomically.
//
//	@Summary		Resolve a collision
//	@Description	Applies one of keep_identity, adopt_canonical, adopt_alias, or reassign atomically.
//	@Tags			actresses
//	@Accept			json
//	@Produce		json
//	@Param			id		path		int				true	"Collision ID"
//	@Param			request	body		object{resolution=string,target_actress_id=int}	true	"Resolution outcome"
//	@Success		200		{object}	object{resolved=bool,remaining_open=int}
//	@Failure		400		{object}	contracts.ErrorResponse
//	@Failure		404		{object}	contracts.ErrorResponse
//	@Failure		409		{object}	contracts.ErrorResponse
//	@Failure		500		{object}	contracts.ErrorResponse
//	@Router			/api/v1/actresses/collisions/{id}/resolve [post]
func ResolveCollision(deps ActressDeps) gin.HandlerFunc {
	type resolveRequest struct {
		Resolution      string `json:"resolution"`
		TargetActressID uint   `json:"target_actress_id"`
	}
	return func(c *gin.Context) {
		id, err := strconv.ParseUint(c.Param("id"), 10, 64)
		if err != nil || id == 0 {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "invalid collision id"})
			return
		}
		var req resolveRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}
		if deps.DB == nil {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: databaseNotConfiguredError})
			return
		}
		service := database.NewCollisionService(deps.DB)
		remaining, err := service.Resolve(c.Request.Context(), uint(id), req.Resolution, req.TargetActressID)
		if err != nil {
			if database.IsNotFound(err) {
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: err.Error()})
				return
			}
			if errors.Is(err, database.ErrCollisionNotOpen) || errors.Is(err, database.ErrActressAliasOwnershipConflict) || errors.Is(err, database.ErrActressAliasAmbiguous) {
				c.JSON(http.StatusConflict, contracts.ErrorResponse{Error: err.Error()})
				return
			}
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"resolved": true, "remaining_open": remaining})
	}
}

// ListCollisions handles GET /actresses/collisions?movie_id= — open collisions.
//
//	@Summary		List open collisions
//	@Description	Returns open scrape-vs-identity collisions for a movie.
//	@Tags			actresses
//	@Produce		json
//	@Param			movie_id	query		string	true	"Movie content ID"
//	@Success		200			{object}	collisionListResponse
//	@Failure		400			{object}	contracts.ErrorResponse
//	@Failure		500			{object}	contracts.ErrorResponse
//	@Router			/api/v1/actresses/collisions [get]
func ListCollisions(deps ActressDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		movieID := c.Query("movie_id")
		if movieID == "" {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "movie_id is required"})
			return
		}
		collisions, err := deps.CreditCollisionRepo.ListOpenByMovie(c.Request.Context(), movieID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: err.Error()})
			return
		}
		if deps.DB == nil {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: databaseNotConfiguredError})
			return
		}
		actionContexts, err := database.NewCollisionService(deps.DB).ActionContexts(c.Request.Context(), collisions)
		if err != nil {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: err.Error()})
			return
		}
		response := make([]collisionResponse, 0, len(collisions))
		for i := range collisions {
			actionContext := actionContexts[collisions[i].ID]
			response = append(response, collisionResponse{
				CreditCollision:    collisions[i],
				AllowedResolutions: actionContext.AllowedResolutions,
				CurrentActressID:   actionContext.CurrentActressID,
				CurrentActress:     actionContext.CurrentActress,
			})
		}
		c.JSON(http.StatusOK, collisionListResponse{Collisions: response})
	}
}

// UpdateCreditOverride handles POST /actresses/credits/:id/override — per-movie display override.
//
//	@Summary		Set a credit display override
//	@Description	Overrides one movie's displayed actress name without mutating the shared identity.
//	@Tags			actresses
//	@Accept			json
//	@Produce		json
//	@Param			id		path		int								true	"Credit ID"
//	@Param			request	body		object{override_name=string,user_override=bool}	true	"Override payload"
//	@Success		200		{object}	object{ok=bool}
//	@Failure		400		{object}	contracts.ErrorResponse
//	@Failure		404		{object}	contracts.ErrorResponse
//	@Failure		500		{object}	contracts.ErrorResponse
//	@Router			/api/v1/actresses/credits/{id}/override [post]
func UpdateCreditOverride(deps ActressDeps) gin.HandlerFunc {
	type overrideRequest struct {
		OverrideName string `json:"override_name"`
		UserOverride bool   `json:"user_override"`
	}
	return func(c *gin.Context) {
		id, err := strconv.ParseUint(c.Param("id"), 10, 64)
		if err != nil || id == 0 {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "invalid credit id"})
			return
		}
		var req overrideRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}
		if deps.DB == nil {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: databaseNotConfiguredError})
			return
		}
		service := database.NewCollisionService(deps.DB)
		if err := service.UpdateCreditOverride(c.Request.Context(), uint(id), req.OverrideName, req.UserOverride); err != nil {
			if database.IsNotFound(err) {
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: err.Error()})
				return
			}
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
}

// SuppressCredit handles POST /actresses/credits/:id/suppress — user removal tombstone.
//
//	@Summary		Suppress a credit
//	@Description	Marks a credit user-removed so later scrapes cannot resurrect it.
//	@Tags			actresses
//	@Accept			json
//	@Produce		json
//	@Param			id		path		int						true	"Credit ID"
//	@Param			request	body		object{suppressed=bool}	true	"Suppression state"
//	@Success		200		{object}	object{ok=bool}
//	@Failure		400		{object}	contracts.ErrorResponse
//	@Failure		404		{object}	contracts.ErrorResponse
//	@Failure		500		{object}	contracts.ErrorResponse
//	@Router			/api/v1/actresses/credits/{id}/suppress [post]
func SuppressCredit(deps ActressDeps) gin.HandlerFunc {
	type suppressRequest struct {
		Suppressed bool `json:"suppressed"`
	}
	return func(c *gin.Context) {
		id, err := strconv.ParseUint(c.Param("id"), 10, 64)
		if err != nil || id == 0 {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "invalid credit id"})
			return
		}
		var req suppressRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}
		if deps.DB == nil {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: databaseNotConfiguredError})
			return
		}
		service := database.NewCollisionService(deps.DB)
		if err := service.SetCreditSuppressed(c.Request.Context(), uint(id), req.Suppressed); err != nil {
			if database.IsNotFound(err) {
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: err.Error()})
				return
			}
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
}
