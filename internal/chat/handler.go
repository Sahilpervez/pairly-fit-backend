package chat

import (
	"errors"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes chat endpoints via Gin.
type Handler struct{ svc *Service }

// NewHandler creates a new chat Handler.
func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// Register mounts all conversation and message routes under the authed group.
func (h *Handler) Register(authed *gin.RouterGroup) {
	authed.GET("/conversations", h.listConversations)
	authed.GET("/conversations/:id/messages", h.listMessages)
	authed.POST("/conversations/:id/messages", h.sendMessage)
	authed.POST("/conversations/:id/read", h.markRead)
	authed.POST("/conversations/:id/upload", h.presignUpload)
}

func (h *Handler) getUserID(c *gin.Context) (uuid.UUID, error) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		return uuid.Nil, httpx.ErrUnauthorized
	}
	return userID, nil
}

// writeChatError translates chat domain sentinels to the appropriate httpx errors.
func writeChatError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrConversationNotFound):
		httpx.WriteError(c, httpx.ErrNotFound)
	case errors.Is(err, ErrForbidden):
		httpx.WriteError(c, httpx.ErrForbidden)
	case errors.Is(err, ErrInvalidContentType):
		httpx.WriteError(c, httpx.ErrBadRequest)
	default:
		httpx.WriteError(c, err)
	}
}

// listConversations handles GET /conversations.
//
//	@Summary		List conversations
//	@Description	Returns all active (non-unmatched) conversations for the authenticated user, newest activity first.
//	@Tags			chat
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	[]ConversationResponse
//	@Failure		401	{object}	httpx.AppError
//	@Router			/conversations [get]
func (h *Handler) listConversations(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	data, err := h.svc.ListConversations(c.Request.Context(), userID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	httpx.OK(c, data)
}

// listMessages handles GET /conversations/:id/messages.
//
//	@Summary		List messages
//	@Description	Returns paginated messages for a conversation, newest first.
//	@Tags			chat
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string	true	"Conversation ID (UUID)"
//	@Param			limit	query		int		false	"Max items (1-100, default 30)"
//	@Param			offset	query		int		false	"Pagination offset"
//	@Success		200		{object}	[]MessageResponse
//	@Failure		400		{object}	httpx.AppError
//	@Failure		401		{object}	httpx.AppError
//	@Failure		403		{object}	httpx.AppError
//	@Failure		404		{object}	httpx.AppError
//	@Router			/conversations/{id}/messages [get]
func (h *Handler) listMessages(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	convID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid conversation id", nil)
		return
	}

	limit, _ := strconv.Atoi(c.Query("limit"))
	offset, _ := strconv.Atoi(c.Query("offset"))

	data, total, err := h.svc.GetMessages(c.Request.Context(), userID, convID, limit, offset)
	if err != nil {
		writeChatError(c, err)
		return
	}

	hasMore := int64(offset+len(data)) < total
	httpx.Paginated(c, data, httpx.PaginationMeta{HasMore: hasMore, Total: total})
}

// sendMessage handles POST /conversations/:id/messages.
//
//	@Summary		Send message
//	@Description	Sends a message in a conversation. Returns the created message immediately; push notification fires non-blocking.
//	@Tags			chat
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string				true	"Conversation ID (UUID)"
//	@Param			body	body		SendMessageRequest	true	"Message payload"
//	@Success		201		{object}	MessageResponse
//	@Failure		400		{object}	httpx.AppError
//	@Failure		401		{object}	httpx.AppError
//	@Failure		403		{object}	httpx.AppError
//	@Failure		404		{object}	httpx.AppError
//	@Failure		422		{object}	httpx.AppError
//	@Router			/conversations/{id}/messages [post]
func (h *Handler) sendMessage(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	convID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid conversation id", nil)
		return
	}

	var req SendMessageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	resp, err := h.svc.SendMessage(c.Request.Context(), userID, convID, req)
	if err != nil {
		writeChatError(c, err)
		return
	}

	httpx.Created(c, resp)
}

// markRead handles POST /conversations/:id/read.
//
//	@Summary		Mark messages as read
//	@Description	Idempotently marks all messages up to and including up_to_message_id as read. Returns 204 on success or if already read.
//	@Tags			chat
//	@Accept			json
//	@Security		BearerAuth
//	@Param			id		path	string			true	"Conversation ID (UUID)"
//	@Param			body	body	MarkReadRequest	true	"Mark-read payload"
//	@Success		204
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		403	{object}	httpx.AppError
//	@Failure		404	{object}	httpx.AppError
//	@Router			/conversations/{id}/read [post]
func (h *Handler) markRead(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	convID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid conversation id", nil)
		return
	}

	var req MarkReadRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	if err := h.svc.MarkRead(c.Request.Context(), userID, convID, req.UpToMessageID); err != nil {
		writeChatError(c, err)
		return
	}

	httpx.NoContent(c)
}

// uploadReq is the JSON body for the presign-upload endpoint.
type uploadReq struct {
	ContentType string `json:"content_type" binding:"required"`
}

// presignUpload handles POST /conversations/:id/upload.
//
//	@Summary		Presign upload URL
//	@Description	Returns a presigned upload URL for an image attachment. Bytes are never proxied through the API.
//	@Tags			chat
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string		true	"Conversation ID (UUID)"
//	@Param			body	body		uploadReq	true	"Upload request payload"
//	@Success		200		{object}	UploadURLResponse
//	@Failure		400		{object}	httpx.AppError
//	@Failure		401		{object}	httpx.AppError
//	@Failure		403		{object}	httpx.AppError
//	@Failure		404		{object}	httpx.AppError
//	@Router			/conversations/{id}/upload [post]
func (h *Handler) presignUpload(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	convID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid conversation id", nil)
		return
	}

	var req uploadReq
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}

	resp, err := h.svc.PresignUpload(c.Request.Context(), userID, convID, req.ContentType)
	if err != nil {
		writeChatError(c, err)
		return
	}

	httpx.OK(c, resp)
}
