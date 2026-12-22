package actress

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	_ "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

const databaseNotConfiguredError = "database not configured"

type candidateListResponse struct {
	Candidates []models.Actress `json:"candidates"`
	Total      int64            `json:"total"`
}

// CandidatePromotionRequest is the presence-aware candidate promotion payload: omitted fields keep the candidate's scraped value while present empty fields clear it.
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

func requireActressDB(c *gin.Context, deps ActressDeps) bool {
	if deps.DB == nil {
		core.WriteError(c, http.StatusInternalServerError, databaseNotConfiguredError)
		return false
	}
	return true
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
		if core.WriteErrorMsgIf(c, http.StatusBadRequest, err, "dismissed must be a boolean") {
			return
		}
		limit, offset := core.ParsePagination(c, 50, 500)
		var list func(context.Context, int, int) ([]models.Actress, error)
		var countCandidates func(context.Context) (int64, error)
		if dismissed {
			if !requireActressDB(c, deps) {
				return
			}
			repo := database.NewActressRepository(deps.DB)
			list, countCandidates = repo.ListDismissedCandidates, repo.CountDismissedCandidates
		} else {
			list, countCandidates = deps.ActressRepo.ListCandidates, deps.ActressRepo.CountCandidates
		}
		candidates, err := list(c.Request.Context(), limit, offset)
		if core.WriteErrorIf(c, http.StatusInternalServerError, err) {
			return
		}
		count, err := countCandidates(c.Request.Context())
		if core.WriteErrorIf(c, http.StatusInternalServerError, err) {
			return
		}
		c.JSON(http.StatusOK, candidateListResponse{Candidates: candidates, Total: count})
	}
}

// PromoteCandidate handles POST /actresses/candidates/:id/promote — user confirms canonical fields; the candidate becomes a verified user-owned identity.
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
		id, ok := core.ParsePositiveUintParam(c, "id", "invalid candidate id")
		if !ok {
			return
		}
		var req CandidatePromotionRequest
		if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
			core.WriteError(c, http.StatusBadRequest, err.Error())
			return
		}
		existing, err := deps.ActressRepo.FindByID(c.Request.Context(), id)
		if err != nil {
			core.WriteLookupRawError(c, err, "candidate not found")
			return
		}
		if existing.Verified {
			core.WriteError(c, http.StatusConflict, "identity is already verified")
			return
		}
		first := resolveCandidatePromotionField(req.FirstName, existing.FirstName)
		last := resolveCandidatePromotionField(req.LastName, existing.LastName)
		jp := resolveCandidatePromotionField(req.JapaneseName, existing.JapaneseName)
		thumb := resolveCandidatePromotionField(req.ThumbURL, existing.ThumbURL)
		resolved := actressRequest{FirstName: first, LastName: last, JapaneseName: jp, ThumbURL: thumb}
		if core.WriteErrorIf(c, http.StatusBadRequest, validateActressRequest(&resolved)) {
			return
		}
		if req.ThumbURL != nil && thumb != "" && !core.IsValidHTTPURL(thumb) {
			core.WriteError(c, http.StatusBadRequest, "thumb_url must be a valid HTTP or HTTPS URL")
			return
		}
		if err := deps.ActressRepo.PromoteCandidate(c.Request.Context(), id, first, last, jp, thumb); err != nil {
			writeCandidateMutationError(c, err,
				candidateMutationErrorRule{database.ErrInvalidLookup, http.StatusBadRequest},
				candidateMutationErrorRule{database.ErrCandidateAlreadyVerified, http.StatusConflict},
				candidateMutationErrorRule{database.ErrCandidateDismissed, http.StatusConflict},
			)
			return
		}
		updated, err := deps.ActressRepo.FindByID(c.Request.Context(), id)
		if core.WriteErrorIf(c, http.StatusInternalServerError, err) {
			return
		}
		c.JSON(http.StatusOK, updated)
	}
}

type candidateMutationErrorRule struct {
	target error
	status int
}

func writeCandidateMutationError(c *gin.Context, err error, rules ...candidateMutationErrorRule) {
	status := http.StatusInternalServerError
	for _, rule := range rules {
		if errors.Is(err, rule.target) {
			status = rule.status
			break
		}
	}
	core.WriteError(c, status, err.Error())
}

func resolveCandidatePromotionField(requested *string, current string) string {
	if requested == nil {
		return strings.TrimSpace(current)
	}
	return strings.TrimSpace(*requested)
}

// ResolveCollision handles POST /actresses/collisions/:id/resolve — user-only collision resolution with the four outcomes, applied atomically.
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
		id, ok := core.ParsePositiveUintParam(c, "id", "invalid collision id")
		if !ok {
			return
		}
		req, ok := core.BindJSON[resolveRequest](c)
		if !ok || !requireActressDB(c, deps) {
			return
		}
		remaining, err := database.NewCollisionService(deps.DB).Resolve(c.Request.Context(), id, req.Resolution, req.TargetActressID)
		if err != nil {
			status := http.StatusBadRequest
			switch {
			case database.IsNotFound(err):
				status = http.StatusNotFound
			case errors.Is(err, database.ErrCollisionNotOpen), errors.Is(err, database.ErrActressAliasOwnershipConflict), errors.Is(err, database.ErrActressAliasAmbiguous):
				status = http.StatusConflict
			}
			core.WriteError(c, status, err.Error())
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
			core.WriteError(c, http.StatusBadRequest, "movie_id is required")
			return
		}
		collisions, err := deps.CreditCollisionRepo.ListOpenByMovie(c.Request.Context(), movieID)
		if core.WriteErrorIf(c, http.StatusInternalServerError, err) || !requireActressDB(c, deps) {
			return
		}
		actionContexts, err := database.NewCollisionService(deps.DB).ActionContexts(c.Request.Context(), collisions)
		if core.WriteErrorIf(c, http.StatusInternalServerError, err) {
			return
		}
		response := core.MapSlice(collisions, func(col models.CreditCollision) collisionResponse {
			ac := actionContexts[col.ID]
			return collisionResponse{
				CreditCollision:    col,
				AllowedResolutions: ac.AllowedResolutions,
				CurrentActressID:   ac.CurrentActressID,
				CurrentActress:     ac.CurrentActress,
			}
		})
		c.JSON(http.StatusOK, collisionListResponse{Collisions: response})
	}
}

func mutateCreditHandler[Req any](deps ActressDeps, apply func(context.Context, *database.CollisionService, uint, Req) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := core.ParsePositiveUintParam(c, "id", "invalid credit id")
		if !ok {
			return
		}
		req, ok := core.BindJSON[Req](c)
		if !ok || !requireActressDB(c, deps) {
			return
		}
		if err := apply(c.Request.Context(), database.NewCollisionService(deps.DB), id, req); err != nil {
			core.WriteLookupRawError(c, err, err.Error())
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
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
	return mutateCreditHandler(deps, func(ctx context.Context, svc *database.CollisionService, id uint, req overrideRequest) error {
		return svc.UpdateCreditOverride(ctx, id, req.OverrideName, req.UserOverride)
	})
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
	return mutateCreditHandler(deps, func(ctx context.Context, svc *database.CollisionService, id uint, req suppressRequest) error {
		return svc.SetCreditSuppressed(ctx, id, req.Suppressed)
	})
}
