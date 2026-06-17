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

// Service handles coach business logic.
type Service struct {
	repo       Repository
	userRepo   UserRepository
	log        *slog.Logger
	cache      cache.Cache
	catalogTTL time.Duration
}

// NewService creates a new coach Service.
func NewService(repo Repository, userRepo UserRepository, log *slog.Logger, c cache.Cache, catalogTTL time.Duration) *Service {
	return &Service{
		repo:       repo,
		userRepo:   userRepo,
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

	return &CoachDetailResponse{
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
	}, nil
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
func (s *Service) ListCoaches(ctx context.Context, specialty, sessionMode string, maxPrice *int) ([]CoachListResponse, error) {
	unfiltered := specialty == "" && sessionMode == "" && maxPrice == nil
	if unfiltered {
		var cached []CoachListResponse
		if found, _ := s.cache.GetJSON(ctx, coachCatalogListKey, &cached); found {
			return cached, nil
		}
	}

	profiles, err := s.repo.ListCoaches(ctx, specialty, sessionMode, maxPrice)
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
		})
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
const coachCatalogListKey = "pf:coach:catalog:list:v1"

// coachDetailKey returns the cache key for a single coach's detail.
func coachDetailKey(id uuid.UUID) string {
	return "pf:coach:catalog:" + id.String() + ":v1"
}

// Compile-time interface check
var _ ServiceI = (*Service)(nil)

// ServiceI defines the interface for the coach service.
type ServiceI interface {
	GetProfile(ctx context.Context, coachID uuid.UUID) (*CoachDetailResponse, error)
	UpdateProfile(ctx context.Context, coachID uuid.UUID, req UpdateProfileRequest) error
	SetAvailability(ctx context.Context, coachID uuid.UUID, req SetAvailabilityRequest) error
	ListCoaches(ctx context.Context, specialty, sessionMode string, maxPrice *int) ([]CoachListResponse, error)
}