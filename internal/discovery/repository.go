package discovery

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// DiscoveryRepository defines data access for discovery operations.
type DiscoveryRepository interface {
	RecordSwipe(ctx context.Context, swipe *Swipe) error
	HasSwiped(ctx context.Context, swiperID, targetID uuid.UUID) (bool, error)
	FindReverseSwipe(ctx context.Context, swiperID, targetID uuid.UUID, actions []string) (*Swipe, error)
	GetDailyQuota(ctx context.Context, userID uuid.UUID, day time.Time) (*DailyQuota, error)
	IncrementSwipes(ctx context.Context, userID uuid.UUID, day time.Time, isSuperlike bool) error
	FindMatch(ctx context.Context, userAID, userBID uuid.UUID) (*Match, error)
	CreateMatch(ctx context.Context, match *Match) error
	CreateConversation(ctx context.Context, conv *Conversation) error
	GetBoost(ctx context.Context, userID uuid.UUID) (*Boost, error)
	CreateBoost(ctx context.Context, boost *Boost) error
}

// Swipe maps to the swipes table.
type Swipe struct {
	ID        uuid.UUID `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	SwiperID  uuid.UUID `gorm:"column:swiper_id;not null"`
	TargetID  uuid.UUID `gorm:"column:target_id;not null"`
	Action    string    `gorm:"not null"`
	CreatedAt time.Time `gorm:"not null;default:now()"`
}

// PGRepository is the PostgreSQL implementation of DiscoveryRepository.
type PGRepository struct {
	db *gorm.DB
}

// NewPGRepository creates a new PGRepository.
func NewPGRepository(db *gorm.DB) *PGRepository {
	return &PGRepository{db: db}
}

var _ DiscoveryRepository = (*PGRepository)(nil)

func (r *PGRepository) RecordSwipe(ctx context.Context, swipe *Swipe) error {
	if err := r.db.WithContext(ctx).Create(swipe).Error; err != nil {
		return err
	}
	return nil
}

func (r *PGRepository) HasSwiped(ctx context.Context, swiperID, targetID uuid.UUID) (bool, error) {
	var count int64
	err := r.db.WithContext(ctx).
		Model(&Swipe{}).
		Where("swiper_id = ? AND target_id = ?", swiperID, targetID).
		Count(&count).Error
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func (r *PGRepository) FindReverseSwipe(ctx context.Context, swiperID, targetID uuid.UUID, actions []string) (*Swipe, error) {
	var swipe Swipe
	err := r.db.WithContext(ctx).
		Where("swiper_id = ? AND target_id = ? AND action IN ?", swiperID, targetID, actions).
		First(&swipe).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &swipe, nil
}

func (r *PGRepository) GetDailyQuota(ctx context.Context, userID uuid.UUID, day time.Time) (*DailyQuota, error) {
	startOfDay := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	endOfDay := startOfDay.Add(24 * time.Hour)

	type result struct {
		TotalSwipes     int64
		TotalSuperlikes int64
	}

	var res result
	err := r.db.WithContext(ctx).
		Model(&Swipe{}).
		Select("COUNT(*) as total_swipes, SUM(CASE WHEN action = 'superlike' THEN 1 ELSE 0 END) as total_superlikes").
		Where("swiper_id = ? AND created_at >= ? AND created_at < ?", userID, startOfDay, endOfDay).
		Scan(&res).Error
	if err != nil {
		return nil, err
	}

	return &DailyQuota{
		Swipes:     int(res.TotalSwipes),
		Superlikes: int(res.TotalSuperlikes),
	}, nil
}

func (r *PGRepository) IncrementSwipes(ctx context.Context, userID uuid.UUID, day time.Time, isSuperlike bool) error {
	// Swipes are recorded individually; this method is a no-op placeholder for quota tracking.
	// The actual quota check is done via GetDailyQuota.
	_ = userID
	_ = day
	_ = isSuperlike
	return nil
}

func (r *PGRepository) FindMatch(ctx context.Context, userAID, userBID uuid.UUID) (*Match, error) {
	var match Match
	err := r.db.WithContext(ctx).
		Where("user_a_id = ? AND user_b_id = ?", userAID, userBID).
		First(&match).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &match, nil
}

func (r *PGRepository) CreateMatch(ctx context.Context, match *Match) error {
	return r.db.WithContext(ctx).Create(match).Error
}

func (r *PGRepository) CreateConversation(ctx context.Context, conv *Conversation) error {
	return r.db.WithContext(ctx).Create(conv).Error
}

func (r *PGRepository) GetBoost(ctx context.Context, userID uuid.UUID) (*Boost, error) {
	var boost Boost
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND expires_at > ?", userID, time.Now()).
		Order("started_at DESC").
		First(&boost).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &boost, nil
}

func (r *PGRepository) CreateBoost(ctx context.Context, boost *Boost) error {
	return r.db.WithContext(ctx).Create(boost).Error
}