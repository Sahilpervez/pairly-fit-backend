package notification

import (
	"fmt"

	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/push"
)

// dataStr extracts a string value from a Notify payload map, defaulting to ""
// for a missing or wrong-typed key. See the comment on Notify's json.Marshal
// + json.Unmarshal round trip (service.go) for why every value a renderer
// sees here is already a plain Go string.
func dataStr(m map[string]any, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// renderers maps a NotificationKind to a function producing the FCM title,
// body, and Data map for that kind. This is the C2 contract table
// (docs/phase9-design.md §9.C/C2, lines 437-446) reproduced as code —
// mobile's push router binds to these exact Title/Body strings and Data
// keys; do not change them without a coordinated mobile-side change.
//
// "message" has deliberately no entry — chat pushes are built directly in
// HandleNewMessageWebhook, never through Notify/renderPush (see
// docs/phase9-c-spec.md §2 D6).
var renderers = map[string]func(map[string]any) push.PushPayload{
	string(domain.NotifMatch): func(p map[string]any) push.PushPayload {
		body := "You have a new match"
		if name := dataStr(p, "display_name"); name != "" {
			body = fmt.Sprintf("You and %s matched", name)
		}
		return push.PushPayload{
			Title: "It's a match!",
			Body:  body,
			Data: map[string]string{
				"kind":          string(domain.NotifMatch),
				"match_id":      dataStr(p, "match_id"),
				"other_user_id": dataStr(p, "other_user_id"),
			},
		}
	},
	string(domain.NotifBookingNew): func(p map[string]any) push.PushPayload {
		body := "Someone requested a session"
		if name := dataStr(p, "display_name"); name != "" {
			body = fmt.Sprintf("%s requested a session", name)
		}
		return push.PushPayload{
			Title: "New booking request",
			Body:  body,
			Data: map[string]string{
				"kind":         string(domain.NotifBookingNew),
				"booking_id":   dataStr(p, "booking_id"),
				"client_id":    dataStr(p, "client_id"),
				"booking_kind": dataStr(p, "booking_kind"),
			},
		}
	},
	string(domain.NotifBookingConfirmed): func(p map[string]any) push.PushPayload {
		body := "Your session was accepted"
		if name := dataStr(p, "display_name"); name != "" {
			body = fmt.Sprintf("%s accepted your session", name)
		}
		return push.PushPayload{
			Title: "Booking confirmed",
			Body:  body,
			Data: map[string]string{
				"kind":         string(domain.NotifBookingConfirmed),
				"booking_id":   dataStr(p, "booking_id"),
				"booking_kind": dataStr(p, "booking_kind"),
			},
		}
	},
	string(domain.NotifEventJoin): func(p map[string]any) push.PushPayload {
		name := dataStr(p, "display_name")
		if name == "" {
			name = "Someone"
		}
		title := dataStr(p, "event_title")
		if title == "" {
			title = "your event"
		}
		return push.PushPayload{
			Title: "New join request",
			Body:  fmt.Sprintf("%s wants to join %s", name, title),
			Data: map[string]string{
				"kind":     string(domain.NotifEventJoin),
				"event_id": dataStr(p, "event_id"),
				"user_id":  dataStr(p, "user_id"),
			},
		}
	},
	string(domain.NotifMeetupVerified): func(p map[string]any) push.PushPayload {
		body := "You're checked in"
		if title := dataStr(p, "event_title"); title != "" {
			body = fmt.Sprintf("You're checked in to %s", title)
		}
		return push.PushPayload{
			Title: "Check-in confirmed",
			Body:  body,
			Data: map[string]string{
				"kind":      string(domain.NotifMeetupVerified),
				"event_id":  dataStr(p, "event_id"),
				"meetup_id": dataStr(p, "meetup_id"),
			},
		}
	},
	string(domain.NotifUpgradeApproved): func(p map[string]any) push.PushPayload {
		role := dataStr(p, "role")
		body := "Your profile is now live"
		if role != "" {
			body = fmt.Sprintf("Your %s profile is now live", role)
		}
		return push.PushPayload{
			Title: "You're verified",
			Body:  body,
			Data: map[string]string{
				"kind": string(domain.NotifUpgradeApproved),
				"role": role,
			},
		}
	},
	string(domain.NotifBoostExpiring): func(p map[string]any) push.PushPayload {
		return push.PushPayload{
			Title: "Boost ending soon",
			Body:  "Your boost expires in under an hour",
			Data: map[string]string{
				"kind":       string(domain.NotifBoostExpiring),
				"boost_id":   dataStr(p, "boost_id"),
				"expires_at": dataStr(p, "expires_at"),
			},
		}
	},
}

// renderPush resolves a notification kind + payload map into an FCM payload.
// An unknown kind falls back to a generic, non-leaking title/body — never
// the raw kind string (docs/phase9-design.md §9.C/C2).
func renderPush(kind string, m map[string]any) push.PushPayload {
	if r, ok := renderers[kind]; ok {
		return r(m)
	}
	return push.PushPayload{
		Title: "New notification",
		Body:  "You have a new notification",
		Data:  map[string]string{"kind": kind},
	}
}
