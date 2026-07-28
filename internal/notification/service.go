package notification

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/platform/cache"
	"github.com/pairly/fit-backend/internal/push"
)

// PresenceChecker is the consumer-local interface for the Supabase presence check.
// Satisfied structurally by *supabase.Client without importing that package here.
type PresenceChecker interface {
	IsPresent(ctx context.Context, conversationID, userID uuid.UUID) (bool, error)
}

// Service handles notification business logic.
type Service struct {
	repo     Repository
	pusher   push.Pusher
	presence PresenceChecker // Supabase chat_presence check
	idCache  *MessageIDCache // in-memory idempotency LRU
	cache    cache.Cache     // nil-safe; distributed idempotency via SET NX EX
	cfg      *config.Config  // nil-safe when cache is nil
	log      *slog.Logger
}

// NewService creates a new notification Service.
// presence: must be a *supabase.Client (or a test fake) — consumer-local interface pattern.
// idCache: pass NewMessageIDCache(2048) from cmd/api/main.go.
// cache: used for distributed idempotency via SET NX EX; nil = in-memory only.
// cfg: required when cache is non-nil for RateLimit.NotifSeenTTL.
func NewService(
	repo Repository,
	pusher push.Pusher,
	presence PresenceChecker,
	idCache *MessageIDCache,
	cache cache.Cache,
	cfg *config.Config,
	log *slog.Logger,
) *Service {
	return &Service{
		repo:     repo,
		pusher:   pusher,
		presence: presence,
		idCache:  idCache,
		cache:    cache,
		cfg:      cfg,
		log:      log,
	}
}

// Service.SendToTokens is fire-and-forget (dispatches via a detached
// goroutine and returns before the send completes), so it cannot return the
// real invalid-token list synchronously — its signature stays
// (ctx, tokens, payload) error, matching upgrade.NotificationService
// (internal/upgrade/service.go:70-72), NOT push.Pusher's C3-updated
// (invalid []string, err error) shape. Structural satisfaction of
// upgrade.NotificationService is verified at the cmd/api/main.go call site;
// see docs/phase9-c-spec.md §2 D1 for why the old push.Pusher assertion here
// was removed rather than updated.

// List returns a paginated slice of notifications for a user.
func (s *Service) List(ctx context.Context, userID uuid.UUID, limit, offset int) ([]NotificationResponse, int64, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}

	rows, total, err := s.repo.ListByUser(ctx, userID, limit, offset)
	if err != nil {
		return nil, 0, err
	}

	out := make([]NotificationResponse, 0, len(rows))
	for _, row := range rows {
		out = append(out, NotificationResponse{
			ID:        row.ID,
			Kind:      row.Kind,
			Payload:   row.Payload,
			Read:      row.ReadAt != nil,
			CreatedAt: row.CreatedAt.Format(time.RFC3339),
		})
	}
	return out, total, nil
}

// MarkRead marks a single notification as read for the given user.
// Idempotent: returns nil if the notification is already read or does not belong to the user.
func (s *Service) MarkRead(ctx context.Context, userID, id uuid.UUID) error {
	_, err := s.repo.MarkRead(ctx, userID, id)
	return err
}

// MarkAllRead marks all unread notifications for the given user as read.
func (s *Service) MarkAllRead(ctx context.Context, userID uuid.UUID) error {
	return s.repo.MarkAllRead(ctx, userID)
}

// RegisterToken upserts a push token for the given user.
func (s *Service) RegisterToken(ctx context.Context, userID uuid.UUID, req RegisterPushTokenRequest) (PushTokenResponse, error) {
	now := time.Now()
	t := &PushToken{
		ID:         uuid.New(),
		UserID:     userID,
		Platform:   req.Platform,
		Token:      req.Token,
		LastUsedAt: &now,
	}
	if err := s.repo.UpsertToken(ctx, t); err != nil {
		return PushTokenResponse{}, err
	}
	return PushTokenResponse{
		ID:        t.ID,
		Platform:  t.Platform,
		CreatedAt: now.Format(time.RFC3339),
	}, nil
}

// DeleteToken removes a push token owned by the given user.
// Returns ErrNotFound if the token does not exist or belongs to a different user.
func (s *Service) DeleteToken(ctx context.Context, userID, tokenID uuid.UUID) error {
	rows, err := s.repo.DeleteToken(ctx, userID, tokenID)
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// SendToTokens dispatches a push notification in a detached goroutine and returns immediately.
// The request context is intentionally unused — a detached context.Background() with its own
// timeout is used so the push outlives the HTTP request without being cancelled with it.
func (s *Service) SendToTokens(_ context.Context, tokens []string, payload push.PushPayload) error {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				s.log.Error("push goroutine panic", "recover", r, "tokens", len(tokens))
			}
		}()
		pctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		invalid, err := s.pusher.SendToTokens(pctx, tokens, payload)
		if err != nil {
			s.log.Error("push send error", "tokens", len(tokens), "error", err)
		}
		// C3: FCM-feedback reap of permanently-dead tokens. Best-effort — this
		// goroutine already runs after SendToTokens returned to its caller, so
		// a failure here has no caller to surface to.
		if len(invalid) > 0 {
			if derr := s.repo.DeleteTokensByValue(pctx, invalid); derr != nil {
				s.log.Warn("reaping dead push tokens failed", "count", len(invalid), "error", derr)
			}
		}
	}()
	return nil
}

// HandleNewMessageWebhook orchestrates the FCM decision tree per design §E.6.
// Called by the webhook handler AFTER HMAC validation succeeds.
//
// Returns nil on all "skip push" branches (idempotent / presence / no tokens).
// Returns error only on unexpected failures (repo down, etc.) — the handler
// translates these to HTTP 500 so Supabase sees a failure (though with no retry
// in v1, the net effect is a lost push).
func (s *Service) HandleNewMessageWebhook(ctx context.Context, payload SupabaseMessageWebhookPayload) error {
	// Step 1: idempotency — claim atomically (Valkey SET NX EX, fall back to in-memory).
	// seenOrMark returns true if this is a duplicate; first occurrence proceeds.
	if s.seenOrMark(ctx, payload.MessageID) {
		s.log.Debug("webhook idempotency cache hit", "message_id", payload.MessageID)
		return nil
	}

	// Step 2: presence check — if recipient is actively viewing this conversation, skip push.
	present, err := s.presence.IsPresent(ctx, payload.ConversationID, payload.RecipientID)
	if err != nil {
		// Presence check failure is non-fatal — fail open (send push anyway).
		s.log.Warn("presence check failed, proceeding to push",
			"conversation_id", payload.ConversationID,
			"recipient_id", payload.RecipientID,
			"error", err,
		)
	} else if present {
		s.log.Debug("recipient present, skipping FCM", "recipient_id", payload.RecipientID)
		return nil
	}

	// Step 3: last_seen_at backup — if app is open (seen within 90s), skip push.
	lastSeen, err := s.repo.GetLastSeenAt(ctx, payload.RecipientID)
	if err != nil {
		s.log.Warn("get last_seen_at failed, proceeding to push",
			"recipient_id", payload.RecipientID,
			"error", err,
		)
	} else if !lastSeen.IsZero() && time.Since(lastSeen) < 90*time.Second {
		s.log.Debug("recipient recently active, skipping FCM",
			"recipient_id", payload.RecipientID,
			"last_seen_at", lastSeen,
		)
		return nil
	}

	// Step 4: persist in-app notification feed row before device-token check.
	notif := &Notification{
		ID:      uuid.New(),
		UserID:  payload.RecipientID,
		Kind:    "chat_message",
		Payload: notificationPayloadBytes(payload),
	}
	if err := s.repo.Create(ctx, notif); err != nil {
		// Non-fatal: push can still be delivered even if the feed row fails.
		s.log.Warn("create notification feed row failed", "error", err)
	}

	// Step 5: token check — v1 mute is "no tokens = no push".
	tokens, err := s.repo.TokensForUser(ctx, payload.RecipientID)
	if err != nil {
		return fmt.Errorf("get tokens for recipient: %w", err)
	}
	if len(tokens) == 0 {
		s.log.Debug("recipient has no device tokens, skipping FCM", "recipient_id", payload.RecipientID)
		return nil
	}

	// Step 6: dispatch FCM (fire-and-forget goroutine via SendToTokens).
	deeplink := fmt.Sprintf("pairlyfit://conversation?conversationId=%s", payload.ConversationID)
	_ = s.SendToTokens(ctx, tokens, push.PushPayload{
		Title: "New message",
		Body:  "You have a new message",
		Data: map[string]string{
			"deeplink":        deeplink,
			"conversation_id": payload.ConversationID.String(),
			"message_id":      payload.MessageID.String(),
			// C2 invariant: Data["kind"] is always the NotificationKind. This
			// used to carry payload.Kind — the Supabase message subtype
			// ("text"/"image"/...) — which broke the invariant for chat pushes
			// only (GAPS #20). The subtype moves to its own key rather than
			// being dropped, mirroring the booking_kind rename in 9.C/D4.
			"kind":         string(domain.NotifMessage),
			"message_kind": payload.Kind,
		},
	})

	return nil
}

// seenOrMark claims a message ID atomically (SET NX EX via Valkey).
// Returns true if the message is a duplicate and should be skipped.
// Returns false if this is the first occurrence and the handler should proceed.
//
// Valkey available: SET NX EX is the authoritative claim.
// Valkey unavailable: falls back to the in-memory MessageIDCache.
func (s *Service) seenOrMark(ctx context.Context, id uuid.UUID) bool {
	if s.cache != nil {
		key := "pf:notif:seen:" + id.String()
		firstSeen, ok, _ := s.cache.SeenOnce(ctx, key, s.cfg.RateLimit.NotifSeenTTL)
		if ok {
			// Valkey answered authoritatively.
			if !firstSeen {
				return true // duplicate
			}
			// Also record in-memory so within-instance retries during a Valkey blip are caught.
			s.idCache.Add(id)
			return false // first seen
		}
		// ok=false: Valkey unreachable — fall through to in-memory fallback.
	}
	// In-memory fallback (also the path when cache is nil).
	if s.idCache.Contains(id) {
		return true
	}
	s.idCache.Add(id)
	return false
}

// notificationPayloadBytes marshals the webhook payload into a JSON blob
// suitable for the notifications.payload column.
func notificationPayloadBytes(p SupabaseMessageWebhookPayload) json.RawMessage {
	b, err := json.Marshal(map[string]string{
		"conversation_id": p.ConversationID.String(),
		"message_id":      p.MessageID.String(),
		"sender_id":       p.SenderID.String(),
		"kind":            p.Kind,
	})
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return b
}

// Notify creates an in-app notification row and attempts a best-effort push.
// The feed row is persisted synchronously; the push is fire-and-forget via
// SendToTokens. Push title/body/Data are rendered per-kind (C2) via
// renderPush — see render.go.
func (s *Service) Notify(ctx context.Context, userID uuid.UUID, kind string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshaling notify payload: %w", err)
	}

	n := &Notification{
		ID:      uuid.New(),
		UserID:  userID,
		Kind:    kind,
		Payload: b,
	}
	if err := s.repo.Create(ctx, n); err != nil {
		return err
	}

	tokens, err := s.repo.TokensForUser(ctx, userID)
	if err != nil {
		// Push is best-effort; feed row is already persisted.
		s.log.Error("getting tokens for notify", "user_id", userID, "error", err)
		return nil
	}

	// Re-decode the just-marshaled payload into map[string]any for the
	// renderer. This round trip is also why every renderer sees plain
	// strings even for fields the producer set as uuid.UUID: json.Marshal of
	// a uuid.UUID yields a quoted string, so Unmarshal into map[string]any
	// hands the renderer a Go string, never a uuid.UUID. Best-effort: a
	// failed unmarshal (payload wasn't JSON-object-shaped) leaves m nil,
	// and renderPush degrades gracefully — every field reads as "".
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	_ = s.SendToTokens(ctx, tokens, renderPush(kind, m))
	return nil
}
