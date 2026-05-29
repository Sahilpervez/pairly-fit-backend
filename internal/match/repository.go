package match

import (
	"context"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// MatchRepository defines data access for match operations.
type MatchRepository interface {
	GetMatches(ctx context.Context, userID uuid.UUID) ([]MatchWithPreview, error)
	GetMatch(ctx context.Context, matchID uuid.UUID) (*Match, error)
	Unmatch(ctx context.Context, matchID uuid.UUID, by uuid.UUID) error
	// UnmatchTx is the transactional variant of Unmatch. The service calls this
	// inside a service-owned transaction to atomically update the match row and
	// enqueue the conversation.archive outbox event.
	UnmatchTx(ctx context.Context, tx *gorm.DB, matchID uuid.UUID, by uuid.UUID) error
	GetConversationByMatchID(ctx context.Context, matchID uuid.UUID) (*Conversation, error)
}

// MatchWithPreview holds a match plus its conversation preview and other user info.
type MatchWithPreview struct {
	Match
	OtherUserID    uuid.UUID
	OtherUserName  string
	OtherUserPhoto string
	OtherUserFit   string
	LastMessageAt  *string
	LastMessageText *string
}

// PGRepository is the PostgreSQL implementation of MatchRepository.
type PGRepository struct {
	db *gorm.DB
}

// NewPGRepository creates a new PGRepository.
func NewPGRepository(db *gorm.DB) *PGRepository {
	return &PGRepository{db: db}
}

var _ MatchRepository = (*PGRepository)(nil)

func (r *PGRepository) GetMatches(ctx context.Context, userID uuid.UUID) ([]MatchWithPreview, error) {
	var matches []MatchWithPreview
	err := r.db.WithContext(ctx).
		Table("matches").
		Select(`
			matches.id,
			matches.user_a_id,
			matches.user_b_id,
			matches.created_at,
			matches.unmatched_at,
			matches.unmatched_by,
			CASE WHEN matches.user_a_id = ? THEN matches.user_b_id ELSE matches.user_a_id END as other_user_id,
			conversations.last_message_at,
			'' as other_user_name,
			'' as other_user_photo,
			'' as other_user_fitness_level,
			'' as last_message_text
		`, userID).
		Joins("LEFT JOIN conversations ON conversations.match_id = matches.id").
		Where("(matches.user_a_id = ? OR matches.user_b_id = ?) AND matches.unmatched_at IS NULL", userID, userID).
		Order("matches.created_at DESC").
		Scan(&matches).Error
	if err != nil {
		return nil, err
	}
	return matches, nil
}

func (r *PGRepository) GetMatch(ctx context.Context, matchID uuid.UUID) (*Match, error) {
	var m Match
	err := r.db.WithContext(ctx).Where("id = ?", matchID).First(&m).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &m, nil
}

func (r *PGRepository) Unmatch(ctx context.Context, matchID uuid.UUID, by uuid.UUID) error {
	return r.UnmatchTx(ctx, r.db, matchID, by)
}

// UnmatchTx updates the match row (unmatched_at + unmatched_by) using the
// provided transaction handle. The service calls this inside a service-owned
// transaction so the unmatch and outbox enqueue commit atomically.
func (r *PGRepository) UnmatchTx(ctx context.Context, tx *gorm.DB, matchID uuid.UUID, by uuid.UUID) error {
	return tx.WithContext(ctx).
		Model(&Match{}).
		Where("id = ?", matchID).
		Updates(map[string]any{
			"unmatched_at": gorm.Expr("NOW()"),
			"unmatched_by": by,
		}).Error
}

func (r *PGRepository) GetConversationByMatchID(ctx context.Context, matchID uuid.UUID) (*Conversation, error) {
	var conv Conversation
	err := r.db.WithContext(ctx).Where("match_id = ?", matchID).First(&conv).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &conv, nil
}