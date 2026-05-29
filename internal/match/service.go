package match

import (
	"context"
	"errors"
	"log/slog"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

var (
	ErrMatchNotFound = errors.New("match not found")
	ErrNotAuthorized = errors.New("not authorized to unmatch this conversation")
)

// OutboxEnqueuer is the consumer-local interface for enqueueing outbox events
// atomically within an existing database transaction.
// *outbox.Service satisfies this interface structurally.
type OutboxEnqueuer interface {
	Enqueue(ctx context.Context, tx *gorm.DB, eventType string, aggregateID uuid.UUID, payload any) error
}

// ConversationArchivePayload is the outbox payload shape for conversation.archive.
// Mirrors outbox.ConversationArchivePayload to avoid a cross-package import.
type ConversationArchivePayload struct {
	ConversationID uuid.UUID `json:"conversation_id"`
	Reason         string    `json:"reason"` // "unmatched" | "booking_closed"
}

// Service handles match business logic.
type Service struct {
	repo     MatchRepository
	enqueuer OutboxEnqueuer
	db       *gorm.DB // used to start the unmatch+archive transaction
}

// NewService creates a new match Service.
// enqueuer and db may be nil — when nil the service falls back to the
// legacy non-transactional Unmatch path (no archive event emitted).
func NewService(repo MatchRepository, enqueuer OutboxEnqueuer, db *gorm.DB) *Service {
	return &Service{
		repo:     repo,
		enqueuer: enqueuer,
		db:       db,
	}
}

// ListMatches returns all matches for a user.
func (s *Service) ListMatches(ctx context.Context, userID uuid.UUID) ([]MatchListItem, error) {
	matches, err := s.repo.GetMatches(ctx, userID)
	if err != nil {
		return nil, err
	}

	var items []MatchListItem
	for _, m := range matches {
		items = append(items, MatchListItem{
			ID:      m.ID,
			UserAID: m.UserAID,
			UserBID: m.UserBID,
			CreatedAt: m.CreatedAt,
			OtherUser: &OtherUserInfo{
				ID:           m.OtherUserID,
				Name:         m.OtherUserName,
				Photos:       []string{m.OtherUserPhoto},
				FitnessLevel: m.OtherUserFit,
			},
		})
	}
	return items, nil
}

// Unmatch removes a match and emits a conversation.archive outbox event so
// the Supabase conversation is soft-deleted. The match update and the outbox
// enqueue commit atomically in a single transaction.
//
// If s.db is nil (test-only guard, see D5), the service falls back to the
// legacy non-transactional Unmatch path without emitting an archive event.
func (s *Service) Unmatch(ctx context.Context, matchID, userID uuid.UUID) error {
	m, err := s.repo.GetMatch(ctx, matchID)
	if err != nil {
		return err
	}
	if m == nil {
		return ErrMatchNotFound
	}
	if m.UserAID != userID && m.UserBID != userID {
		return ErrNotAuthorized
	}

	// Resolve conversation_id before opening the transaction (read-only).
	conv, err := s.repo.GetConversationByMatchID(ctx, matchID)
	if err != nil {
		return err
	}
	// conv may be nil for legacy matches that pre-date B5 or whose conversation
	// row was never created. In that case, skip the archive event — there is
	// nothing to archive in Supabase. Unmatch still succeeds.
	if conv == nil {
		slog.WarnContext(ctx, "unmatch: no conversation found for match, skipping archive",
			"match_id", matchID)
	}

	// Nil-db guard: fall back to non-transactional path when db is not injected.
	// This path is unit-test only — production always has a real db.
	if s.db == nil {
		return s.repo.Unmatch(ctx, matchID, userID)
	}

	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 1. Update match row (unmatched_at + unmatched_by).
		if err := s.repo.UnmatchTx(ctx, tx, matchID, userID); err != nil {
			return err
		}
		// 2. Enqueue conversation.archive if a conversation exists.
		if conv != nil && s.enqueuer != nil {
			return s.enqueuer.Enqueue(ctx, tx, "conversation.archive", conv.ID,
				ConversationArchivePayload{
					ConversationID: conv.ID,
					Reason:         "unmatched",
				})
		}
		return nil
	})
}

// GetMatch returns a single match by ID.
func (s *Service) GetMatch(ctx context.Context, matchID uuid.UUID) (*Match, error) {
	return s.repo.GetMatch(ctx, matchID)
}