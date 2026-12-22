package actress

import (
	"net/http"

	"github.com/gin-gonic/gin"

	_ "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
)

type aliasGroupResponse struct {
	Canonical string   `json:"canonical"`
	Names     []string `json:"names"`
}

// @Summary Get actress alias group
// @Description Resolve a name to its full set of known names (canonical plus all aliases that resolve to it). Returns empty canonical/names when the name is unknown to the alias table.
// @Tags actress
// @Produce json
// @Param name query string true "Actress name (alias or canonical) to resolve"
// @Success 200 {object} actress.aliasGroupResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/actresses/alias-group [get]
func getAliasGroup(deps ActressDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		name, ok := core.RequireQuery(c, "name", "name query parameter is required")
		if !ok {
			return
		}
		if deps.ActressAliasRepo == nil {
			c.JSON(http.StatusOK, aliasGroupResponse{})
			return
		}
		group, err := deps.ActressAliasRepo.GetAliasGroup(c.Request.Context(), name)
		if core.WriteInternalErrorIf(c, err) {
			return
		}
		names := group.Names
		if names == nil {
			names = []string{}
		}
		c.JSON(http.StatusOK, aliasGroupResponse{Canonical: group.Canonical, Names: names})
	}
}
