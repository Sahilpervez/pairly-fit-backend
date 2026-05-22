package notification

import (
	"errors"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes notification endpoints via Gin.
type Handler struct{ svc *Service }

// NewHandler creates a new notification Handler.
func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// Register mounts all notification and push-token routes under the authed group.
func (h *Handler) Register(authed *gin.RouterGroup) {
	authed.GET("/notifications", h.list)
	authed.POST("/notifications/:id/read", h.markRead)
	authed.POST("/notifications/read-all", h.markAllRead)
	authed.POST("/push-tokens", h.registerToken)
	authed.DELETE("/push-tokens/:id", h.deleteToken)
}

func (h *Handler) getUserID(c *gin.Context) (uuid.UUID, error) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		return uuid.Nil, httpx.ErrUnauthorized
	}
	return userID, nil
}

// list handles GET /notifications.
//
//	@Summary		List notifications
//	@Description	Returns a paginated list of notifications for the authenticated user.
//	@Tags			notifications
//	@Produce		json
//	@Security		BearerAuth
//	@Param			limit	query		int	false	"Max items (1-100, default 20)"
//	@Param			offset	query		int	false	"Pagination offset"
//	@Success		200		{object}	[]NotificationResponse
//	@Failure		401		{object}	httpx.AppError
//	@Router			/notifications [get]
func (h *Handler) list(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	limit, _ := strconv.Atoi(c.Query("limit"))
	offset, _ := strconv.Atoi(c.Query("offset"))

	data, total, err := h.svc.List(c.Request.Context(), userID, limit, offset)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	hasMore := int64(offset+len(data)) < total
	httpx.Paginated(c, data, httpx.PaginationMeta{HasMore: hasMore, Total: total})
}

// markRead handles POST /notifications/:id/read.
//
//	@Summary		Mark notification as read
//	@Description	Marks a single notification as read. Idempotent — returns 204 even if already read.
//	@Tags			notifications
//	@Security		BearerAuth
//	@Param			id	path	string	true	"Notification ID (UUID)"
//	@Success		204
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Router			/notifications/{id}/read [post]
func (h *Handler) markRead(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid notification id", nil)
		return
	}

	if err := h.svc.MarkRead(c.Request.Context(), userID, id); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// markAllRead handles POST /notifications/read-all.
//
//	@Summary		Mark all notifications as read
//	@Description	Marks all unread notifications for the authenticated user as read. Idempotent.
//	@Tags			notifications
//	@Security		BearerAuth
//	@Success		204
//	@Failure		401	{object}	httpx.AppError
//	@Router			/notifications/read-all [post]
func (h *Handler) markAllRead(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	if err := h.svc.MarkAllRead(c.Request.Context(), userID); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// registerToken handles POST /push-tokens.
//
//	@Summary		Register push token
//	@Description	Registers or updates a device push token for the authenticated user.
//	@Tags			notifications
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		RegisterPushTokenRequest	true	"Push token payload"
//	@Success		201		{object}	PushTokenResponse
//	@Failure		400		{object}	httpx.AppError
//	@Failure		401		{object}	httpx.AppError
//	@Failure		422		{object}	httpx.AppError
//	@Router			/push-tokens [post]
func (h *Handler) registerToken(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	var req RegisterPushTokenRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	resp, err := h.svc.RegisterToken(c.Request.Context(), userID, req)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.Created(c, resp)
}

// deleteToken handles DELETE /push-tokens/:id.
//
//	@Summary		Delete push token
//	@Description	Removes a push token owned by the authenticated user.
//	@Tags			notifications
//	@Security		BearerAuth
//	@Param			id	path	string	true	"Token ID (UUID)"
//	@Success		204
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		404	{object}	httpx.AppError
//	@Router			/push-tokens/{id} [delete]
func (h *Handler) deleteToken(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid token id", nil)
		return
	}

	if err := h.svc.DeleteToken(c.Request.Context(), userID, id); err != nil {
		// Translate local ErrNotFound to the httpx sentinel so WriteError maps it to 404.
		// notification.ErrNotFound and httpx.ErrNotFound are distinct error values;
		// WriteError only recognises httpx.ErrNotFound.
		if errors.Is(err, ErrNotFound) {
			httpx.WriteError(c, httpx.ErrNotFound)
			return
		}
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}
