package event

import (
	"net/http"
	"strconv"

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
		events.GET("/:id/participants", h.listParticipants)
		events.GET("/:id/meetups/me", h.getMyMeetup)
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
// @Router /events [post]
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
// @Description Returns events filtered by sport, kind, location, time range, and host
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
// @Param host_id query string false "Filter by host user id"
// @Param mine query boolean false "Shorthand for host_id=<caller>"
// @Param limit query integer false "Number of results (default 20, max 50)"
// @Param offset query integer false "Pagination offset"
// @Success 200 {object} object "{"data": []EventResponse, "meta": {"limit": int, "offset": int}}"
// @Router /events [get]
func (h *Handler) listEvents(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	viewerID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	params := ListEventsParams{
		Sport: c.Query("sport"),
		Kind:  c.Query("kind"),
		From:  c.Query("from"),
		To:    c.Query("to"),
	}

	if latStr := c.Query("lat"); latStr != "" {
		if v, err := strconv.ParseFloat(latStr, 64); err == nil {
			params.Lat = &v
		}
	}
	if lngStr := c.Query("lng"); lngStr != "" {
		if v, err := strconv.ParseFloat(lngStr, 64); err == nil {
			params.Lng = &v
		}
	}
	if radiusStr := c.Query("radius_km"); radiusStr != "" {
		if v, err := strconv.ParseFloat(radiusStr, 64); err == nil {
			params.RadiusKm = v
		}
	}

	if c.Query("mine") == "true" {
		params.HostID = &viewerID
	} else if hostIDStr := c.Query("host_id"); hostIDStr != "" {
		if hostID, err := uuid.Parse(hostIDStr); err == nil {
			params.HostID = &hostID
		}
	}

	params.Limit = 20
	if limitStr := c.Query("limit"); limitStr != "" {
		if v, err := strconv.Atoi(limitStr); err == nil && v > 0 {
			params.Limit = v
		}
	}
	if params.Limit > 50 {
		params.Limit = 50
	}
	if offsetStr := c.Query("offset"); offsetStr != "" {
		if v, err := strconv.Atoi(offsetStr); err == nil && v > 0 {
			params.Offset = v
		}
	}

	events, err := h.svc.ListEvents(c.Request.Context(), viewerID, params)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": events, "meta": gin.H{"limit": params.Limit, "offset": params.Offset}})
}

// getEvent returns a single event.
//
// @Summary Get event
// @Description Returns a single event by ID
// @Tags events
// @Produce json
// @Security BearerAuth
// @Param id path string true "Event ID"
// @Param lat query number false "Viewer latitude, for distance_km"
// @Param lng query number false "Viewer longitude, for distance_km"
// @Success 200 {object} EventResponse
// @Failure 404 {object} httpx.AppError
// @Router /events/{id} [get]
func (h *Handler) getEvent(c *gin.Context) {
	eventIDStr := c.Param("id")
	eventID, err := uuid.Parse(eventIDStr)
	if err != nil {
		httpx.BadRequest(c, "invalid event id", nil)
		return
	}

	var lat, lng *float64
	if latStr := c.Query("lat"); latStr != "" {
		if v, err := strconv.ParseFloat(latStr, 64); err == nil {
			lat = &v
		}
	}
	if lngStr := c.Query("lng"); lngStr != "" {
		if v, err := strconv.ParseFloat(lngStr, 64); err == nil {
			lng = &v
		}
	}

	event, err := h.svc.GetEvent(c.Request.Context(), eventID, lat, lng)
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
// @Router /events/{id}/join [post]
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
// @Router /events/{id}/participants/{user_id}/accept [post]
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
// @Router /events/{id}/participants/{user_id}/decline [post]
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
// @Router /events/{id} [delete]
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
// @Success 201 {object} MeetupResponse
// @Failure 403 {object} httpx.AppError
// @Router /events/{id}/meetups [post]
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
	httpx.Created(c, toMeetupResponse(meetup))
}

// CreateMeetupRequest is the payload for creating a meetup.
type CreateMeetupRequest struct {
	AttendeeID uuid.UUID `json:"attendee_id" validate:"required"`
}

// listParticipants returns an event's participants.
//
// @Summary List event participants
// @Description Host sees all statuses; non-host sees only accepted. Empty array, never 404.
// @Tags events
// @Produce json
// @Security BearerAuth
// @Param id path string true "Event ID"
// @Success 200 {object} object "{"data": []ParticipantResponse}"
// @Failure 404 {object} httpx.AppError
// @Router /events/{id}/participants [get]
func (h *Handler) listParticipants(c *gin.Context) {
	viewerIDStr, _ := c.Get("userID")
	viewerID, err := uuid.Parse(viewerIDStr.(string))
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

	participants, err := h.svc.ListParticipants(c.Request.Context(), eventID, viewerID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, participants)
}

// getMyMeetup returns the caller's own meetup for an event.
//
// @Summary Get my meetup for an event
// @Description Attendee-scoped: returns the caller's meetup, or 404 meetup_not_found.
// @Tags events
// @Produce json
// @Security BearerAuth
// @Param id path string true "Event ID"
// @Success 200 {object} MeetupResponse
// @Failure 404 {object} httpx.AppError
// @Router /events/{id}/meetups/me [get]
func (h *Handler) getMyMeetup(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	attendeeID, err := uuid.Parse(userIDStr.(string))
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

	meetup, err := h.svc.GetMyMeetup(c.Request.Context(), eventID, attendeeID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, meetup)
}
