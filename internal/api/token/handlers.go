package token

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	_ "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/models"
)

type createTokenRequest struct {
	Name string `json:"name"`
}

type tokenResponse struct {
	Token       string     `json:"token"`
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	TokenPrefix string     `json:"token_prefix"`
	CreatedAt   time.Time  `json:"created_at"`
	LastUsedAt  *time.Time `json:"last_used_at"`
}

type tokenListResponse struct {
	Tokens []tokenListItem `json:"tokens"`
	Count  int             `json:"count"`
}

type tokenListItem struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	TokenPrefix string     `json:"token_prefix"`
	CreatedAt   time.Time  `json:"created_at"`
	LastUsedAt  *time.Time `json:"last_used_at"`
}

func toTokenResponse(tok *models.ApiToken, fullToken string) tokenResponse {
	return tokenResponse{
		Token: fullToken, ID: tok.ID, Name: tok.Name,
		TokenPrefix: tok.TokenPrefix, CreatedAt: tok.CreatedAt, LastUsedAt: tok.LastUsedAt,
	}
}

// @Summary Create API token
// @Description Create a new API token with an optional name
// @Tags tokens
// @Accept json
// @Produce json
// @Param request body createTokenRequest true "Token details"
// @Success 201 {object} tokenResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/tokens [post]
func createToken(svc *TokenService) gin.HandlerFunc {
	return func(c *gin.Context) {
		req, ok := core.BindJSON[createTokenRequest](c)
		if !ok {
			return
		}
		tok, fullToken, err := svc.Create(c.Request.Context(), req.Name)
		if core.WriteInternalErrorIf(c, err) {
			return
		}
		c.JSON(http.StatusCreated, toTokenResponse(tok, fullToken))
	}
}

// @Summary List API tokens
// @Description List all active (non-revoked) API tokens
// @Tags tokens
// @Produce json
// @Success 200 {object} tokenListResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/tokens [get]
func listTokens(svc *TokenService) gin.HandlerFunc {
	return func(c *gin.Context) {
		tokens, err := svc.List(c.Request.Context())
		if core.WriteInternalErrorIf(c, err) {
			return
		}
		items := core.MapSlice(tokens, func(t models.ApiToken) tokenListItem {
			return tokenListItem{ID: t.ID, Name: t.Name, TokenPrefix: t.TokenPrefix, CreatedAt: t.CreatedAt, LastUsedAt: t.LastUsedAt}
		})
		c.JSON(http.StatusOK, tokenListResponse{Tokens: items, Count: len(items)})
	}
}

// @Summary Revoke API token
// @Description Revoke an API token by ID, making it immediately invalid
// @Tags tokens
// @Produce json
// @Param id path string true "Token ID"
// @Success 200 {object} map[string]string
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/tokens/{id} [delete]
func revokeToken(svc *TokenService) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		if err := svc.Revoke(c.Request.Context(), id); err != nil {
			core.WriteLookupError(c, err, "token not found")
			return
		}
		c.JSON(http.StatusOK, gin.H{"message": "token revoked", "id": id})
	}
}

// @Summary Regenerate API token
// @Description Regenerate an API token by ID, returning a new token value and invalidating the old one
// @Tags tokens
// @Produce json
// @Param id path string true "Token ID"
// @Success 200 {object} tokenResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/tokens/{id}/regenerate [post]
func regenerateToken(svc *TokenService) gin.HandlerFunc {
	return func(c *gin.Context) {
		tok, fullToken, err := svc.Regenerate(c.Request.Context(), c.Param("id"))
		if err != nil {
			core.WriteLookupError(c, err, "token not found")
			return
		}
		c.JSON(http.StatusOK, toTokenResponse(tok, fullToken))
	}
}
