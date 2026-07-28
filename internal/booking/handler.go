package booking

import (
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes booking endpoints via Gin.
type Handler struct{ svc *Service }

// NewHandler creates a new booking Handler.
func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// Register mounts the authed booking routes.
func (h *Handler) Register(authed *gin.RouterGroup) {
	authed.POST("/bookings", h.create)
	authed.GET("/bookings/me", h.listMine)
	authed.GET("/bookings/incoming", h.listIncoming)
	authed.POST("/bookings/:id/confirm", h.confirm)
	authed.POST("/bookings/:id/cancel", h.cancel)
	authed.POST("/bookings/:id/complete", h.complete)
	authed.POST("/bookings/:id/feedback", h.createFeedback)
	authed.GET("/bookings/:id/meeting-link", h.meetingLink)
}

func (h *Handler) getUserID(c *gin.Context) (uuid.UUID, error) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		return uuid.Nil, httpx.ErrUnauthorized
	}
	return userID, nil
}

// writeBookingErr translates booking domain sentinels to the appropriate httpx errors.
func writeBookingErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrBookingNotFound):
		httpx.WriteError(c, httpx.ErrNotFound) // 404 (also hides existence for non-participants)
	case errors.Is(err, ErrForbidden):
		httpx.WriteError(c, httpx.ErrForbidden) // 403
	case errors.Is(err, ErrInvalidTransition):
		httpx.WriteError(c, httpx.ErrConflict) // 409
	case errors.Is(err, ErrPlanNotFound):
		httpx.WriteError(c, httpx.ErrNotFound) // 404
	case errors.Is(err, ErrInvalidProvider):
		httpx.WriteError(c, httpx.ErrBadRequest) // 400
	case errors.Is(err, ErrNotOnlineKind):
		httpx.WriteError(c, httpx.ErrBadRequest) // 400
	case errors.Is(err, ErrNotClient):
		httpx.WriteError(c, httpx.ErrForbidden) // 403
	case errors.Is(err, ErrAlreadyRated):
		httpx.WriteError(c, httpx.ErrConflict) // 409
	case errors.Is(err, ErrInvalidScheduledAt):
		httpx.ValidationError(c, "scheduled_at must be RFC3339") // 422
	default:
		httpx.WriteError(c, err) // 500
	}
}

// create handles POST /bookings.
//
//	@Summary		Create a booking
//	@Description	Creates a new coach session or diet plan booking. For diet_plan kind, provider is server-derived from the plan; client-supplied provider_id is ignored.
//	@Tags			booking
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		CreateBookingRequest	true	"Create booking request"
//	@Success		201		{object}	BookingResponse
//	@Failure		400		{object}	httpx.AppError
//	@Failure		401		{object}	httpx.AppError
//	@Failure		404		{object}	httpx.AppError
//	@Failure		422		{object}	httpx.AppError
//	@Router			/bookings [post]
func (h *Handler) create(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	var req CreateBookingRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	resp, err := h.svc.CreateBooking(c.Request.Context(), userID, req)
	if err != nil {
		writeBookingErr(c, err)
		return
	}

	httpx.Created(c, resp)
}

// listMine handles GET /bookings/me.
//
//	@Summary		List my bookings
//	@Description	Returns all bookings where the authenticated user is the client, newest first.
//	@Tags			booking
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{array}		BookingResponse
//	@Failure		401	{object}	httpx.AppError
//	@Failure		500	{object}	httpx.AppError
//	@Router			/bookings/me [get]
func (h *Handler) listMine(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	resp, err := h.svc.ListMine(c.Request.Context(), userID)
	if err != nil {
		writeBookingErr(c, err)
		return
	}

	httpx.OK(c, resp)
}

// listIncoming handles GET /bookings/incoming.
//
//	@Summary		List incoming bookings
//	@Description	Returns all bookings where the authenticated user is the provider, newest first.
//	@Tags			booking
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{array}		BookingResponse
//	@Failure		401	{object}	httpx.AppError
//	@Failure		500	{object}	httpx.AppError
//	@Router			/bookings/incoming [get]
func (h *Handler) listIncoming(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	resp, err := h.svc.ListIncoming(c.Request.Context(), userID)
	if err != nil {
		writeBookingErr(c, err)
		return
	}

	httpx.OK(c, resp)
}

// confirm handles POST /bookings/:id/confirm.
//
//	@Summary		Confirm a booking
//	@Description	Transitions a booking from pending to confirmed. Provider only.
//	@Tags			booking
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"Booking ID (UUID)"
//	@Success		200	{object}	BookingResponse
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		403	{object}	httpx.AppError
//	@Failure		404	{object}	httpx.AppError
//	@Failure		409	{object}	httpx.AppError
//	@Router			/bookings/{id}/confirm [post]
func (h *Handler) confirm(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.WriteError(c, httpx.ErrBadRequest)
		return
	}

	resp, err := h.svc.Confirm(c.Request.Context(), userID, id)
	if err != nil {
		writeBookingErr(c, err)
		return
	}

	httpx.OK(c, resp)
}

// cancel handles POST /bookings/:id/cancel.
//
//	@Summary		Cancel a booking
//	@Description	Transitions a booking from pending or confirmed to cancelled. Either participant may cancel.
//	@Tags			booking
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"Booking ID (UUID)"
//	@Success		200	{object}	BookingResponse
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		404	{object}	httpx.AppError
//	@Failure		409	{object}	httpx.AppError
//	@Router			/bookings/{id}/cancel [post]
func (h *Handler) cancel(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.WriteError(c, httpx.ErrBadRequest)
		return
	}

	resp, err := h.svc.Cancel(c.Request.Context(), userID, id)
	if err != nil {
		writeBookingErr(c, err)
		return
	}

	httpx.OK(c, resp)
}

// complete handles POST /bookings/:id/complete.
//
//	@Summary		Complete a booking
//	@Description	Transitions a booking from confirmed to completed. Provider only.
//	@Tags			booking
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"Booking ID (UUID)"
//	@Success		200	{object}	BookingResponse
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		403	{object}	httpx.AppError
//	@Failure		404	{object}	httpx.AppError
//	@Failure		409	{object}	httpx.AppError
//	@Router			/bookings/{id}/complete [post]
func (h *Handler) complete(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.WriteError(c, httpx.ErrBadRequest)
		return
	}

	resp, err := h.svc.Complete(c.Request.Context(), userID, id)
	if err != nil {
		writeBookingErr(c, err)
		return
	}

	httpx.OK(c, resp)
}

// createFeedback handles POST /bookings/:id/feedback.
//
//	@Summary		Leave feedback for a completed booking
//	@Description	Client-only, one per booking, booking must be completed. Rating 1–5.
//	@Tags			booking
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string					true	"Booking ID (UUID)"
//	@Param			body	body		CreateFeedbackRequest	true	"Feedback"
//	@Success		201		{object}	FeedbackResponse
//	@Failure		400		{object}	httpx.AppError
//	@Failure		401		{object}	httpx.AppError
//	@Failure		403		{object}	httpx.AppError
//	@Failure		404		{object}	httpx.AppError
//	@Failure		409		{object}	httpx.AppError
//	@Failure		422		{object}	httpx.AppError
//	@Router			/bookings/{id}/feedback [post]
func (h *Handler) createFeedback(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.WriteError(c, httpx.ErrBadRequest)
		return
	}
	var req CreateFeedbackRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error()) // 422 for rating out of 1–5
		return
	}
	resp, err := h.svc.CreateFeedback(c.Request.Context(), userID, id, req)
	if err != nil {
		writeBookingErr(c, err)
		return
	}
	httpx.Created(c, resp)
}

// meetingLink handles GET /bookings/:id/meeting-link.
//
//	@Summary		Get meeting link
//	@Description	Returns the Jitsi meeting URL for an online coach session. Non-online bookings → 400.
//	@Tags			booking
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"Booking ID (UUID)"
//	@Success		200	{object}	MeetingLinkResponse
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		404	{object}	httpx.AppError
//	@Router			/bookings/{id}/meeting-link [get]
func (h *Handler) meetingLink(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.WriteError(c, httpx.ErrBadRequest)
		return
	}

	resp, err := h.svc.MeetingLink(c.Request.Context(), userID, id)
	if err != nil {
		writeBookingErr(c, err)
		return
	}

	httpx.OK(c, resp)
}
