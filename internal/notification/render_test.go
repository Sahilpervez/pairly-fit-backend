package notification

import (
	"testing"

	"github.com/pairly/fit-backend/internal/domain"
	"github.com/stretchr/testify/assert"
)

func TestRenderPush(t *testing.T) {
	cases := []struct {
		name      string
		kind      string
		payload   map[string]any
		wantTitle string
		wantBody  string
		wantData  map[string]string
	}{
		{
			name:      "match_with_name",
			kind:      string(domain.NotifMatch),
			payload:   map[string]any{"match_id": "m1", "other_user_id": "u1", "display_name": "Alex"},
			wantTitle: "It's a match!",
			wantBody:  "You and Alex matched",
			wantData:  map[string]string{"kind": "match", "match_id": "m1", "other_user_id": "u1"},
		},
		{
			name:      "match_name_free_fallback",
			kind:      string(domain.NotifMatch),
			payload:   map[string]any{"match_id": "m1", "other_user_id": "u1"},
			wantTitle: "It's a match!",
			wantBody:  "You have a new match",
			wantData:  map[string]string{"kind": "match", "match_id": "m1", "other_user_id": "u1"},
		},
		{
			name:      "booking_new_with_name",
			kind:      string(domain.NotifBookingNew),
			payload:   map[string]any{"booking_id": "b1", "client_id": "c1", "booking_kind": "coach_online", "display_name": "Sam"},
			wantTitle: "New booking request",
			wantBody:  "Sam requested a session",
			wantData:  map[string]string{"kind": "booking_new", "booking_id": "b1", "client_id": "c1", "booking_kind": "coach_online"},
		},
		{
			name:      "booking_new_name_free_fallback",
			kind:      string(domain.NotifBookingNew),
			payload:   map[string]any{"booking_id": "b1", "client_id": "c1", "booking_kind": "coach_online"},
			wantTitle: "New booking request",
			wantBody:  "Someone requested a session",
			wantData:  map[string]string{"kind": "booking_new", "booking_id": "b1", "client_id": "c1", "booking_kind": "coach_online"},
		},
		{
			name:      "booking_confirmed_with_name",
			kind:      string(domain.NotifBookingConfirmed),
			payload:   map[string]any{"booking_id": "b1", "booking_kind": "coach_online", "display_name": "Priya"},
			wantTitle: "Booking confirmed",
			wantBody:  "Priya accepted your session",
			wantData:  map[string]string{"kind": "booking_confirmed", "booking_id": "b1", "booking_kind": "coach_online"},
		},
		{
			name:      "booking_confirmed_name_free_fallback",
			kind:      string(domain.NotifBookingConfirmed),
			payload:   map[string]any{"booking_id": "b1", "booking_kind": "coach_online"},
			wantTitle: "Booking confirmed",
			wantBody:  "Your session was accepted",
			wantData:  map[string]string{"kind": "booking_confirmed", "booking_id": "b1", "booking_kind": "coach_online"},
		},
		{
			name:      "event_join_name_and_title",
			kind:      string(domain.NotifEventJoin),
			payload:   map[string]any{"event_id": "e1", "user_id": "u1", "display_name": "Kai", "event_title": "Sunday Run"},
			wantTitle: "New join request",
			wantBody:  "Kai wants to join Sunday Run",
			wantData:  map[string]string{"kind": "event_join", "event_id": "e1", "user_id": "u1"},
		},
		{
			name:      "event_join_name_only",
			kind:      string(domain.NotifEventJoin),
			payload:   map[string]any{"event_id": "e1", "user_id": "u1", "display_name": "Kai"},
			wantTitle: "New join request",
			wantBody:  "Kai wants to join your event",
			wantData:  map[string]string{"kind": "event_join", "event_id": "e1", "user_id": "u1"},
		},
		{
			name:      "event_join_title_only",
			kind:      string(domain.NotifEventJoin),
			payload:   map[string]any{"event_id": "e1", "user_id": "u1", "event_title": "Sunday Run"},
			wantTitle: "New join request",
			wantBody:  "Someone wants to join Sunday Run",
			wantData:  map[string]string{"kind": "event_join", "event_id": "e1", "user_id": "u1"},
		},
		{
			name:      "event_join_neither",
			kind:      string(domain.NotifEventJoin),
			payload:   map[string]any{"event_id": "e1", "user_id": "u1"},
			wantTitle: "New join request",
			wantBody:  "Someone wants to join your event",
			wantData:  map[string]string{"kind": "event_join", "event_id": "e1", "user_id": "u1"},
		},
		{
			name:      "meetup_verified_with_title",
			kind:      string(domain.NotifMeetupVerified),
			payload:   map[string]any{"event_id": "e1", "meetup_id": "mu1", "event_title": "Sunday Run"},
			wantTitle: "Check-in confirmed",
			wantBody:  "You're checked in to Sunday Run",
			wantData:  map[string]string{"kind": "meetup_verified", "event_id": "e1", "meetup_id": "mu1"},
		},
		{
			name:      "meetup_verified_no_title",
			kind:      string(domain.NotifMeetupVerified),
			payload:   map[string]any{"event_id": "e1", "meetup_id": "mu1"},
			wantTitle: "Check-in confirmed",
			wantBody:  "You're checked in",
			wantData:  map[string]string{"kind": "meetup_verified", "event_id": "e1", "meetup_id": "mu1"},
		},
		{
			name:      "upgrade_approved_with_role",
			kind:      string(domain.NotifUpgradeApproved),
			payload:   map[string]any{"role": "coach"},
			wantTitle: "You're verified",
			wantBody:  "Your coach profile is now live",
			wantData:  map[string]string{"kind": "upgrade_approved", "role": "coach"},
		},
		{
			name:      "upgrade_approved_no_role",
			kind:      string(domain.NotifUpgradeApproved),
			payload:   map[string]any{},
			wantTitle: "You're verified",
			wantBody:  "Your profile is now live",
			wantData:  map[string]string{"kind": "upgrade_approved", "role": ""},
		},
		{
			name:      "boost_expiring_static",
			kind:      string(domain.NotifBoostExpiring),
			payload:   map[string]any{"boost_id": "bo1", "expires_at": "2026-07-28T12:00:00Z"},
			wantTitle: "Boost ending soon",
			wantBody:  "Your boost expires in under an hour",
			wantData:  map[string]string{"kind": "boost_expiring", "boost_id": "bo1", "expires_at": "2026-07-28T12:00:00Z"},
		},
		{
			name:      "unknown_kind_never_leaks_raw_string",
			kind:      "totally_unrecognized",
			payload:   map[string]any{},
			wantTitle: "New notification",
			wantBody:  "You have a new notification",
			wantData:  map[string]string{"kind": "totally_unrecognized"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderPush(tc.kind, tc.payload)
			assert.Equal(t, tc.wantTitle, got.Title)
			assert.Equal(t, tc.wantBody, got.Body)
			assert.Equal(t, tc.wantData, got.Data)
		})
	}
}

// TestRenderPush_NilPayloadNeverPanics covers Notify's best-effort
// json.Unmarshal failure path, where m stays nil.
func TestRenderPush_NilPayloadNeverPanics(t *testing.T) {
	assert.NotPanics(t, func() {
		got := renderPush(string(domain.NotifMatch), nil)
		assert.Equal(t, "It's a match!", got.Title)
		assert.Equal(t, "You have a new match", got.Body)
	})
}
