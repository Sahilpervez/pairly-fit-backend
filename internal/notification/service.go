package notification

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/push"
)

// Service handles notification business logic.
type Service struct {
	repo   Repository
	pusher push.Pusher
	log    *slog.Logger
}

// NewService creates a new notification Service.
func NewService(repo Repository, pusher push.Pusher, log *slog.Logger) *Service {
	return &Service{repo: repo, pusher: pusher, log: log}
}

// Compile-time check: Service satisfies push.Pusher (same method set as upgrade.NotificationService).
// We assert against push.Pusher (NOT upgrade.NotificationService) to keep notification
// free of an upgrade import. Structural satisfaction of upgrade.NotificationService is
// verified at the cmd/api/main.go call site.
var _ push.Pusher = (*Service)(nil)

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
		if err := s.pusher.SendToTokens(pctx, tokens, payload); err != nil {
			s.log.Error("push send error", "tokens", len(tokens), "error", err)
		}
	}()
	return nil
}

// Notify creates an in-app notification row and attempts a best-effort push.
// The feed row is persisted synchronously; the push is fire-and-forget via SendToTokens.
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

	_ = s.SendToTokens(ctx, tokens, push.PushPayload{Title: kind, Body: kind})
	return nil
}
