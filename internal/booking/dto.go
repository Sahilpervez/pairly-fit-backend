package booking

import "time"

// CreateBookingRequest is the request body for POST /bookings.
type CreateBookingRequest struct {
	Kind            string  `json:"kind" binding:"required,oneof=coach_session_online coach_session_offline diet_plan"`
	ProviderID      string  `json:"provider_id" binding:"omitempty,uuid"`  // ignored for diet_plan (server-derived)
	DietPlanID      string  `json:"diet_plan_id" binding:"omitempty,uuid"` // required for diet_plan
	ScheduledAt     *string `json:"scheduled_at"`                           // RFC3339, trusted as supplied
	DurationMinutes *int    `json:"duration_minutes"`
	LocationAddress string  `json:"location_address"`
	PriceCents      *int    `json:"price_cents"` // optional; diet_plan defaults from plan
}

// BookingResponse is the response shape for booking endpoints.
type BookingResponse struct {
	ID              string  `json:"id"`
	ClientID        string  `json:"client_id"`
	ProviderID      string  `json:"provider_id"`
	Kind            string  `json:"kind"`
	Status          string  `json:"status"`
	DietPlanID      *string `json:"diet_plan_id,omitempty"`
	ConversationID  *string `json:"conversation_id,omitempty"` // set after Confirm; absent otherwise
	ScheduledAt     *string `json:"scheduled_at,omitempty"`
	DurationMinutes *int    `json:"duration_minutes,omitempty"`
	LocationAddress *string `json:"location_address,omitempty"`
	MeetingURL      *string `json:"meeting_url,omitempty"`
	PriceCents      int     `json:"price_cents"`
	Currency        string  `json:"currency"`
	CreatedAt       string  `json:"created_at"`
}

// MeetingLinkResponse is the response shape for GET /bookings/:id/meeting-link.
type MeetingLinkResponse struct {
	URL string `json:"url"`
}

// CreateFeedbackRequest is the body for POST /bookings/:id/feedback.
type CreateFeedbackRequest struct {
	Rating  int    `json:"rating" validate:"required,min=1,max=5"`
	Comment string `json:"comment" validate:"max=500"`
}

// FeedbackResponse is the 201 body after creating feedback.
type FeedbackResponse struct {
	BookingID string  `json:"booking_id"`
	Rating    int     `json:"rating"`
	Comment   *string `json:"comment,omitempty"`
	CreatedAt string  `json:"created_at"`
}

// toFeedbackResponse converts a SessionFeedback model to a FeedbackResponse.
func toFeedbackResponse(f *SessionFeedback) FeedbackResponse {
	return FeedbackResponse{
		BookingID: f.BookingID.String(),
		Rating:    int(f.Rating),
		Comment:   f.Comment,
		CreatedAt: f.CreatedAt.Format(time.RFC3339),
	}
}

// toResponse converts a Booking model to a BookingResponse.
func toResponse(b *Booking) BookingResponse {
	resp := BookingResponse{
		ID:         b.ID.String(),
		ClientID:   b.ClientID.String(),
		ProviderID: b.ProviderID.String(),
		Kind:       b.Kind,
		Status:     b.Status,
		PriceCents: b.PriceCents,
		Currency:   b.Currency,
		CreatedAt:  b.CreatedAt.Format(time.RFC3339),
	}

	if b.DietPlanID != nil {
		s := b.DietPlanID.String()
		resp.DietPlanID = &s
	}

	if b.ConversationID != nil {
		s := b.ConversationID.String()
		resp.ConversationID = &s
	}

	if b.ScheduledAt != nil {
		s := b.ScheduledAt.Format(time.RFC3339)
		resp.ScheduledAt = &s
	}

	resp.DurationMinutes = b.DurationMinutes

	if b.LocationAddress != nil {
		resp.LocationAddress = b.LocationAddress
	}

	resp.MeetingURL = b.MeetingURL

	return resp
}
