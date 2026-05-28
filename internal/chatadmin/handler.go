package chatadmin

import (
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes the chatadmin presign endpoint via Gin.
type Handler struct {
	svc *Service
}

// NewHandler creates a chatadmin Handler.
func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// writeChatAdminError translates chatadmin domain sentinels to httpx errors.
// Sentinel-translation pattern: mirrors auth.writeAuthError from internal/auth/handler.go.
func writeChatAdminError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrForbidden):
		httpx.WriteError(c, httpx.ErrForbidden)
	case errors.Is(err, ErrInvalidContentType):
		httpx.WriteError(c, httpx.ErrValidation)
	default:
		httpx.WriteError(c, err)
	}
}

// Register mounts the presign route on the authed group.
// Route: POST /conversations/:id/attachments/presign
func (h *Handler) Register(rg *gin.RouterGroup) {
	rg.POST("/conversations/:id/attachments/presign", h.presignAttachmentUpload)
}

// getUserID extracts the userID set by the auth middleware.
func (h *Handler) getUserID(c *gin.Context) (uuid.UUID, error) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		return uuid.Nil, httpx.ErrUnauthorized
	}
	return userID, nil
}

// presignAttachmentUpload handles POST /conversations/:id/attachments/presign.
//
//	@Summary		Presign attachment upload URL
//	@Description	Returns a presigned URL for uploading an image attachment to Supabase Storage.
//	@Description	Mobile PUTs bytes directly to upload_url; the returned message_id is used as
//	@Description	the messages row id when mobile POSTs to Supabase PostgREST.
//	@Tags			chat
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string							true	"Conversation ID (UUID)"
//	@Param			body	body		PresignAttachmentUploadRequest	true	"Presign request"
//	@Success		200		{object}	PresignAttachmentUploadResponse
//	@Failure		400		{object}	httpx.AppError
//	@Failure		401		{object}	httpx.AppError
//	@Failure		403		{object}	httpx.AppError
//	@Failure		422		{object}	httpx.AppError
//	@Failure		500		{object}	httpx.AppError
//	@Router			/conversations/{id}/attachments/presign [post]
func (h *Handler) presignAttachmentUpload(c *gin.Context) {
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

	var req PresignAttachmentUploadRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	resp, err := h.svc.PresignAttachmentUpload(c.Request.Context(), userID, convID, req.ContentType)
	if err != nil {
		writeChatAdminError(c, err)
		return
	}

	httpx.OK(c, resp)
}
