package notification

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes notification endpoints via Gin.
type Handler struct {
	svc           *Service
	webhookSecret []byte // HMAC key for Supabase webhook validation
}

// NewHandler creates a new notification Handler.
// webhookSecret: raw bytes of SUPABASE_WEBHOOK_SECRET; required for webhook route.
// Pass nil (or empty) to disable the webhook handler (test mode without webhook).
func NewHandler(svc *Service, webhookSecret []byte) *Handler {
	return &Handler{svc: svc, webhookSecret: webhookSecret}
}

// RegisterWebhook mounts the Supabase webhook receiver on an un-throttled group.
// Must NOT be called with the same group as Register (which is authed + rate-limited).
// Supabase pg_net retries on non-2xx — a 429 from rate-limiting would be treated
// as a failure and silently drop the push in v1 (no webhook_outbox retry queue).
func (h *Handler) RegisterWebhook(webhookPublic *gin.RouterGroup) {
	webhookPublic.POST("/internal/webhooks/supabase/new-message", h.supabaseNewMessageWebhook)
}

// supabaseNewMessageWebhook handles POST /internal/webhooks/supabase/new-message.
//
// Validation order:
//  1. Read body bytes (single read; cap 64KB to prevent DoS).
//  2. X-Pairly-Signature header: missing → 401.
//  3. HMAC-SHA256(body, secret) constant-time compare → mismatch → 401.
//  4. X-Pairly-Event header: missing/wrong → 400.
//  5. JSON unmarshal payload → malformed → 400.
//  6. Call svc.HandleNewMessageWebhook → error → 500.
//  7. Success (including idempotent replay) → 200.
//
// Note: no swagger annotation — this endpoint is not part of the public API contract.
func (h *Handler) supabaseNewMessageWebhook(c *gin.Context) {
	const maxBodyBytes = 64 * 1024 // 64KB DoS cap

	// Step 1: read body exactly once — HMAC must operate on the raw bytes.
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, maxBodyBytes))
	if err != nil {
		h.svc.log.Warn("webhook read body error", "error", err)
		c.Status(http.StatusBadRequest)
		return
	}

	// Step 2: signature header.
	sigHeader := c.GetHeader("X-Pairly-Signature")
	if sigHeader == "" {
		h.svc.log.Warn("webhook missing X-Pairly-Signature")
		httpx.Unauthorized(c, "missing signature")
		return
	}

	// Step 3: HMAC verification (constant-time).
	if !verifyWebhookSignature(h.webhookSecret, body, sigHeader) {
		h.svc.log.Warn("webhook HMAC mismatch",
			"remote_addr", c.Request.RemoteAddr,
		)
		httpx.Unauthorized(c, "invalid signature")
		return
	}

	// Step 4: event header.
	eventHeader := c.GetHeader("X-Pairly-Event")
	if eventHeader != "message.new" {
		h.svc.log.Warn("webhook unexpected event type", "event", eventHeader)
		httpx.BadRequest(c, "unexpected event type", nil)
		return
	}

	// Step 5: unmarshal payload.
	var payload SupabaseMessageWebhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		h.svc.log.Warn("webhook malformed JSON", "error", err)
		httpx.BadRequest(c, "malformed payload", nil)
		return
	}
	if payload.MessageID == uuid.Nil || payload.ConversationID == uuid.Nil {
		httpx.BadRequest(c, "missing required payload fields", nil)
		return
	}

	// Step 6: business logic.
	if err := h.svc.HandleNewMessageWebhook(c.Request.Context(), payload); err != nil {
		h.svc.log.Error("webhook handle error",
			"message_id", payload.MessageID,
			"error", err,
		)
		c.Status(http.StatusInternalServerError)
		return
	}

	// Step 7: always 200 on success (including idempotent replay).
	c.Status(http.StatusOK)
}

// verifyWebhookSignature computes HMAC-SHA256(body, secret), hex-encodes, and
// compares with the provided header value in constant time.
// Exported as a package-level function so it is directly unit-testable.
func verifyWebhookSignature(secret, body []byte, header string) bool {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(expected), []byte(header)) == 1
}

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
