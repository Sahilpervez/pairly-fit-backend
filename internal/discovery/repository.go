package discovery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/lib/pq"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/outbox"
	"gorm.io/gorm"
)

// DiscoveryRepository defines data access for discovery operations.
type DiscoveryRepository interface {
	RecordSwipe(ctx context.Context, swipe *Swipe) error
	HasSwiped(ctx context.Context, swiperID, targetID uuid.UUID) (bool, error)
	FindReverseSwipe(ctx context.Context, swiperID, targetID uuid.UUID, actions []string) (*Swipe, error)
	FindMatch(ctx context.Context, userAID, userBID uuid.UUID) (*Match, error)
	CreateMatch(ctx context.Context, match *Match) error
	// CreateMatchWithOutbox inserts the match row and an outbox event atomically
	// in a single gorm transaction. The match must have ConversationID set before
	// calling this method. convID is the pre-allocated conversation UUID shared by
	// the match row and the Supabase provisioning payload.
	// userAID and userBID are the canonically-ordered participant IDs.
	CreateMatchWithOutbox(
		ctx context.Context,
		match *Match,
		convID uuid.UUID,
		enqueuer OutboxEnqueuer,
		userAID uuid.UUID,
		userBID uuid.UUID,
	) error
	// TryConsumeQuota atomically checks and consumes quota for the swipe path.
	// In the PGRepository stub, this returns (true, &DailyQuota{IsPremium: true}, nil).
	// Production behavior is provided by discoveryQuotaAdapter in cmd/api/main.go.
	TryConsumeQuota(ctx context.Context, userID uuid.UUID, isSuperlike bool) (allowed bool, quota *DailyQuota, err error)
	GetBoost(ctx context.Context, userID uuid.UUID) (*Boost, error)
	CreateBoost(ctx context.Context, boost *Boost) error
	ListCandidates(ctx context.Context, viewerID uuid.UUID, q CandidateQuery) ([]CandidateRow, error)
	// ListLikedBy returns profiles of users who liked/superliked viewerID and
	// whom viewerID has not swiped on yet (so matches, which require a
	// reciprocal swipe, are excluded by construction). Powers WhoLikedMe.
	ListLikedBy(ctx context.Context, viewerID uuid.UUID, limit int) ([]CandidateRow, error)
	GetActiveBoostedUserIDs(ctx context.Context) ([]uuid.UUID, error)
}

// CandidateQuery holds filters for the discovery candidate query.
// An empty Hashes slice means no geohash filter (global search).
type CandidateQuery struct {
	Hashes    []string
	MinAge    *int
	MaxAge    *int
	WomenOnly bool
	Limit     int
}

// CandidateRow is one row returned by ListCandidates.
type CandidateRow struct {
	UserID       uuid.UUID  `gorm:"column:user_id"`
	DisplayName  *string    `gorm:"column:display_name"`
	Bio          *string    `gorm:"column:bio"`
	Birthdate    *time.Time `gorm:"column:birthdate"`
	Lat          *float64   `gorm:"column:lat"`
	Lng          *float64   `gorm:"column:lng"`
	FitnessLevel string     `gorm:"column:fitness_level"`
	PhotoURL     *string    `gorm:"column:photo_url"`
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

// RecordSwipe inserts a swipe row. swipes has UNIQUE(swiper_id, target_id), so
// a duplicate is a race between two concurrent identical swipes (the common
// double-tap case) — both can pass the HasSwiped read, and only one insert
// wins. Translating pg 23505 to ErrAlreadySwiped turns the loser into a 409
// instead of a 500 (GAPS #6). The quota unit the loser burned is not refunded;
// losing one swipe on a double-tap is acceptable, a duplicate row is not.
func (r *PGRepository) RecordSwipe(ctx context.Context, swipe *Swipe) error {
	if err := r.db.WithContext(ctx).Create(swipe).Error; err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrAlreadySwiped
		}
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

// TryConsumeQuota is a stub on PGRepository. Production always uses discoveryQuotaAdapter.
// Return premium=true so any test that hits this path is always allowed.
func (r *PGRepository) TryConsumeQuota(_ context.Context, _ uuid.UUID, _ bool) (bool, *DailyQuota, error) {
	return true, &DailyQuota{IsPremium: true}, nil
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

// GetActiveBoostedUserIDs returns the user IDs of every currently-active boost.
func (r *PGRepository) GetActiveBoostedUserIDs(ctx context.Context) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	if err := r.db.WithContext(ctx).
		Table("boosts").
		Where("expires_at > ?", time.Now()).
		Pluck("user_id", &ids).Error; err != nil {
		return nil, fmt.Errorf("getting boosted user ids: %w", err)
	}
	return ids, nil
}

// CreateMatchWithOutbox inserts the match row (with ConversationID already set)
// and a conversation.create.dm outbox event atomically in one gorm transaction.
// convID must be pre-allocated by the caller and match match.ConversationID so
// the same UUID is used for both the matches row and the Supabase conversation
// provisioned by the outbox worker.
func (r *PGRepository) CreateMatchWithOutbox(
	ctx context.Context,
	match *Match,
	convID uuid.UUID,
	enqueuer OutboxEnqueuer,
	userAID uuid.UUID,
	userBID uuid.UUID,
) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 1. Insert match row (ConversationID is already set on the struct).
		if err := tx.Create(match).Error; err != nil {
			return err
		}
		// 2. Enqueue conversation.create.dm atomically.
		return enqueuer.Enqueue(ctx, tx, "conversation.create.dm", convID,
			outbox.ConversationCreateDMPayload{
				ConversationID: convID,
				MatchID:        match.ID,
				UserAID:        userAID,
				UserBID:        userBID,
				CreatedAt:      time.Now().UTC(),
			})
	})
}

// ListCandidates returns discoverable, non-banned, not-self, not-already-swiped
// candidate profiles. With Hashes set, results are scoped to those geohash cells;
// with Hashes empty, the query is global (used by the service's fallback tiers).
// Pulls the primary photo via a LATERAL join to avoid N+1.
func (r *PGRepository) ListCandidates(ctx context.Context, viewerID uuid.UUID, q CandidateQuery) ([]CandidateRow, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 20
	}

	query := r.db.WithContext(ctx).
		Table("profiles p").
		Select("p.user_id, p.display_name, p.bio, p.birthdate, p.lat, p.lng, p.fitness_level, ph.url AS photo_url").
		Joins("JOIN users u ON u.id = p.user_id").
		Joins("LEFT JOIN LATERAL (SELECT url FROM photos WHERE user_id = p.user_id ORDER BY is_primary DESC, position ASC LIMIT 1) ph ON true").
		Where("u.is_banned = false AND u.deleted_at IS NULL").
		Where("p.is_discoverable = true AND p.onboarding_completed = true").
		Where("p.user_id <> ?", viewerID).
		Where("p.user_id NOT IN (?)",
			r.db.Table("swipes").Select("target_id").Where("swiper_id = ?", viewerID))

	if len(q.Hashes) > 0 {
		query = query.Where("p.location_geohash = ANY(?)", pq.Array(q.Hashes))
	}
	if q.MinAge != nil {
		// To be at least MinAge years old: birthdate <= today minus MinAge years.
		query = query.Where("p.birthdate <= ?", time.Now().AddDate(-*q.MinAge, 0, 0))
	}
	if q.MaxAge != nil {
		// To be at most MaxAge years old: birthdate > today minus (MaxAge+1) years.
		query = query.Where("p.birthdate > ?", time.Now().AddDate(-(*q.MaxAge+1), 0, 0))
	}
	if q.WomenOnly {
		query = query.Where("p.women_only_mode = true AND u.verified_gender = ?",
			string(domain.GenderFemale))
	}

	query = query.Order("u.last_seen_at DESC NULLS LAST, p.created_at DESC").Limit(limit)

	var rows []CandidateRow
	if err := query.Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("listing candidates: %w", err)
	}
	return rows, nil
}

// ListLikedBy returns the profiles of users whose like/superlike on viewerID is
// still unanswered. The NOT IN (viewer's swipes) clause is what keeps existing
// matches out: a match only exists once the viewer has swiped back.
func (r *PGRepository) ListLikedBy(ctx context.Context, viewerID uuid.UUID, limit int) ([]CandidateRow, error) {
	if limit <= 0 {
		limit = 20
	}

	var rows []CandidateRow
	err := r.db.WithContext(ctx).
		Table("swipes s").
		Select("p.user_id, p.display_name, p.bio, p.birthdate, p.lat, p.lng, p.fitness_level, ph.url AS photo_url").
		Joins("JOIN profiles p ON p.user_id = s.swiper_id").
		Joins("JOIN users u ON u.id = p.user_id").
		Joins("LEFT JOIN LATERAL (SELECT url FROM photos WHERE user_id = p.user_id ORDER BY is_primary DESC, position ASC LIMIT 1) ph ON true").
		Where("s.target_id = ?", viewerID).
		Where("s.action IN ?", []string{"like", "superlike"}).
		Where("u.is_banned = false AND u.deleted_at IS NULL").
		Where("p.is_discoverable = true AND p.onboarding_completed = true").
		Where("s.swiper_id NOT IN (?)",
			r.db.Table("swipes").Select("target_id").Where("swiper_id = ?", viewerID)).
		Order("s.created_at DESC").
		Limit(limit).
		Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("listing inbound likes: %w", err)
	}
	return rows, nil
}
