package coach

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes coach endpoints via Gin.
type Handler struct {
	svc ServiceI
}

// NewHandler creates a new coach Handler.
func NewHandler(svc ServiceI) *Handler {
	return &Handler{svc: svc}
}

// Register registers the coach routes.
func (h *Handler) Register(rg *gin.RouterGroup) {
	coaches := rg.Group("/coaches")
	{
		coaches.GET("", h.list)
		coaches.GET("/:id", h.get)
		coaches.PATCH("/me", h.updateProfile)
		coaches.PUT("/me/availability", h.setAvailability)
	}
}

// list handles GET /api/v1/coaches.
func (h *Handler) list(c *gin.Context) {
	specialty := c.Query("specialty")
	sessionMode := c.Query("session_mode")
	var maxPrice *int
	if mp := c.Query("max_price"); mp != "" {
		v, err := strconv.Atoi(mp)
		if err == nil {
			maxPrice = &v
		}
	}

	coaches, err := h.svc.ListCoaches(c.Request.Context(), specialty, sessionMode, maxPrice)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, coaches)
}

// get handles GET /api/v1/coaches/:id.
func (h *Handler) get(c *gin.Context) {
	idStr := c.Param("id")
	coachID, err := uuid.Parse(idStr)
	if err != nil {
		httpx.BadRequest(c, "invalid coach id", nil)
		return
	}

	profile, err := h.svc.GetProfile(c.Request.Context(), coachID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	if profile == nil {
		httpx.NotFound(c, "coach not found")
		return
	}
	httpx.OK(c, profile)
}

// updateProfile handles PATCH /api/v1/coaches/me.
func (h *Handler) updateProfile(c *gin.Context) {
	role, _ := c.Get("userRole")
	if r, ok := role.(domain.Role); !ok || r != domain.RoleCoach {
		httpx.Forbidden(c, "must be a coach")
		return
	}

	userIDStr, _ := c.Get("userID")
	coachID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	var req UpdateProfileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	if err := h.svc.UpdateProfile(c.Request.Context(), coachID, req); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// setAvailability handles PUT /api/v1/coaches/me/availability.
func (h *Handler) setAvailability(c *gin.Context) {
	role, _ := c.Get("userRole")
	if r, ok := role.(domain.Role); !ok || r != domain.RoleCoach {
		httpx.Forbidden(c, "must be a coach")
		return
	}

	userIDStr, _ := c.Get("userID")
	coachID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	var req SetAvailabilityRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	if err := h.svc.SetAvailability(c.Request.Context(), coachID, req); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// Compile-time interface check
var _ = http.StatusOK