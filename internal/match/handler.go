package match

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/httpx"
)

// Handler exposes match endpoints via Gin.
type Handler struct {
	svc *Service
}

// NewHandler creates a new match Handler.
func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// Register registers the match routes under the given v1 group.
func (h *Handler) Register(rg *gin.RouterGroup) {
	matches := rg.Group("/matches")
	{
		matches.GET("", h.listMatches)
		matches.DELETE("/:id", h.unmatch)
	}
}

// listMatches returns all matches for the current user.
//
// @Summary List matches
// @Description Returns all matches for the authenticated user
// @Tags matches
// @Produce json
// @Security BearerAuth
// @Success 200 {object} []MatchListItem
// @Router /api/v1/matches [get]
func (h *Handler) listMatches(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	matches, err := h.svc.ListMatches(c.Request.Context(), userID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, matches)
}

// unmatch removes a match.
//
// @Summary Unmatch
// @Description Removes a match by ID
// @Tags matches
// @Produce json
// @Security BearerAuth
// @Param id path string true "Match ID"
// @Success 204
// @Failure 404 {object} httpx.AppError
// @Router /api/v1/matches/{id} [delete]
func (h *Handler) unmatch(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	matchIDStr := c.Param("id")
	matchID, err := uuid.Parse(matchIDStr)
	if err != nil {
		httpx.BadRequest(c, "invalid match id", nil)
		return
	}

	if err := h.svc.Unmatch(c.Request.Context(), matchID, userID); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

var _ = http.StatusOK