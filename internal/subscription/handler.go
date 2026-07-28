package subscription

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes subscription endpoints via Gin.
type Handler struct {
	svc                  *Service
	webhookSecret        string // SUBSCRIPTION_WEBHOOK_SECRET; empty ⇒ webhook route always 503s
	revenueCatAuthHeader string // REVENUECAT_AUTH_HEADER; empty ⇒ RevenueCat route always 503s
}

// NewHandler creates a new subscription Handler.
// webhookSecret: cfg.Subscription.WebhookSecret. Empty disables the webhook
// (503 on every call) rather than failing construction — see A1 fail-closed
// semantics in docs/phase9-design.md §9.A/A1.
func NewHandler(svc *Service, webhookSecret, revenueCatAuthHeader string) *Handler {
	return &Handler{svc: svc, webhookSecret: webhookSecret, revenueCatAuthHeader: revenueCatAuthHeader}
}

// RegisterPublic mounts the webhook routes on the public (no-JWT) group.
func (h *Handler) RegisterPublic(public *gin.RouterGroup) {
	public.POST("/subscriptions/webhook", h.webhook)
	public.POST("/subscriptions/webhook/revenuecat", h.revenuecatWebhook)
}

// Register mounts the authed subscription routes.
func (h *Handler) Register(authed *gin.RouterGroup) {
	authed.GET("/subscriptions/me", h.getMine)
	authed.POST("/subscriptions/checkout", h.checkout)
	authed.GET("/subscriptions/quota/today", h.quotaToday)
}

func (h *Handler) getUserID(c *gin.Context) (uuid.UUID, error) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		return uuid.Nil, httpx.ErrUnauthorized
	}
	return userID, nil
}

// verifyWebhookSignature computes HMAC-SHA256(body, secret), hex-encodes, and
// compares with the provided header value in constant time. Identical
// convention to notification.verifyWebhookSignature (X-Pairly-Signature) —
// duplicated, not imported, per rule #1 (no internal/<domain> → internal/<domain>).
func verifyWebhookSignature(secret string, body []byte, header string) bool {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(expected), []byte(header)) == 1
}

// writeSubError translates subscription domain sentinels to the appropriate httpx errors.
func writeSubError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrInvalidSignature):
		httpx.WriteError(c, httpx.ErrBadRequest) // 400 — unauthenticated webhook, 401 would mislead
	case errors.Is(err, ErrNotFound):
		httpx.WriteError(c, httpx.ErrNotFound)
	default:
		httpx.WriteError(c, err) // default → 500 (incl. FK-on-unknown-user)
	}
}

// getMine handles GET /subscriptions/me.
//
//	@Summary		Get my subscription
//	@Description	Returns the authenticated user's current subscription tier and status. Returns synthesized free tier when no subscription row exists (never 404).
//	@Tags			subscription
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	SubscriptionResponse
//	@Failure		401	{object}	httpx.AppError
//	@Failure		500	{object}	httpx.AppError
//	@Router			/subscriptions/me [get]
func (h *Handler) getMine(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	resp, err := h.svc.GetMine(c.Request.Context(), userID)
	if err != nil {
		writeSubError(c, err)
		return
	}

	httpx.OK(c, resp)
}

// checkout handles POST /subscriptions/checkout.
//
//	@Summary		Create checkout session
//	@Description	Returns a mock checkout session URL. Tier does not change until a webhook arrives (Stripe-like semantics). Rejects "free" tier.
//	@Tags			subscription
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		CheckoutRequest		true	"Checkout request"
//	@Success		201		{object}	CheckoutResponse
//	@Failure		400		{object}	httpx.AppError
//	@Failure		401		{object}	httpx.AppError
//	@Failure		422		{object}	httpx.AppError
//	@Router			/subscriptions/checkout [post]
func (h *Handler) checkout(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	var req CheckoutRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	resp, err := h.svc.Checkout(c.Request.Context(), userID, req)
	if err != nil {
		writeSubError(c, err)
		return
	}

	httpx.Created(c, resp)
}

// quotaToday handles GET /subscriptions/quota/today.
//
//	@Summary		Get today's quota
//	@Description	Returns the authenticated user's swipe/superlike usage and limits for today. Premium users get -1 (unlimited) limits. Reflects real-swipe increments from the discovery service.
//	@Tags			subscription
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	QuotaTodayResponse
//	@Failure		401	{object}	httpx.AppError
//	@Failure		500	{object}	httpx.AppError
//	@Router			/subscriptions/quota/today [get]
func (h *Handler) quotaToday(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	resp, err := h.svc.QuotaToday(c.Request.Context(), userID)
	if err != nil {
		writeSubError(c, err)
		return
	}

	httpx.OK(c, resp)
}

// webhook handles POST /subscriptions/webhook (public — no RequireAuth).
//
//	@Summary		Subscription webhook
//	@Description	Receives subscription lifecycle events from the payment provider. Verifies
//	@Description	HMAC-SHA256(raw_body, secret) against the X-Pairly-Signature header, then
//	@Description	convergently upserts the subscription row. Returns 200 on every successful
//	@Description	apply including replays (idempotent, no 409). Unconfigured secret → 503.
//	@Description	Missing/malformed signature or MAC mismatch → 400 (not 401 — the caller is
//	@Description	unauthenticated by design; 401 would invite a credential retry).
//	@Tags			subscription
//	@Accept			json
//	@Produce		json
//	@Param			X-Pairly-Signature	header	string				true	"hex(HMAC-SHA256(body, secret))"
//	@Param			body				body	WebhookRequest		true	"Webhook payload"
//	@Success		200					{object}	WebhookResponse
//	@Failure		400					{object}	httpx.AppError
//	@Failure		422					{object}	httpx.AppError
//	@Failure		503					{object}	httpx.AppError
//	@Router			/subscriptions/webhook [post]
func (h *Handler) webhook(c *gin.Context) {
	const maxBodyBytes = 64 * 1024 // DoS cap, matches notification's webhook

	// Fail-closed: an unconfigured secret must never validate a request and
	// must never mutate. See GAPS #1 / docs/phase9-design.md §9.A/A1 — this is
	// the entire point of the batch. Do not relax this to "allow when empty."
	if h.webhookSecret == "" {
		httpx.ServiceUnavailable(c, "subscription webhook is not configured")
		return
	}

	body, err := io.ReadAll(io.LimitReader(c.Request.Body, maxBodyBytes))
	if err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}

	sigHeader := c.GetHeader("X-Pairly-Signature")
	if sigHeader == "" || !verifyWebhookSignature(h.webhookSecret, body, sigHeader) {
		// 400, not 401 — see doc comment above and the design's stated rationale.
		writeSubError(c, ErrInvalidSignature)
		return
	}

	var req WebhookRequest
	if err := json.Unmarshal(body, &req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	resp, err := h.svc.HandleWebhook(c.Request.Context(), req)
	if err != nil {
		writeSubError(c, err)
		return
	}

	httpx.OK(c, resp)
}

// revenuecatWebhook handles POST /subscriptions/webhook/revenuecat (public —
// no RequireAuth, not rate-limited).
//
//	@Summary		RevenueCat webhook
//	@Description	Receives RevenueCat subscription lifecycle events. Auth is a constant-time
//	@Description	compare of the Authorization header against REVENUECAT_AUTH_HEADER (RevenueCat
//	@Description	does not sign bodies). event.app_user_id is our backend user UUID. Unrecognized
//	@Description	event types and unmapped product_ids respond 200 (never retry-provoking).
//	@Description	Unconfigured header → 503.
//	@Tags			subscription
//	@Accept			json
//	@Produce		json
//	@Param			Authorization	header	string					true	"Static shared secret configured in the RevenueCat dashboard"
//	@Param			body			body	RevenueCatWebhookBody	true	"RevenueCat event envelope"
//	@Success		200				{object}	map[string]string
//	@Failure		400				{object}	httpx.AppError
//	@Failure		401				{object}	httpx.AppError
//	@Failure		503				{object}	httpx.AppError
//	@Router			/subscriptions/webhook/revenuecat [post]
func (h *Handler) revenuecatWebhook(c *gin.Context) {
	const maxBodyBytes = 64 * 1024 // DoS cap, matches the sibling webhook

	// Fail-closed: an unconfigured header must never validate a request and
	// must never mutate. Same discipline as A1 — see GAPS #1.
	if h.revenueCatAuthHeader == "" {
		httpx.ServiceUnavailable(c, "revenuecat webhook is not configured")
		return
	}

	auth := c.GetHeader("Authorization")
	if auth == "" || subtle.ConstantTimeCompare([]byte(auth), []byte(h.revenueCatAuthHeader)) != 1 {
		httpx.Unauthorized(c, "invalid authorization")
		return
	}

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBodyBytes)
	var body RevenueCatWebhookBody
	if err := c.ShouldBindJSON(&body); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}

	userID, err := uuid.Parse(body.Event.AppUserID)
	if err != nil {
		// 400, not 500 — an unparseable app_user_id will never succeed on retry.
		httpx.BadRequest(c, "invalid app_user_id", nil)
		return
	}

	ignored, err := h.svc.HandleRevenueCatWebhook(c.Request.Context(), userID,
		body.Event.Type, body.Event.ProductID, body.Event.ID, body.Event.ExpirationAtMs)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	if ignored {
		httpx.OK(c, gin.H{"status": "ignored"})
		return
	}
	httpx.OK(c, gin.H{"status": "applied"})
}
