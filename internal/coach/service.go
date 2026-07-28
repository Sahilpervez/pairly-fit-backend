package coach

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/pairly/fit-backend/internal/platform/cache"
)

// UserInfo holds basic user info needed for coach listing.
type UserInfo struct {
	ID          uuid.UUID
	DisplayName string
	City        string
	PhotoURL    string
}

// UserRepository defines user data access.
type UserRepository interface {
	FindByID(ctx context.Context, id uuid.UUID) (UserInfo, error)
}

// RatingAgg is one coach's aggregate rating.
type RatingAgg struct {
	Avg   float64
	Count int
}

// RatingSource supplies aggregate ratings per coach. Satisfied structurally
// by *booking.PGRepository via an adapter in cmd/api/main.go (booking's
// RatingAgg type differs, so an adapter maps it to coach.RatingAgg).
type RatingSource interface {
	RatingsForCoaches(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]RatingAgg, error)
}

// Service handles coach business logic.
type Service struct {
	repo       Repository
	pkgRepo    PackageRepository // Phase 9 D2 — separate interface, see packages_repository.go
	userRepo   UserRepository
	ratings    RatingSource
	log        *slog.Logger
	cache      cache.Cache
	catalogTTL time.Duration
}

// NewService creates a new coach Service.
func NewService(repo Repository, userRepo UserRepository, ratings RatingSource, log *slog.Logger, c cache.Cache, catalogTTL time.Duration, pkgRepo PackageRepository) *Service {
	return &Service{
		repo:       repo,
		pkgRepo:    pkgRepo,
		userRepo:   userRepo,
		ratings:    ratings,
		log:        log,
		cache:      c,
		catalogTTL: catalogTTL,
	}
}

// GetProfile retrieves a coach profile with user info.
func (s *Service) GetProfile(ctx context.Context, coachID uuid.UUID) (*CoachDetailResponse, error) {
	profile, err := s.repo.GetProfile(ctx, coachID)
	if err != nil {
		return nil, fmt.Errorf("getting coach profile: %w", err)
	}
	if profile == nil {
		return nil, nil
	}

	user, uerr := s.userRepo.FindByID(ctx, coachID)
	if uerr != nil {
		s.log.Warn("coach detail: user lookup failed", "user_id", coachID, "error", uerr)
	}

	slots, _ := s.repo.GetAvailability(ctx, coachID)

	specialties := []string(profile.Specialties)
	sessionModes := []string(profile.SessionModes)

	var certs []Cert
	if profile.Certifications != nil {
		_ = json.Unmarshal([]byte(*profile.Certifications), &certs)
	}

	availability := make([]AvailabilitySlot, len(slots))
	for i, slot := range slots {
		tz := slot.Tz
		if tz == "" {
			tz = "UTC"
		}
		availability[i] = AvailabilitySlot{
			Weekday:   slot.Weekday,
			StartTime: slot.StartTime,
			EndTime:   slot.EndTime,
			Tz:        tz,
		}
	}

	bio := ""
	if profile.Bio != nil {
		bio = *profile.Bio
	}

	resp := &CoachDetailResponse{
		ID:              profile.UserID,
		UserID:          profile.UserID,
		DisplayName:     user.DisplayName,
		City:            user.City,
		PhotoURL:        user.PhotoURL,
		Specialties:     specialties,
		Certifications:  certs,
		SessionModes:    sessionModes,
		HourlyRateCents: profile.HourlyRateCents,
		Bio:             bio,
		Availability:    availability,
	}

	// Batched ratings lookup (single element); fail-open.
	if ratings, rerr := s.ratings.RatingsForCoaches(ctx, []uuid.UUID{coachID}); rerr == nil {
		if agg, ok := ratings[coachID]; ok {
			avg, cnt := agg.Avg, agg.Count
			resp.RatingAvg, resp.RatingCount = &avg, &cnt
		}
	} else {
		s.log.Warn("coach detail: ratings lookup failed", "coach_id", coachID, "error", rerr)
	}

	return resp, nil
}

// UpdateProfile updates the coach's own profile.
func (s *Service) UpdateProfile(ctx context.Context, coachID uuid.UUID, req UpdateProfileRequest) error {
	certsJSON, err := json.Marshal(req.Certifications)
	if err != nil {
		return fmt.Errorf("marshaling certifications: %w", err)
	}

	profile := &CoachProfile{
		UserID:          coachID,
		Specialties:     pq.StringArray(req.Specialties),
		Certifications:  strPtr(string(certsJSON)),
		SessionModes:    pq.StringArray(req.SessionModes),
		HourlyRateCents: req.HourlyRateCents,
		Bio:             strPtr(req.Bio),
		IsActive:        true,
	}

	if err := s.repo.UpsertProfile(ctx, profile); err != nil {
		return fmt.Errorf("upserting coach profile: %w", err)
	}
	_ = s.cache.Del(ctx, coachCatalogListKey, coachDetailKey(coachID))
	return nil
}

// InvalidateCatalogCache clears the cached coach catalog list. Called on
// account deletion (Phase 9 A3) so a deleted coach's name/city/photo stops
// being served by GET /coaches within one request rather than lingering for
// CatalogTTL — the A3 SQL erasure filter sits behind this cache, so without
// this the list re-leaks deleted-user PII for the whole TTL window.
func (s *Service) InvalidateCatalogCache(ctx context.Context) error {
	return s.cache.Del(ctx, coachCatalogListKey)
}

// SetAvailability replaces the coach's availability slots.
func (s *Service) SetAvailability(ctx context.Context, coachID uuid.UUID, req SetAvailabilityRequest) error {
	slots := make([]CoachAvailability, len(req.Slots))
	for i, slot := range req.Slots {
		tz := slot.Tz
		if tz == "" {
			tz = "UTC"
		}
		slots[i] = CoachAvailability{
			ID:        uuid.New(),
			CoachID:   coachID,
			Weekday:   slot.Weekday,
			StartTime: slot.StartTime,
			EndTime:   slot.EndTime,
			Tz:        tz,
		}
	}

	if err := s.repo.SetAvailability(ctx, coachID, slots); err != nil {
		return fmt.Errorf("setting availability: %w", err)
	}

	return nil
}

// ListCoaches returns a list of coaches matching the given filters.
// Only the unfiltered (empty specialty, sessionMode, and nil maxPrice) result is
// cached. Filtered requests always bypass the cache to avoid key-space explosion.
func (s *Service) ListCoaches(ctx context.Context, specialty, sessionMode string, maxPrice *int, limit, offset int) ([]CoachListResponse, error) {
	// Only the default first page (no filters, default window) is cache-served.
	unfiltered := specialty == "" && sessionMode == "" && maxPrice == nil && limit == 20 && offset == 0
	if unfiltered {
		var cached []CoachListResponse
		if found, _ := s.cache.GetJSON(ctx, coachCatalogListKey, &cached); found {
			return cached, nil
		}
	}

	profiles, err := s.repo.ListCoaches(ctx, specialty, sessionMode, maxPrice, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("listing coaches: %w", err)
	}

	result := make([]CoachListResponse, 0, len(profiles))
	for _, p := range profiles {
		user, _ := s.userRepo.FindByID(ctx, p.UserID)

		specialties := []string(p.Specialties)
		sessionModes := []string(p.SessionModes)

		bio := ""
		if p.Bio != nil {
			bio = *p.Bio
		}

		var certs []Cert
		if p.Certifications != nil {
			_ = json.Unmarshal([]byte(*p.Certifications), &certs)
		}

		result = append(result, CoachListResponse{
			ID:              p.UserID,
			UserID:          p.UserID,
			DisplayName:     user.DisplayName,
			City:            user.City,
			PhotoURL:        user.PhotoURL,
			Specialties:     specialties,
			SessionModes:    sessionModes,
			HourlyRateCents: p.HourlyRateCents,
			Bio:             bio,
			IsCertified:     len(certs) > 0,
		})
	}

	// Batched ratings lookup; fail-open (ratings are decorative — never 5xx).
	ids := make([]uuid.UUID, len(result))
	for i := range result {
		ids[i] = result[i].UserID
	}
	ratings, rerr := s.ratings.RatingsForCoaches(ctx, ids)
	if rerr != nil {
		s.log.Warn("coach list: ratings lookup failed; serving without ratings", "error", rerr)
		ratings = nil
	}
	for i := range result {
		if agg, ok := ratings[result[i].UserID]; ok {
			avg, cnt := agg.Avg, agg.Count
			result[i].RatingAvg, result[i].RatingCount = &avg, &cnt
		}
	}

	if unfiltered {
		_ = s.cache.SetJSON(ctx, coachCatalogListKey, result, s.catalogTTL)
	}
	return result, nil
}

func strPtr(s string) *string {
	return &s
}

// coachCatalogListKey is the cache key for the full, unfiltered coach list.
const coachCatalogListKey = "pf:coach:catalog:list:v2"

// coachDetailKey returns the cache key for a single coach's detail.
func coachDetailKey(id uuid.UUID) string {
	return "pf:coach:catalog:" + id.String() + ":v2"
}

// Compile-time interface check
var _ ServiceI = (*Service)(nil)

// ServiceI defines the interface for the coach service.
type ServiceI interface {
	GetProfile(ctx context.Context, coachID uuid.UUID) (*CoachDetailResponse, error)
	UpdateProfile(ctx context.Context, coachID uuid.UUID, req UpdateProfileRequest) error
	SetAvailability(ctx context.Context, coachID uuid.UUID, req SetAvailabilityRequest) error
	ListCoaches(ctx context.Context, specialty, sessionMode string, maxPrice *int, limit, offset int) ([]CoachListResponse, error)
	ListPublishedPackages(ctx context.Context, coachID uuid.UUID) ([]CoachPackageResponse, error)
	ListMyPackages(ctx context.Context, coachID uuid.UUID) ([]CoachPackageResponse, error)
	CreatePackage(ctx context.Context, coachID uuid.UUID, req CreateCoachPackageRequest) (CoachPackageResponse, error)
	UpdatePackage(ctx context.Context, coachID, packageID uuid.UUID, req UpdateCoachPackageRequest) (CoachPackageResponse, error)
	DeletePackage(ctx context.Context, coachID, packageID uuid.UUID) error
}