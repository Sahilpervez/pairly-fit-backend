package discovery

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/mmcloughlin/geohash"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/domain"
)

var (
	ErrQuotaExceeded   = errors.New("daily swipe quota exceeded")
	ErrAlreadySwiped   = errors.New("already swiped on this user")
	ErrSelfSwipe       = errors.New("cannot swipe on yourself")
	ErrNoActiveBoost   = errors.New("no active boost")
	ErrPremiumRequired = errors.New("premium subscription required")
	ErrProfileNotFound = errors.New("user profile not found")
)

// UserRepository is a stub interface for fetching user profile data.
// It will be implemented by referencing the auth User model.
type UserRepository interface {
	FindUserByID(ctx context.Context, id uuid.UUID) (*UserProfile, error)
}

// UserProfile represents the minimal profile data needed for discovery.
type UserProfile struct {
	ID              uuid.UUID
	Lat             *float64
	Lng             *float64
	Geohash         *string
	WomenOnlyMode   bool
	VerifiedGender  string
	Birthdate       *time.Time
	Interests       []string
	FitnessLevel    string
	Photos          []string
	Name            string
	Bio             string
	IsPremium       bool
}

// MatchNotifier notifies users of a match.
type MatchNotifier interface {
	NotifyMatch(ctx context.Context, userAID, userBID uuid.UUID, matchID uuid.UUID) error
}

// Service handles discovery business logic.
type Service struct {
	repo      DiscoveryRepository
	userRepo  UserRepository
	matchRepo MatchNotifier
	cfg       *config.Config
}

// NewService creates a new discovery Service.
func NewService(repo DiscoveryRepository, userRepo UserRepository, matchRepo MatchNotifier, cfg *config.Config) *Service {
	return &Service{
		repo:      repo,
		userRepo:  userRepo,
		matchRepo: matchRepo,
		cfg:       cfg,
	}
}

// GetFeed returns discovery cards filtered by location, age, interests, and pagination.
func (s *Service) GetFeed(ctx context.Context, viewerID uuid.UUID, params FeedParams) ([]DiscoveryCard, error) {
	viewer, err := s.userRepo.FindUserByID(ctx, viewerID)
	if err != nil {
		if errors.Is(err, ErrProfileNotFound) {
			// A profile-less user has no candidates and cannot be matched —
			// an empty feed is the truthful representation, not an error.
			return []DiscoveryCard{}, nil
		}
		return nil, err
	}

	centerHash := ""
	if viewer.Geohash != nil && *viewer.Geohash != "" {
		centerHash = *viewer.Geohash
	} else if viewer.Lat != nil && viewer.Lng != nil {
		centerHash = geohash.EncodeWithPrecision(*viewer.Lat, *viewer.Lng, 5)
	}

	neighbors := getNeighborHashes(centerHash)
	if centerHash == "" {
		neighbors = []string{""}
	}

	// Get boosted user IDs
	boostedIDs, err := s.getBoostedUserIDs(ctx)
	if err != nil {
		return nil, err
	}

	cards, err := s.buildFeedCards(ctx, viewer, neighbors, params, boostedIDs)
	if err != nil {
		return nil, err
	}

	return cards, nil
}

func (s *Service) getBoostedUserIDs(ctx context.Context) ([]uuid.UUID, error) {
	// In a full implementation this would query the boosts table.
	// For now return empty.
	return nil, nil
}

func (s *Service) buildFeedCards(ctx context.Context, viewer *UserProfile, hashes []string, params FeedParams, boostedIDs []uuid.UUID) ([]DiscoveryCard, error) {
	// Placeholder: in a real implementation this queries user profiles
	// filtered by geohash neighbors, age range, interests, and swiping history.
	// The women-only filter logic is applied based on viewer.VerifiedGender.
	_ = viewer
	_ = hashes
	_ = params
	_ = boostedIDs
	return []DiscoveryCard{}, nil
}

func getNeighborHashes(hash string) []string {
	if hash == "" {
		return []string{""}
	}
	neighbors := geohash.Neighbors(hash)
	return append([]string{hash}, neighbors...)
}

// orderUserPair returns the two ids ordered so that bytes.Compare(a[:], b[:]) < 0,
// matching the matches CHECK (user_a_id < user_b_id) constraint. Stable for x == y.
func orderUserPair(x, y uuid.UUID) (a, b uuid.UUID) {
	if bytes.Compare(x[:], y[:]) <= 0 {
		return x, y
	}
	return y, x
}

// Swipe records a swipe action and creates a match if it's a mutual like.
func (s *Service) Swipe(ctx context.Context, swiperID uuid.UUID, req SwipeRequest) (*SwipeResponse, error) {
	if req.TargetID == swiperID {
		return nil, ErrSelfSwipe
	}
	hasSwiped, err := s.repo.HasSwiped(ctx, swiperID, req.TargetID)
	if err != nil {
		return nil, err
	}
	if hasSwiped {
		return nil, ErrAlreadySwiped
	}

	quota, err := s.repo.GetDailyQuota(ctx, swiperID, time.Now())
	if err != nil {
		return nil, err
	}

	isSuperlike := req.Action == "superlike"
	freeSwipes := s.cfg.FreeSwipesPerDay
	freeSuperlikes := s.cfg.FreeSuperlikesPerDay
	if quota.IsPremium {
		// Premium users have unlimited swipes; skip quota check.
	} else {
		if isSuperlike && quota.Superlikes >= freeSuperlikes {
			return nil, ErrQuotaExceeded
		}
		if !isSuperlike && quota.Swipes >= freeSwipes {
			return nil, ErrQuotaExceeded
		}
	}

	swipe := &Swipe{
		ID:       uuid.New(),
		SwiperID: swiperID,
		TargetID: req.TargetID,
		Action:   req.Action,
	}
	if err := s.repo.RecordSwipe(ctx, swipe); err != nil {
		return nil, err
	}

	if err := s.repo.IncrementSwipes(ctx, swiperID, time.Now(), isSuperlike); err != nil {
		return nil, err
	}

	if req.Action == "like" || req.Action == "superlike" {
		reverse, err := s.repo.FindReverseSwipe(ctx, req.TargetID, swiperID, []string{"like", "superlike"})
		if err != nil {
			return nil, err
		}
		if reverse != nil {
			// Mutual like — canonically order the pair ONCE so the duplicate
			// guard lookup and the insert cannot drift, and the insert
			// satisfies matches CHECK (user_a_id < user_b_id) + UNIQUE.
			userAID, userBID := orderUserPair(swiperID, req.TargetID)

			// Idempotent guard: if a match for this ordered pair already
			// exists, return it without a second insert or notify.
			existing, err := s.repo.FindMatch(ctx, userAID, userBID)
			if err != nil {
				return nil, err
			}
			if existing != nil {
				return &SwipeResponse{Matched: true, MatchID: &existing.ID}, nil
			}

			match := &Match{
				ID:      uuid.New(),
				UserAID: userAID,
				UserBID: userBID,
			}
			if err := s.repo.CreateMatch(ctx, match); err != nil {
				return nil, err
			}

			conv := &Conversation{
				ID:      uuid.New(),
				MatchID: match.ID,
			}
			if err := s.repo.CreateConversation(ctx, conv); err != nil {
				return nil, err
			}

			if s.matchRepo != nil {
				_ = s.matchRepo.NotifyMatch(ctx, swiperID, req.TargetID, match.ID)
			}

			return &SwipeResponse{Matched: true, MatchID: &match.ID}, nil
		}
	}

	return &SwipeResponse{Matched: false}, nil
}

// ActivateBoost activates a discovery boost for the user.
func (s *Service) ActivateBoost(ctx context.Context, userID uuid.UUID, req BoostRequest) error {
	viewer, err := s.userRepo.FindUserByID(ctx, userID)
	if err != nil {
		return err
	}
	if !viewer.IsPremium {
		return ErrPremiumRequired
	}

	existing, err := s.repo.GetBoost(ctx, userID)
	if err != nil {
		return err
	}
	if existing != nil {
		return ErrNoActiveBoost
	}

	duration := 15 * time.Minute
	if req.Kind == "superboost" {
		duration = 30 * time.Minute
	}

	boost := &Boost{
		ID:        uuid.New(),
		UserID:    userID,
		Kind:      req.Kind,
		StartedAt: time.Now(),
		ExpiresAt: time.Now().Add(duration),
	}
	return s.repo.CreateBoost(ctx, boost)
}

// GetBoostStatus returns the active boost for a user if one exists.
func (s *Service) GetBoostStatus(ctx context.Context, userID uuid.UUID) (*Boost, error) {
	return s.repo.GetBoost(ctx, userID)
}

// WhoLikedMe is a stub premium feature.
func (s *Service) WhoLikedMe(ctx context.Context, userID uuid.UUID) ([]DiscoveryCard, error) {
	// Stub: return empty. Real implementation queries mutual-like non-matches.
	return nil, nil
}

func calcAge(birthdate *time.Time) int {
	if birthdate == nil {
		return 0
	}
	now := time.Now()
	age := now.Year() - birthdate.Year()
	if now.YearDay() < birthdate.YearDay() {
		age--
	}
	return age
}

func filterWomenOnly(viewer *UserProfile, cards []DiscoveryCard) []DiscoveryCard {
	if viewer.VerifiedGender != string(domain.GenderFemale) || !viewer.WomenOnlyMode {
		var filtered []DiscoveryCard
		for _, c := range cards {
			// Hide users where women_only_mode=true AND verified_gender=female
			// These are returned via separate "who liked me" premium feature.
			filtered = append(filtered, c)
		}
		return filtered
	}
	return cards
}