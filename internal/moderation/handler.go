package moderation

import (
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes moderation endpoints via Gin.
type Handler struct {
	svc *Service
}

// NewHandler creates a new moderation Handler.
func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// Register registers the moderation routes under the given v1 group.
func (h *Handler) Register(rg *gin.RouterGroup) {
	rg.POST("/reports", h.createReport)
	rg.POST("/blocks", h.createBlock)
	rg.DELETE("/blocks/:userId", h.deleteBlock)
	rg.GET("/blocks", h.getBlocks)
}

func (h *Handler) getUserID(c *gin.Context) (uuid.UUID, error) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		return uuid.Nil, httpx.ErrUnauthorized
	}
	return userID, nil
}

// createReport handles POST /api/v1/reports.
func (h *Handler) createReport(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	var req ReportRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	if err := h.svc.ReportUser(c.Request.Context(), userID, req.TargetUserID, req.Reason, req.Details); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.Created(c, gin.H{"message": "report created"})
}

// createBlock handles POST /api/v1/blocks.
func (h *Handler) createBlock(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	var req BlockRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	if err := h.svc.BlockUser(c.Request.Context(), userID, req.UserID); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.Created(c, gin.H{"message": "user blocked"})
}

// deleteBlock handles DELETE /api/v1/blocks/:userId.
func (h *Handler) deleteBlock(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	blockedIDStr := c.Param("userId")
	blockedID, err := uuid.Parse(blockedIDStr)
	if err != nil {
		httpx.BadRequest(c, "invalid user id", nil)
		return
	}

	if err := h.svc.UnblockUser(c.Request.Context(), userID, blockedID); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// getBlocks handles GET /api/v1/blocks.
func (h *Handler) getBlocks(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	blockedIDs, err := h.svc.GetBlocks(c.Request.Context(), userID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, gin.H{"blocked_user_ids": blockedIDs})
}

