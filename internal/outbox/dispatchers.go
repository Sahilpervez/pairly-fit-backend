package outbox

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Dispatcher routes an outbox event to the correct handler.
// A single interface allows the worker to swap implementations in tests.
type Dispatcher interface {
	Dispatch(ctx context.Context, event Outbox) error
}

// EventHandler handles a single event type.
type EventHandler func(ctx context.Context, event Outbox) error

// Registry routes events to handlers by event_type.
// Unknown event types are logged and skipped (not dead-lettered) so that
// new event types deployed in a later phase don't cause dead-letter spam
// when the worker hasn't been updated yet.
type Registry struct {
	handlers map[string]EventHandler
	log      interface{ Warn(msg string, args ...any) }
}

// NewRegistry creates an empty Registry.
func NewRegistry(log interface{ Warn(msg string, args ...any) }) *Registry {
	return &Registry{
		handlers: make(map[string]EventHandler),
		log:      log,
	}
}

// Register adds a handler for the given eventType. Call before Run.
func (r *Registry) Register(eventType string, h EventHandler) {
	r.handlers[eventType] = h
}

// Dispatch looks up the handler for event.EventType and calls it.
// Returns an error only if the handler returns an error.
// Unknown event types are warned about and skipped (return nil).
func (r *Registry) Dispatch(ctx context.Context, event Outbox) error {
	h, ok := r.handlers[event.EventType]
	if !ok {
		r.log.Warn("outbox: no handler for event_type",
			"event_type", event.EventType,
			"aggregate_id", event.AggregateID,
		)
		return nil // skip — do not dead-letter; a future worker version will handle it
	}
	return h(ctx, event)
}

// ---- user.upsert handler ----

// UserUpsertPayload is the payload shape for the user.upsert event.
// Producer: auth.Service.issueTokens (on every login/signup/oauth/face-scan).
// Worker action: INSERT INTO chat_users ON CONFLICT (id) DO UPDATE.
type UserUpsertPayload struct {
	UserID         uuid.UUID  `json:"user_id"`
	DisplayName    string     `json:"display_name"`
	AvatarURL      *string    `json:"avatar_url"`
	VerifiedGender string     `json:"verified_gender"`
	IsBanned       bool       `json:"is_banned"`
	DeletedAt      *time.Time `json:"deleted_at"`
}

// NewUserUpsertHandler returns an EventHandler that upserts chat_users via
// the Supabase PostgREST REST API using the service-role key.
// The SupabaseRestClient parameter must implement the UpsertChatUser method.
func NewUserUpsertHandler(client SupabaseRestClient) EventHandler {
	return func(ctx context.Context, event Outbox) error {
		var payload UserUpsertPayload
		if err := UnmarshalPayload(event.Payload, &payload); err != nil {
			return fmt.Errorf("user.upsert unmarshal: %w", err)
		}
		return client.UpsertChatUser(ctx, payload)
	}
}

// ---- user.delete handler ----

// UserDeletePayload is the payload shape for the user.delete event.

// Producer: user.Service.DeleteAccount and admin.Service.DeleteUser.
// Worker action: UPDATE chat_users SET deleted_at=now() WHERE id=?.
type UserDeletePayload struct {
	UserID uuid.UUID `json:"user_id"`
}

// NewUserDeleteHandler returns an EventHandler that soft-deletes a chat_users
// row via Supabase PostgREST PATCH. The operation is idempotent — an already
// soft-deleted row accepts the same UPDATE without error.
func NewUserDeleteHandler(client SupabaseRestClient) EventHandler {
	return func(ctx context.Context, event Outbox) error {
		var payload UserDeletePayload
		if err := UnmarshalPayload(event.Payload, &payload); err != nil {
			return fmt.Errorf("user.delete unmarshal: %w", err)
		}
		return client.SoftDeleteChatUser(ctx, payload.UserID)
	}
}

// ---- conversation.create.dm handler ----

// ConversationCreateDMPayload is the payload for conversation.create.dm.
// Producer: discovery.Service mutual-match path (Swipe).
// Worker action: call provision_dm_conversation() RPC on Supabase.
type ConversationCreateDMPayload struct {
	ConversationID uuid.UUID `json:"conversation_id"`
	MatchID        uuid.UUID `json:"match_id"`
	UserAID        uuid.UUID `json:"user_a_id"`
	UserBID        uuid.UUID `json:"user_b_id"`
	CreatedAt      time.Time `json:"created_at"`
}

// NewConversationCreateDMHandler returns an EventHandler that provisions a DM
// conversation in Supabase via the provision_dm_conversation() RPC. The operation
// is idempotent: ON CONFLICT DO NOTHING inside the RPC means retries are no-ops.
func NewConversationCreateDMHandler(client SupabaseRestClient) EventHandler {
	return func(ctx context.Context, event Outbox) error {
		var payload ConversationCreateDMPayload
		if err := UnmarshalPayload(event.Payload, &payload); err != nil {
			return fmt.Errorf("conversation.create.dm unmarshal: %w", err)
		}
		return client.CreateConversationDM(ctx, payload)
	}
}

// ---- conversation.archive handler ----

// ConversationArchivePayload is the payload for conversation.archive.
// Producer: match.Service.Unmatch.
// Worker action: PATCH conversations SET deleted_at=now() WHERE id=?
type ConversationArchivePayload struct {
	ConversationID uuid.UUID `json:"conversation_id"`
	Reason         string    `json:"reason"` // "unmatched" | "booking_closed"
}

// NewConversationArchiveHandler returns an EventHandler that archives a conversation
// in Supabase by setting deleted_at. The operation is naturally idempotent —
// updating deleted_at on an already-archived row is a no-op semantically.
func NewConversationArchiveHandler(client SupabaseRestClient) EventHandler {
	return func(ctx context.Context, event Outbox) error {
		var payload ConversationArchivePayload
		if err := UnmarshalPayload(event.Payload, &payload); err != nil {
			return fmt.Errorf("conversation.archive unmarshal: %w", err)
		}
		return client.ArchiveConversation(ctx, payload.ConversationID)
	}
}

// ---- conversation.create.coach_dm handler ----

// ConversationCreateCoachDMPayload is the payload for conversation.create.coach_dm.
// Producer: booking.Service.Confirm (only on pending→confirmed transition).
// Worker action: call provision_coach_dm_conversation() RPC on Supabase.
// Fields mirror the B5 ConversationCreateDMPayload but use booking_id/client_id/provider_id
// instead of match_id/user_a_id/user_b_id to reflect the booking domain.
type ConversationCreateCoachDMPayload struct {
	ConversationID uuid.UUID `json:"conversation_id"`
	BookingID      uuid.UUID `json:"booking_id"`
	ClientID       uuid.UUID `json:"client_id"`
	ProviderID     uuid.UUID `json:"provider_id"`
	CreatedAt      time.Time `json:"created_at"`
}

// NewConversationCreateCoachDMHandler returns an EventHandler that provisions a
// coach DM conversation in Supabase via the provision_coach_dm_conversation() RPC.
// The operation is idempotent: ON CONFLICT DO NOTHING inside the RPC means retries
// are no-ops.
//
// FK ordering: chat_participants.user_id FKs to chat_users(id). Both client and
// provider must already be mirrored before this handler runs. The handler RETURNS
// the error on FK violation so the outbox retries — do NOT swallow.
func NewConversationCreateCoachDMHandler(client SupabaseRestClient) EventHandler {
	return func(ctx context.Context, event Outbox) error {
		var payload ConversationCreateCoachDMPayload
		if err := UnmarshalPayload(event.Payload, &payload); err != nil {
			return fmt.Errorf("conversation.create.coach_dm unmarshal: %w", err)
		}
		return client.CreateConversationCoachDM(ctx, payload)
	}
}

// SupabaseRestClient is the minimal interface that dispatchers need from the
// Supabase HTTP client. Declared here (consumer-local pattern) so that
// internal/outbox does not import internal/supabase.
// *supabase.Client satisfies this interface structurally.
type SupabaseRestClient interface {
	UpsertChatUser(ctx context.Context, payload UserUpsertPayload) error
	SoftDeleteChatUser(ctx context.Context, userID uuid.UUID) error
	CreateConversationDM(ctx context.Context, payload ConversationCreateDMPayload) error
	ArchiveConversation(ctx context.Context, conversationID uuid.UUID) error
	CreateConversationCoachDM(ctx context.Context, payload ConversationCreateCoachDMPayload) error
}

// ---- Event catalogue (B2 implements user.upsert and user.delete end-to-end) ----
//
// The full catalogue is documented below so that B5/B6/etc. can register
// additional handlers without touching this comment block. Each entry names
// its producing phase and the Supabase target operation.
//
// | event_type                    | Phase | Producer                              | Supabase target                                          |
// |-------------------------------|-------|---------------------------------------|----------------------------------------------------------|
// | user.upsert                   |  B2   | auth.Service.issueTokens              | INSERT chat_users ON CONFLICT DO UPDATE                  |
// | user.delete                   |  B2   | user.Service.DeleteAccount            | UPDATE chat_users SET deleted_at=now()                   |
// | conversation.create.dm        |  B5   | discovery.Service (mutual-match path) | INSERT conversations (kind='dm') + 2 chat_participants   |
// | conversation.create.coach_dm  |  B6   | booking.Service.Confirm               | INSERT conversations (kind='coach_dm') + 2 participants  |
// | conversation.archive          |  B5+B6| match.Service.Unmatch / booking.Cancel| UPDATE conversations SET deleted_at=now()                |
// | block.upsert                  | later | moderation.Service.Block              | INSERT chat_blocks ON CONFLICT DO NOTHING                |
// | block.delete                  | later | moderation.Service.Unblock            | DELETE FROM chat_blocks                                  |
