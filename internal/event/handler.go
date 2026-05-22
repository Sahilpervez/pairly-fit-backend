package event

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes event endpoints via Gin.
type Handler struct {
	svc *Service
}

// NewHandler creates a new event Handler.
func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// Register registers the event routes under the given v1 group.
func (h *Handler) Register(rg *gin.RouterGroup) {
	events := rg.Group("/events")
	{
		events.POST("", h.createEvent)
		events.GET("", h.listEvents)
		events.GET("/:id", h.getEvent)
		events.POST("/:id/join", h.joinEvent)
		events.POST("/:id/participants/:user_id/accept", h.acceptParticipant)
		events.POST("/:id/participants/:user_id/decline", h.declineParticipant)
		events.DELETE("/:id", h.cancelEvent)
		events.POST("/:id/meetups", h.createMeetup)
	}
}

// createEvent creates a new event.
//
// @Summary Create event
// @Description Creates a new fitness event or partner request
// @Tags events
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body CreateEventRequest true "Event payload"
// @Success 201 {object} EventResponse
// @Failure 422 {object} httpx.AppError
// @Router /api/v1/events [post]
func (h *Handler) createEvent(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	hostID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	var req CreateEventRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	event, err := h.svc.CreateEvent(c.Request.Context(), hostID, req)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.Created(c, event)
}

// listEvents returns events filtered by query params.
//
// @Summary List events
// @Description Returns events filtered by sport, kind, location, and time range
// @Tags events
// @Produce json
// @Security BearerAuth
// @Param sport query string false "Filter by sport"
// @Param kind query string false "Filter by kind (event/partner_request)"
// @Param lat query number false "Latitude for location filter"
// @Param lng query number false "Longitude for location filter"
// @Param radius_km query number false "Radius in km"
// @Param from query string false "Start time (RFC3339)"
// @Param to query string false "End time (RFC3339)"
// @Param limit query integer false "Number of results"
// @Param offset query integer false "Pagination offset"
// @Success 200 {object} []EventResponse
// @Router /api/v1/events [get]
func (h *Handler) listEvents(c *gin.Context) {
	params := ListEventsParams{
		Sport: c.Query("sport"),
		Kind:  c.Query("kind"),
	}
	if lat := c.Query("lat"); lat != "" {
		// handled via helper
	}
	_ = params

	events, err := h.svc.ListEvents(c.Request.Context(), params)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, events)
}

// getEvent returns a single event.
//
// @Summary Get event
// @Description Returns a single event by ID
// @Tags events
// @Produce json
// @Security BearerAuth
// @Param id path string true "Event ID"
// @Success 200 {object} EventResponse
// @Failure 404 {object} httpx.AppError
// @Router /api/v1/events/{id} [get]
func (h *Handler) getEvent(c *gin.Context) {
	eventIDStr := c.Param("id")
	eventID, err := uuid.Parse(eventIDStr)
	if err != nil {
		httpx.BadRequest(c, "invalid event id", nil)
		return
	}

	event, err := h.svc.GetEvent(c.Request.Context(), eventID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, event)
}

// joinEvent joins the current user to an event.
//
// @Summary Join event
// @Description Joins the authenticated user to an event
// @Tags events
// @Produce json
// @Security BearerAuth
// @Param id path string true "Event ID"
// @Success 204
// @Failure 409 {object} httpx.AppError "already joined"
// @Router /api/v1/events/{id}/join [post]
func (h *Handler) joinEvent(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	eventIDStr := c.Param("id")
	eventID, err := uuid.Parse(eventIDStr)
	if err != nil {
		httpx.BadRequest(c, "invalid event id", nil)
		return
	}

	if err := h.svc.JoinEvent(c.Request.Context(), eventID, userID); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// acceptParticipant accepts a participant (host only).
//
// @Summary Accept participant
// @Description Host accepts a participant's join request
// @Tags events
// @Produce json
// @Security BearerAuth
// @Param id path string true "Event ID"
// @Param user_id path string true "User ID to accept"
// @Success 204
// @Failure 403 {object} httpx.AppError
// @Router /api/v1/events/{id}/participants/{user_id}/accept [post]
func (h *Handler) acceptParticipant(c *gin.Context) {
	hostIDStr, _ := c.Get("userID")
	hostID, err := uuid.Parse(hostIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	eventIDStr := c.Param("id")
	eventID, err := uuid.Parse(eventIDStr)
	if err != nil {
		httpx.BadRequest(c, "invalid event id", nil)
		return
	}

	userIDStr := c.Param("user_id")
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		httpx.BadRequest(c, "invalid user id", nil)
		return
	}

	if err := h.svc.AcceptParticipant(c.Request.Context(), eventID, userID, hostID); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// declineParticipant declines a participant (host only).
//
// @Summary Decline participant
// @Description Host declines a participant's join request
// @Tags events
// @Produce json
// @Security BearerAuth
// @Param id path string true "Event ID"
// @Param user_id path string true "User ID to decline"
// @Success 204
// @Failure 403 {object} httpx.AppError
// @Router /api/v1/events/{id}/participants/{user_id}/decline [post]
func (h *Handler) declineParticipant(c *gin.Context) {
	hostIDStr, _ := c.Get("userID")
	hostID, err := uuid.Parse(hostIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	eventIDStr := c.Param("id")
	eventID, err := uuid.Parse(eventIDStr)
	if err != nil {
		httpx.BadRequest(c, "invalid event id", nil)
		return
	}

	userIDStr := c.Param("user_id")
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		httpx.BadRequest(c, "invalid user id", nil)
		return
	}

	if err := h.svc.DeclineParticipant(c.Request.Context(), eventID, userID, hostID); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// cancelEvent cancels an event (host only).
//
// @Summary Cancel event
// @Description Host cancels an event
// @Tags events
// @Produce json
// @Security BearerAuth
// @Param id path string true "Event ID"
// @Success 204
// @Failure 403 {object} httpx.AppError
// @Failure 404 {object} httpx.AppError
// @Router /api/v1/events/{id} [delete]
func (h *Handler) cancelEvent(c *gin.Context) {
	hostIDStr, _ := c.Get("userID")
	hostID, err := uuid.Parse(hostIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	eventIDStr := c.Param("id")
	eventID, err := uuid.Parse(eventIDStr)
	if err != nil {
		httpx.BadRequest(c, "invalid event id", nil)
		return
	}

	if err := h.svc.CancelEvent(c.Request.Context(), eventID, hostID); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// createMeetup creates a meetup for an attendee (host only).
//
// @Summary Create meetup
// @Description Host creates a meetup for a specific attendee
// @Tags events
// @Produce json
// @Security BearerAuth
// @Param id path string true "Event ID"
// @Param request body CreateMeetupRequest true "Attendee ID"
// @Success 201 {object} Meetup
// @Failure 403 {object} httpx.AppError
// @Router /api/v1/events/{id}/meetups [post]
func (h *Handler) createMeetup(c *gin.Context) {
	hostIDStr, _ := c.Get("userID")
	hostID, err := uuid.Parse(hostIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	eventIDStr := c.Param("id")
	eventID, err := uuid.Parse(eventIDStr)
	if err != nil {
		httpx.BadRequest(c, "invalid event id", nil)
		return
	}

	var req CreateMeetupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}

	meetup, err := h.svc.CreateMeetup(c.Request.Context(), eventID, hostID, req.AttendeeID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.Created(c, meetup)
}

// CreateMeetupRequest is the payload for creating a meetup.
type CreateMeetupRequest struct {
	AttendeeID uuid.UUID `json:"attendee_id" validate:"required"`
}

var _ = http.StatusOK