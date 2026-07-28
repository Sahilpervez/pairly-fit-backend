package discovery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"sort"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/mmcloughlin/geohash"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/platform/cache"
	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
)

var (
	ErrQuotaExceeded   = errors.New("daily swipe quota exceeded")
	ErrAlreadySwiped   = errors.New("already swiped on this user")
	ErrSelfSwipe       = errors.New("cannot swipe on yourself")
	// ErrNoActiveBoost is the *status* error: the caller asked about a boost
	// they do not have. ActivateBoost used to return it for the exact opposite
	// situation (a boost already running) — see GAPS #11.
	ErrNoActiveBoost = errors.New("no active boost")
	// ErrBoostAlreadyActive is returned when a boost is already running.
	ErrBoostAlreadyActive = errors.New("a boost is already active")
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

// OutboxEnqueuer is the consumer-local interface for enqueueing outbox events
// atomically within an existing database transaction.
// *outbox.Service satisfies this interface structurally.
type OutboxEnqueuer interface {
	Enqueue(ctx context.Context, tx *gorm.DB, eventType string, aggregateID uuid.UUID, payload any) error
}

// Service handles discovery business logic.
type Service struct {
	repo      DiscoveryRepository
	userRepo  UserRepository
	matchRepo MatchNotifier
	enqueuer  OutboxEnqueuer
	cfg       *config.Config
	cache     cache.Cache
	feedTTL   time.Duration
	sfGroup   singleflight.Group
}

// NewService creates a new discovery Service.
func NewService(
	repo      DiscoveryRepository,
	userRepo  UserRepository,
	matchRepo MatchNotifier,
	enqueuer  OutboxEnqueuer,
	cfg       *config.Config,
	c         cache.Cache,
) *Service {
	return &Service{
		repo:      repo,
		userRepo:  userRepo,
		matchRepo: matchRepo,
		enqueuer:  enqueuer,
		cfg:       cfg,
		cache:     c,
		feedTTL:   cfg.Cache.FeedTTL,
	}
}

// GetFeed returns discovery cards filtered by location, age, interests, and pagination.
func (s *Service) GetFeed(ctx context.Context, viewerID uuid.UUID, params FeedParams) ([]DiscoveryCard, error) {
	key := feedKey(viewerID, params)

	// Fast path — stays OUTSIDE Do.
	var cached []DiscoveryCard
	if found, _ := s.cache.GetJSON(ctx, key, &cached); found {
		return cached, nil
	}

	// Miss path — coalesce concurrent identical-key misses so only one goroutine
	// runs the expensive Postgres load; all concurrent waiters share the result.
	val, err, _ := s.sfGroup.Do(key, func() (any, error) {
		// Double-check: a previous leader may have populated the cache while this
		// goroutine was queued behind the in-flight lock.
		var dc []DiscoveryCard
		if found, _ := s.cache.GetJSON(ctx, key, &dc); found {
			return dc, nil
		}

		viewer, err := s.userRepo.FindUserByID(ctx, viewerID)
		if err != nil {
			if !errors.Is(err, ErrProfileNotFound) {
				return nil, err
			}
			// A profile-less viewer still gets a non-empty feed: synthesize a minimal
			// viewer so buildFeedCards' Tier-3 fallback returns global candidates.
			viewer = &UserProfile{ID: viewerID}
		}

		centerHash := ""
		if viewer.Geohash != nil && *viewer.Geohash != "" {
			centerHash = *viewer.Geohash
		} else if viewer.Lat != nil && viewer.Lng != nil {
			centerHash = geohash.EncodeWithPrecision(*viewer.Lat, *viewer.Lng, 5)
		}

		var neighbors []string
		if centerHash != "" {
			neighbors = getNeighborHashes(centerHash)
		}

		// Get boosted user IDs.
		boostedIDs, err := s.getBoostedUserIDs(ctx)
		if err != nil {
			return nil, err
		}

		cards, err := s.buildFeedCards(ctx, viewer, neighbors, params, boostedIDs)
		if err != nil {
			return nil, err
		}

		_ = s.cache.SetJSON(ctx, key, cards, s.feedTTL)
		return cards, nil
	})
	if err != nil {
		return nil, err
	}
	return val.([]DiscoveryCard), nil
}

// feedKey builds a stable cache key for a viewerID + FeedParams combination.
// Interests are sorted before hashing so that order variations produce the same key.
func feedKey(viewerID uuid.UUID, params FeedParams) string {
	h := fnv.New32a()
	_, _ = fmt.Fprintf(h, "r=%.4f;min=%s;max=%s;c=%s;l=%d;",
		params.RadiusKm, intPtrKey(params.MinAge), intPtrKey(params.MaxAge), params.Cursor, params.Limit)
	interests := make([]string, len(params.Interests))
	copy(interests, params.Interests)
	sort.Strings(interests)
	for _, i := range interests {
		_, _ = fmt.Fprintf(h, "i=%s;", i)
	}
	return fmt.Sprintf("pf:discovery:feed:%s:%x:v1", viewerID.String(), h.Sum32())
}

// intPtrKey renders a *int for the feed cache key by VALUE, not by pointer
// address. Using %v on a *int formats the address, which differs across
// requests with identical filters — making age-filtered feeds never cache-hit
// (and, in the worst case, collide on a reused address). "nil" marks an unset
// bound and can never collide with a real integer value.
func intPtrKey(p *int) string {
	if p == nil {
		return "nil"
	}
	return strconv.Itoa(*p)
}

func (s *Service) getBoostedUserIDs(ctx context.Context) ([]uuid.UUID, error) {
	return s.repo.GetActiveBoostedUserIDs(ctx)
}

// buildFeedCards assembles the discovery feed via a 3-tier fallback so the
// viewer is never given an empty deck when any discoverable user exists:
//   - Tier 1: candidates in the viewer's 9-cell geohash neighborhood,
//     honoring caller filters (age, women-only-when-applicable).
//   - Tier 2: when Tier 1 is short, drop the geohash filter (global) but
//     keep user-provided filters.
//   - Tier 3: floor for remote/unfiltered cases — drop user-provided
//     filters too. Safety filters (self / already-swiped / banned /
//     deleted / discoverable / onboarded) are NEVER relaxed.
//
// Boosted users are promoted to the front via a stable Go-side sort.
func (s *Service) buildFeedCards(ctx context.Context, viewer *UserProfile, hashes []string, params FeedParams, boostedIDs []uuid.UUID) ([]DiscoveryCard, error) {
	limit := params.Limit
	if limit <= 0 {
		limit = 20
	}

	womenOnly := viewer.WomenOnlyMode && viewer.VerifiedGender == string(domain.GenderFemale)
	boostedSet := make(map[uuid.UUID]struct{}, len(boostedIDs))
	for _, id := range boostedIDs {
		boostedSet[id] = struct{}{}
	}

	cards := make([]DiscoveryCard, 0, limit)
	seen := make(map[uuid.UUID]struct{}, limit)

	// Tier 1 — local (skipped when viewer has no geohash).
	if len(hashes) > 0 {
		rows, err := s.repo.ListCandidates(ctx, viewer.ID, CandidateQuery{
			Hashes: hashes, MinAge: params.MinAge, MaxAge: params.MaxAge,
			WomenOnly: womenOnly, Limit: limit,
		})
		if err != nil {
			return nil, err
		}
		appendCandidateCards(&cards, seen, rows, viewer, boostedSet, limit)
	}

	// Tier 2 — global, preserving caller filters.
	if len(cards) < limit {
		rows, err := s.repo.ListCandidates(ctx, viewer.ID, CandidateQuery{
			MinAge: params.MinAge, MaxAge: params.MaxAge,
			WomenOnly: womenOnly, Limit: limit * 2,
		})
		if err != nil {
			return nil, err
		}
		appendCandidateCards(&cards, seen, rows, viewer, boostedSet, limit)
	}

	// Tier 3 — never-empty floor: drop caller filters, keep only safety filters.
	if len(cards) == 0 {
		rows, err := s.repo.ListCandidates(ctx, viewer.ID, CandidateQuery{Limit: limit})
		if err != nil {
			return nil, err
		}
		appendCandidateCards(&cards, seen, rows, viewer, boostedSet, limit)
	}

	// Stable promotion: boosted candidates first; relative order otherwise preserved.
	sort.SliceStable(cards, func(i, j int) bool { return cards[i].IsBoosted && !cards[j].IsBoosted })
	return cards, nil
}

// appendCandidateCards projects CandidateRow → DiscoveryCard and appends up to
// limit, deduping against the shared seen set so the 3 tiers can be chained
// without surfacing the same user twice.
func appendCandidateCards(cards *[]DiscoveryCard, seen map[uuid.UUID]struct{}, rows []CandidateRow, viewer *UserProfile, boostedSet map[uuid.UUID]struct{}, limit int) {
	for _, row := range rows {
		if len(*cards) >= limit {
			return
		}
		if _, ok := seen[row.UserID]; ok {
			continue
		}
		seen[row.UserID] = struct{}{}

		card := DiscoveryCard{
			UserID:       row.UserID,
			Age:          calcAge(row.Birthdate),
			FitnessLevel: row.FitnessLevel,
			Interests:    []string{},
			Photos:       []string{},
			DistanceKm:   haversineKm(viewer.Lat, viewer.Lng, row.Lat, row.Lng),
		}
		if row.DisplayName != nil {
			card.Name = *row.DisplayName
		}
		if row.Bio != nil {
			card.Bio = *row.Bio
		}
		if row.PhotoURL != nil && *row.PhotoURL != "" {
			card.Photos = []string{*row.PhotoURL}
		}
		if _, boosted := boostedSet[row.UserID]; boosted {
			card.IsBoosted = true
		}
		*cards = append(*cards, card)
	}
}

// haversineKm returns the great-circle distance in kilometres between two
// (lat,lng) points; returns 0 when either side is missing coordinates.
func haversineKm(viewLat, viewLng, candLat, candLng *float64) float64 {
	if viewLat == nil || viewLng == nil || candLat == nil || candLng == nil {
		return 0
	}
	const earthRadiusKm = 6371.0
	lat1 := *viewLat * math.Pi / 180
	lat2 := *candLat * math.Pi / 180
	dLat := (*candLat - *viewLat) * math.Pi / 180
	dLng := (*candLng - *viewLng) * math.Pi / 180
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1)*math.Cos(lat2)*math.Sin(dLng/2)*math.Sin(dLng/2)
	c := 2 * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
	return earthRadiusKm * c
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

	isSuperlike := req.Action == "superlike"
	allowed, _, err := s.repo.TryConsumeQuota(ctx, swiperID, isSuperlike)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrQuotaExceeded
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

			// Allocate conversation_id before the transaction so the same UUID
			// is stored on the match row AND used in the Supabase provisioning
			// payload sent by the outbox worker.
			convID := uuid.New()
			match := &Match{
				ID:             uuid.New(),
				UserAID:        userAID,
				UserBID:        userBID,
				ConversationID: &convID,
			}

			if s.enqueuer != nil {
				// Transactional path: match (with conversation_id set) + outbox
				// event all commit atomically.
				if err := s.repo.CreateMatchWithOutbox(
					ctx, match, convID, s.enqueuer, userAID, userBID,
				); err != nil {
					return nil, err
				}
			} else {
				// Soft-fail path: no enqueuer injected (e.g. tests that don't
				// need outbox). Fall back to match-only create.
				if err := s.repo.CreateMatch(ctx, match); err != nil {
					return nil, err
				}
			}

			if s.matchRepo != nil {
				_ = s.matchRepo.NotifyMatch(ctx, swiperID, req.TargetID, match.ID)
			}

			return &SwipeResponse{Matched: true, MatchID: &match.ID, ConversationID: &convID}, nil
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
		return ErrBoostAlreadyActive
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

// WhoLikedMe returns the users who liked (or superliked) the viewer and whom
// the viewer has not swiped on yet — i.e. pending inbound likes, not matches.
//
// Premium-only: a free viewer gets ErrPremiumRequired, not an empty list, so
// the client can show the upsell instead of "nobody likes you". Distance is
// populated the same way as the feed when both sides have coordinates.
func (s *Service) WhoLikedMe(ctx context.Context, userID uuid.UUID) ([]DiscoveryCard, error) {
	viewer, err := s.userRepo.FindUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, ErrProfileNotFound) {
			// No profile means no premium subscription to check against, and
			// the upsell is still the right answer.
			return nil, ErrPremiumRequired
		}
		return nil, err
	}
	if !viewer.IsPremium {
		return nil, ErrPremiumRequired
	}

	rows, err := s.repo.ListLikedBy(ctx, userID, whoLikedMeLimit)
	if err != nil {
		return nil, err
	}

	cards := make([]DiscoveryCard, 0, len(rows))
	seen := make(map[uuid.UUID]struct{}, len(rows))
	appendCandidateCards(&cards, seen, rows, viewer, nil, whoLikedMeLimit)
	return cards, nil
}

// whoLikedMeLimit caps the inbound-likes list; the screen is a finite stack,
// not an infinite feed.
const whoLikedMeLimit = 50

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

