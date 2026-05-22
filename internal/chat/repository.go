package chat

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/pairly/fit-backend/internal/match"
)

// Domain sentinels for chat-specific errors.
var (
	ErrConversationNotFound = errors.New("conversation not found")
	ErrForbidden            = errors.New("forbidden")
)

// ChatRepository defines operations for chat data access.
type ChatRepository interface {
	ListConversations(ctx context.Context, userID uuid.UUID) ([]ConversationPreview, error)
	GetConversationByID(ctx context.Context, conversationID uuid.UUID) (*match.Conversation, error)
	GetMatchByID(ctx context.Context, matchID uuid.UUID) (*match.Match, error)
	GetMessages(ctx context.Context, conversationID uuid.UUID, limit, offset int) ([]Message, int64, error)
	SendMessage(ctx context.Context, msg *Message) error
	UpdateConversationLastMessage(ctx context.Context, conversationID uuid.UUID, t time.Time) error
	MarkRead(ctx context.Context, conversationID, userID, upToMessageID uuid.UUID) error
	GetOtherUserID(ctx context.Context, matchID, userID uuid.UUID) (uuid.UUID, error)
}

// PGRepository is the PostgreSQL implementation of ChatRepository using GORM.
type PGRepository struct{ db *gorm.DB }

// NewPGRepository creates a new PGRepository.
func NewPGRepository(db *gorm.DB) *PGRepository { return &PGRepository{db: db} }

// Compile-time interface check.
var _ ChatRepository = (*PGRepository)(nil)

// listRow is a flat scan target for ListConversations.
type listRow struct {
	ConversationID uuid.UUID
	MatchID        uuid.UUID
	LastMessageAt  *time.Time
	OtherUserID    uuid.UUID
}

// ListConversations returns all non-unmatched conversations for a user, ordered by most-recent activity.
func (r *PGRepository) ListConversations(ctx context.Context, userID uuid.UUID) ([]ConversationPreview, error) {
	var rows []listRow
	err := r.db.WithContext(ctx).
		Table("conversations").
		Select(`conversations.id AS conversation_id,
			conversations.match_id AS match_id,
			conversations.last_message_at AS last_message_at,
			CASE WHEN matches.user_a_id = ? THEN matches.user_b_id ELSE matches.user_a_id END AS other_user_id`, userID).
		Joins("JOIN matches ON matches.id = conversations.match_id").
		Where("(matches.user_a_id = ? OR matches.user_b_id = ?) AND matches.unmatched_at IS NULL", userID, userID).
		Order("conversations.last_message_at DESC NULLS LAST").
		Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("listing conversations: %w", err)
	}

	out := make([]ConversationPreview, 0, len(rows))
	for _, row := range rows {
		out = append(out, ConversationPreview{
			ConversationID: row.ConversationID,
			MatchID:        row.MatchID,
			LastMessageAt:  row.LastMessageAt,
			OtherUserID:    row.OtherUserID,
		})
	}
	return out, nil
}

// GetConversationByID fetches a conversation by its own ID.
func (r *PGRepository) GetConversationByID(ctx context.Context, conversationID uuid.UUID) (*match.Conversation, error) {
	var conv match.Conversation
	err := r.db.WithContext(ctx).Where("id = ?", conversationID).First(&conv).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrConversationNotFound
		}
		return nil, fmt.Errorf("getting conversation by id: %w", err)
	}
	return &conv, nil
}

// GetMatchByID fetches a match by its ID.
// A missing match on a known conversation is treated as "not found".
func (r *PGRepository) GetMatchByID(ctx context.Context, matchID uuid.UUID) (*match.Match, error) {
	var m match.Match
	err := r.db.WithContext(ctx).Where("id = ?", matchID).First(&m).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrConversationNotFound
		}
		return nil, fmt.Errorf("getting match by id: %w", err)
	}
	return &m, nil
}

// GetMessages returns messages for a conversation with offset pagination.
// Soft-deleted rows are included in both the count and the result set so
// that offsets remain stable as messages are soft-deleted.
func (r *PGRepository) GetMessages(ctx context.Context, conversationID uuid.UUID, limit, offset int) ([]Message, int64, error) {
	var total int64
	if err := r.db.WithContext(ctx).Model(&Message{}).
		Where("conversation_id = ?", conversationID).
		Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("counting messages: %w", err)
	}

	var rows []Message
	if err := r.db.WithContext(ctx).
		Where("conversation_id = ?", conversationID).
		Order("created_at DESC, id DESC").
		Limit(limit).
		Offset(offset).
		Find(&rows).Error; err != nil {
		return nil, 0, fmt.Errorf("listing messages: %w", err)
	}

	return rows, total, nil
}

// SendMessage inserts a new message and bumps the conversation's last_message_at
// inside a single transaction.
func (r *PGRepository) SendMessage(ctx context.Context, msg *Message) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(msg).Error; err != nil {
			return fmt.Errorf("inserting message: %w", err)
		}
		if err := tx.Model(&match.Conversation{}).
			Where("id = ?", msg.ConversationID).
			Update("last_message_at", msg.CreatedAt).Error; err != nil {
			return fmt.Errorf("bumping last_message_at: %w", err)
		}
		return nil
	})
}

// UpdateConversationLastMessage sets last_message_at on a conversation.
// Kept on the interface for completeness; the send path uses SendMessage's internal transaction.
func (r *PGRepository) UpdateConversationLastMessage(ctx context.Context, conversationID uuid.UUID, t time.Time) error {
	err := r.db.WithContext(ctx).Model(&match.Conversation{}).
		Where("id = ?", conversationID).
		Update("last_message_at", t).Error
	if err != nil {
		return fmt.Errorf("updating last_message_at: %w", err)
	}
	return nil
}

// MarkRead upserts message_reads rows for all messages in the conversation up to
// and including upToMessageID, using INSERT … SELECT … ON CONFLICT DO NOTHING.
// If upToMessageID does not belong to this conversation the subquery yields no
// cutoff timestamp and zero rows are inserted — a safe idempotent no-op.
func (r *PGRepository) MarkRead(ctx context.Context, conversationID, userID, upToMessageID uuid.UUID) error {
	sql := `
INSERT INTO message_reads (message_id, user_id, read_at)
SELECT m.id, ?, now()
FROM messages m
WHERE m.conversation_id = ?
  AND m.created_at <= (
        SELECT created_at FROM messages WHERE id = ? LIMIT 1
      )
ON CONFLICT (message_id, user_id) DO NOTHING`

	if err := r.db.WithContext(ctx).Exec(sql, userID, conversationID, upToMessageID).Error; err != nil {
		return fmt.Errorf("marking messages read: %w", err)
	}
	return nil
}

// GetOtherUserID returns the participant in the match who is not userID.
func (r *PGRepository) GetOtherUserID(ctx context.Context, matchID, userID uuid.UUID) (uuid.UUID, error) {
	m, err := r.GetMatchByID(ctx, matchID)
	if err != nil {
		return uuid.Nil, ErrConversationNotFound
	}
	if m.UserAID == userID {
		return m.UserBID, nil
	}
	return m.UserAID, nil
}

