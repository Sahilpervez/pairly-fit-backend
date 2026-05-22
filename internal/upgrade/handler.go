package upgrade

import (
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes upgrade endpoints via Gin.
type Handler struct {
	svc ServiceI
}

// NewHandler creates a new upgrade Handler.
func NewHandler(svc ServiceI) *Handler {
	return &Handler{svc: svc}
}

// RegisterUser registers the user-facing upgrade routes (JWT required).
func (h *Handler) RegisterUser(rg *gin.RouterGroup) {
	upgrade := rg.Group("/upgrade-requests")
	{
		upgrade.POST("", h.submit)
		upgrade.GET("/me", h.getMyRequest)
	}
}

// RegisterAdmin registers admin-only upgrade routes.
// Mounted under a group already guarded by RequireRole(RoleAdmin).
func (h *Handler) RegisterAdmin(rg *gin.RouterGroup) {
	upgrade := rg.Group("/upgrade-requests")
	{
		upgrade.GET("", h.adminList)
		upgrade.POST("/:id/approve", h.adminApprove)
		upgrade.POST("/:id/reject", h.adminReject)
	}
}

// submit handles POST /api/v1/upgrade-requests.
func (h *Handler) submit(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	var req SubmitUpgradeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	resp, err := h.svc.Submit(c.Request.Context(), userID, req)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.Created(c, resp)
}

// getMyRequest handles GET /api/v1/upgrade-requests/me.
func (h *Handler) getMyRequest(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	resp, err := h.svc.GetMyRequest(c.Request.Context(), userID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			httpx.WriteError(c, httpx.ErrNotFound)
			return
		}
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, resp)
}

// adminList handles GET /api/v1/admin/upgrade-requests.
func (h *Handler) adminList(c *gin.Context) {
	// Simple pagination via query params
	limit := 20
	offset := 0
	reqs, err := h.svc.AdminList(c.Request.Context(), limit, offset)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, reqs)
}

// adminApprove handles POST /api/v1/admin/upgrade-requests/:id/approve.
func (h *Handler) adminApprove(c *gin.Context) {
	idStr := c.Param("id")
	requestID, err := uuid.Parse(idStr)
	if err != nil {
		httpx.BadRequest(c, "invalid request id", nil)
		return
	}

	adminIDStr, _ := c.Get("userID")
	adminID, err := uuid.Parse(adminIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid admin id in token")
		return
	}

	if err := h.svc.AdminApprove(c.Request.Context(), requestID, adminID); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// adminReject handles POST /api/v1/admin/upgrade-requests/:id/reject.
func (h *Handler) adminReject(c *gin.Context) {
	idStr := c.Param("id")
	requestID, err := uuid.Parse(idStr)
	if err != nil {
		httpx.BadRequest(c, "invalid request id", nil)
		return
	}

	var req RejectRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}

	adminIDStr, _ := c.Get("userID")
	adminID, err := uuid.Parse(adminIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid admin id in token")
		return
	}

	if err := h.svc.AdminReject(c.Request.Context(), requestID, adminID, req.Reason); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// RejectRequest is the payload for rejecting an upgrade request.
type RejectRequest struct {
	Reason string `json:"reason" validate:"required"`
}

