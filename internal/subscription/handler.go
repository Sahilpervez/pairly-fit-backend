package subscription

import (
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes subscription endpoints via Gin.
type Handler struct{ svc *Service }

// NewHandler creates a new subscription Handler.
func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// RegisterPublic mounts the webhook on the public (no-JWT) group.
func (h *Handler) RegisterPublic(public *gin.RouterGroup) {
	public.POST("/subscriptions/webhook", h.webhook)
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
//	@Description	Receives subscription lifecycle events from the payment provider. Validates the shared-secret signature, then convergently upserts the subscription row. Returns 200 on every successful apply including replays (idempotent, no 409). Bad signature → 400.
//	@Tags			subscription
//	@Accept			json
//	@Produce		json
//	@Param			body	body		WebhookRequest		true	"Webhook payload"
//	@Success		200		{object}	WebhookResponse
//	@Failure		400		{object}	httpx.AppError
//	@Failure		422		{object}	httpx.AppError
//	@Failure		500		{object}	httpx.AppError
//	@Router			/subscriptions/webhook [post]
func (h *Handler) webhook(c *gin.Context) {
	var req WebhookRequest
	if err := c.ShouldBindJSON(&req); err != nil {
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
