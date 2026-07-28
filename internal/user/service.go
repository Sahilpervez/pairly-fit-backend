package user

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/platform/cache"
	"github.com/pairly/fit-backend/internal/platform/geo"
	"github.com/pairly/fit-backend/internal/storage"
	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
)

var (
	ErrForbidden          = errors.New("forbidden")
	ErrInvalidContentType = errors.New("unsupported content type")
	ErrPhotoLimitReached  = errors.New("maximum of 6 photos allowed")
)

var photoContentTypeExtensions = map[string]string{
	"image/jpeg": "jpg",
	"image/png":  "png",
	"image/webp": "webp",
}

const (
	profilePhotoPresignTTL        = time.Hour
	profilePhotoPresignTTLSeconds = 3600
)

// OutboxEnqueuer is the consumer-local interface for user.Service.
// Satisfied structurally by *outbox.StubEnqueuer (B1) and *outbox.Service (B2+).
type OutboxEnqueuer interface {
	Enqueue(ctx context.Context, tx *gorm.DB, eventType string, aggregateID uuid.UUID, payload any) error
}

// AuthStatusInvalidator is the consumer-local interface for invalidating a
// user's cached auth-status entry after DeleteAccount. Satisfied structurally
// by *authstatus.Checker (internal/platform/authstatus) — no adapter struct
// needed; main.go passes the same *authstatus.Checker used by
// middleware.RequireAuth. See docs/phase9-design.md §9.A/A2.
type AuthStatusInvalidator interface {
	Invalidate(ctx context.Context, userID uuid.UUID) error
}

// CatalogInvalidator clears the coach/nutritionist catalog LIST caches on
// account deletion. Those caches sit in front of the A3 SQL erasure filter, so
// without invalidation GET /coaches and GET /nutritionists re-leak a deleted
// user's name/photo for up to CatalogTTL. Cross-domain (rule #1), so it is
// injected via a main.go adapter — and via a SETTER, not the constructor,
// because userSvc is built before nutritionistSvc in main.go (the same
// boot-order remedy the design prescribes for D3). May be nil (no-op).
type CatalogInvalidator interface {
	InvalidateCatalogs(ctx context.Context) error
}

// Service handles user profile business logic.
type Service struct {
	repo               UserRepository
	storage            storage.BlobStore
	cfg                *config.Config
	outbox             OutboxEnqueuer
	cache              cache.Cache
	authInvalidator    AuthStatusInvalidator // may be nil (test-only guard; production always injects) — D7
	catalogInvalidator CatalogInvalidator    // may be nil; set post-construction via SetCatalogInvalidator
	profileTTL         time.Duration
	sfGroup            singleflight.Group
}

// SetCatalogInvalidator injects the cross-domain catalog-cache invalidator
// after construction (see CatalogInvalidator for why it is not a constructor
// param). Safe to leave unset — DeleteAccount nil-checks it.
func (s *Service) SetCatalogInvalidator(ci CatalogInvalidator) {
	s.catalogInvalidator = ci
}

// NewService creates a new user Service.
func NewService(repo UserRepository, storage storage.BlobStore, cfg *config.Config, outbox OutboxEnqueuer, c cache.Cache, authInvalidator AuthStatusInvalidator) *Service {
	return &Service{
		repo:            repo,
		storage:         storage,
		cfg:             cfg,
		outbox:          outbox,
		cache:           c,
		authInvalidator: authInvalidator,
		profileTTL:      cfg.Cache.ProfileTTL,
	}
}

// GetProfile returns the full profile for the authenticated user.
func (s *Service) GetProfile(ctx context.Context, userID uuid.UUID, verifiedGender string) (*ProfileResponse, error) {
	key := profileKey(userID)

	// Fast path — stays OUTSIDE Do, stamps verifiedGender on hit.
	var cached ProfileResponse
	if found, _ := s.cache.GetJSON(ctx, key, &cached); found {
		// verifiedGender comes from the JWT claim, not the DB, so it must never
		// be stored in the cache. Stamp it onto the hit before returning.
		cached.VerifiedGender = verifiedGender
		return &cached, nil
	}

	// Miss path — coalesce concurrent identical-key misses so only one goroutine
	// runs the expensive Postgres load; all concurrent waiters share the result.
	// VerifiedGender is intentionally omitted from the cached struct and stamped
	// per-caller below via a shallow copy to prevent aliasing across waiters.
	val, err, _ := s.sfGroup.Do(key, func() (any, error) {
		// Double-check: a previous leader may have populated the cache while this
		// goroutine was queued behind the in-flight lock.
		var dc ProfileResponse
		if found, _ := s.cache.GetJSON(ctx, key, &dc); found {
			return &dc, nil
		}

		p, err := s.repo.GetProfile(ctx, userID)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return nil, ErrNotFound
			}
			return nil, fmt.Errorf("getting profile: %w", err)
		}

		photos, err := s.repo.GetPhotos(ctx, userID)
		if err != nil {
			return nil, fmt.Errorf("getting photos: %w", err)
		}

		interests, err := s.repo.GetInterests(ctx, userID)
		if err != nil {
			return nil, fmt.Errorf("getting interests: %w", err)
		}

		timings, err := s.repo.GetWorkoutTimings(ctx, userID)
		if err != nil {
			return nil, fmt.Errorf("getting workout timings: %w", err)
		}

		goals, err := s.repo.GetFitnessGoals(ctx, userID)
		if err != nil {
			return nil, fmt.Errorf("getting fitness goals: %w", err)
		}

		photoResps := make([]PhotoResponse, len(photos))
		for i, ph := range photos {
			photoResps[i] = PhotoResponse{
				ID:       ph.ID,
				URL:      ph.URL,
				Position: int(ph.Position),
			}
		}

		var displayName string
		if p.DisplayName != nil {
			displayName = *p.DisplayName
		}
		var bio string
		if p.Bio != nil {
			bio = *p.Bio
		}
		var city string
		if p.City != nil {
			city = *p.City
		}
		var country string
		if p.Country != nil {
			country = *p.Country
		}

		var age *int
		if p.Birthdate != nil {
			now := time.Now()
			ageYears := now.Year() - p.Birthdate.Year()
			if now.YearDay() < p.Birthdate.YearDay() {
				ageYears--
			}
			age = &ageYears
		}

		isPremium := domain.Role(p.FitnessLevel) == domain.RoleAdmin ||
			domain.Role(p.FitnessLevel) == domain.RoleCoach ||
			domain.Role(p.FitnessLevel) == domain.RoleNutritionist

		resp := &ProfileResponse{
			ID:             userID,
			DisplayName:    displayName,
			Age:            age,
			Bio:            bio,
			Photos:         photoResps,
			Lat:            p.Lat,
			Lng:            p.Lng,
			City:           city,
			Country:        country,
			FitnessLevel:   p.FitnessLevel,
			WomenOnlyMode:  p.WomenOnlyMode,
			Interests:      interests,
			WorkoutTimings: timings,
			FitnessGoals:   goals,
			// VerifiedGender intentionally omitted — stamped per-caller below
			// via shallow copy to prevent aliasing across concurrent waiters.
			OnboardingDone: p.OnboardingDone,
			IsPremium:      isPremium,
		}
		_ = s.cache.SetJSON(ctx, key, resp, s.profileTTL)
		return resp, nil
	})
	if err != nil {
		return nil, err
	}
	// Shallow copy per caller so each goroutine gets its own struct to stamp.
	// All slice fields (Photos, Interests, WorkoutTimings, FitnessGoals) are
	// read-only after construction — the handler marshals them without mutation.
	resp := val.(*ProfileResponse)
	result := *resp
	result.VerifiedGender = verifiedGender
	return &result, nil
}

// GetPublicProfile returns the public view of another user's profile.
func (s *Service) GetPublicProfile(ctx context.Context, viewerID, targetID uuid.UUID) (*PublicProfileResponse, error) {
	return s.repo.GetPublicProfile(ctx, viewerID, targetID)
}

// UpdateProfile updates the user's profile.
func (s *Service) UpdateProfile(ctx context.Context, userID uuid.UUID, req *OnboardingProfileRequest) error {
	p := &Profile{
		UserID: userID,
	}
	if req.DisplayName != nil {
		p.DisplayName = req.DisplayName
	}
	if req.Birthdate != nil {
		t, err := time.Parse("2006-01-02", *req.Birthdate)
		if err != nil {
			return fmt.Errorf("parsing birthdate: %w", err)
		}
		p.Birthdate = &t
	}
	if req.Bio != nil {
		p.Bio = req.Bio
	}
	if req.FitnessLevel != nil {
		p.FitnessLevel = *req.FitnessLevel
	}
	p.UpdatedAt = time.Now()

	if err := s.repo.UpsertProfile(ctx, p); err != nil {
		return fmt.Errorf("upserting profile: %w", err)
	}
	_ = s.cache.Del(ctx, profileKey(userID))
	return nil
}

// SetLocation updates the user's location.
func (s *Service) SetLocation(ctx context.Context, userID uuid.UUID, lat, lng float64) error {
	hash := geo.Encode(lat, lng)
	if err := s.repo.SetLocation(ctx, userID, lat, lng, hash); err != nil {
		return fmt.Errorf("setting location: %w", err)
	}
	_ = s.cache.Del(ctx, profileKey(userID))
	return nil
}

// SetWomenOnlyMode updates the women's only mode flag.
func (s *Service) SetWomenOnlyMode(ctx context.Context, userID uuid.UUID, enabled bool) error {
	if enabled {
		verifiedGender, err := s.repo.GetVerifiedGender(ctx, userID)
		if err != nil {
			return fmt.Errorf("getting verified gender: %w", err)
		}
		if verifiedGender != string(domain.GenderFemale) {
			return ErrForbidden
		}
	}
	if err := s.repo.SetWomenOnlyMode(ctx, userID, enabled); err != nil {
		return fmt.Errorf("setting women_only_mode: %w", err)
	}
	_ = s.cache.Del(ctx, profileKey(userID))
	return nil
}

// AddPhoto adds a new photo for the user (max 6).
func (s *Service) AddPhoto(ctx context.Context, userID uuid.UUID, url string, position int) error {
	photos, err := s.repo.GetPhotos(ctx, userID)
	if err != nil {
		return fmt.Errorf("getting photos: %w", err)
	}
	if len(photos) >= 6 {
		return ErrPhotoLimitReached
	}

	photo := &Photo{
		ID:       uuid.New(),
		UserID:   userID,
		URL:      url,
		Position: int16(position),
	}
	if err := s.repo.AddPhoto(ctx, photo); err != nil {
		return fmt.Errorf("adding photo: %w", err)
	}
	_ = s.cache.Del(ctx, profileKey(userID))
	return nil
}

// PresignPhotoUpload returns a presigned upload grant for a new profile photo.
func (s *Service) PresignPhotoUpload(
	ctx context.Context,
	userID uuid.UUID,
	contentType string,
) (*PhotoPresignResponse, error) {
	ext, ok := photoContentTypeExtensions[contentType]
	if !ok {
		return nil, ErrInvalidContentType
	}

	photos, err := s.repo.GetPhotos(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("getting photos: %w", err)
	}
	if len(photos) >= 6 {
		return nil, ErrPhotoLimitReached
	}

	key := fmt.Sprintf("profile-photos/%s/%s.%s", userID, uuid.New(), ext)
	res, err := s.storage.PresignedUpload(ctx, key, contentType, profilePhotoPresignTTL)
	if err != nil {
		return nil, fmt.Errorf("presigning photo upload: %w", err)
	}

	return &PhotoPresignResponse{
		UploadURL: res.URL,
		PublicURL: s.storage.PublicURL(key),
		Key:       key,
		ExpiresIn: profilePhotoPresignTTLSeconds,
	}, nil
}

// DeletePhoto removes a photo.
func (s *Service) DeletePhoto(ctx context.Context, photoID, userID uuid.UUID) error {
	if err := s.repo.DeletePhoto(ctx, photoID, userID); err != nil {
		return fmt.Errorf("deleting photo: %w", err)
	}
	_ = s.cache.Del(ctx, profileKey(userID))
	return nil
}

// ReorderPhotos updates photo positions.
func (s *Service) ReorderPhotos(ctx context.Context, userID uuid.UUID, positions map[uuid.UUID]int) error {
	if err := s.repo.ReorderPhotos(ctx, userID, positions); err != nil {
		return fmt.Errorf("reordering photos: %w", err)
	}
	_ = s.cache.Del(ctx, profileKey(userID))
	return nil
}

// SetInterests replaces all interests for the user.
func (s *Service) SetInterests(ctx context.Context, userID uuid.UUID, interestIDs []uuid.UUID) error {
	if err := s.repo.SetInterests(ctx, userID, interestIDs); err != nil {
		return fmt.Errorf("setting interests: %w", err)
	}
	_ = s.cache.Del(ctx, profileKey(userID))
	return nil
}

// SetWorkoutTimings replaces all workout timings for the user.
func (s *Service) SetWorkoutTimings(ctx context.Context, userID uuid.UUID, slots []string) error {
	if err := s.repo.SetWorkoutTimings(ctx, userID, slots); err != nil {
		return fmt.Errorf("setting workout timings: %w", err)
	}
	_ = s.cache.Del(ctx, profileKey(userID))
	return nil
}

// SetFitnessGoals replaces all fitness goals for the user.
func (s *Service) SetFitnessGoals(ctx context.Context, userID uuid.UUID, goals []string) error {
	if err := s.repo.SetFitnessGoals(ctx, userID, goals); err != nil {
		return fmt.Errorf("setting fitness goals: %w", err)
	}
	_ = s.cache.Del(ctx, profileKey(userID))
	return nil
}

// CompleteOnboarding marks the onboarding as done.
func (s *Service) CompleteOnboarding(ctx context.Context, userID uuid.UUID) error {
	if err := s.repo.CompleteOnboarding(ctx, userID); err != nil {
		return fmt.Errorf("completing onboarding: %w", err)
	}
	_ = s.cache.Del(ctx, profileKey(userID))
	return nil
}

// GetInterestsAll returns all seed interests.
func (s *Service) GetInterestsAll(ctx context.Context) ([]InterestResponse, error) {
	interests, err := s.repo.GetInterestsAll(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]InterestResponse, len(interests))
	for i, it := range interests {
		out[i] = InterestResponse{
			ID:       it.ID,
			Slug:     it.Slug,
			Label:    it.Label,
			Category: it.Category,
		}
	}
	return out, nil
}

// profileKey returns the cache key for a user's profile.
func profileKey(id uuid.UUID) string {
	return "pf:user:profile:" + id.String() + ":v2"
}

// DeleteAccount soft-deletes the user account for App Store / Play Store compliance.
// In a single GORM transaction:
//  1. Sets users.deleted_at = NOW()
//  2. Nulls email and phone (frees partial-unique indexes so the address can be re-used on re-signup)
//  3. Revokes all active refresh tokens for the user
//  4. Enqueues a user.delete outbox event (no-op in B1; real in B2)
//
// Idempotent: calling this on an already-deleted user returns nil.
//
// The outbox event mirrors the soft-delete into Supabase chat_users (B2).
// Hard-delete cascade across Supabase is deferred — see docs/supabase-chat-deferred-features.md
// "Account deletion cascade across Supabase".
func (s *Service) DeleteAccount(ctx context.Context, userID uuid.UUID) error {
	if err := s.repo.DeleteAccount(ctx, userID, s.outbox); err != nil {
		return err
	}
	// Soft-delete mutates the profile (deleted_at, nulled email/phone) so the
	// cached ProfileResponse is now stale; invalidate it like every other write.
	// Idempotent re-deletes harmlessly Del an already-absent key.
	_ = s.cache.Del(ctx, profileKey(userID))
	// A2: invalidate the cached auth-status entry so RequireAuth rejects this
	// account immediately rather than waiting out the 5m "active" TTL.
	// Best-effort, matching the cache.Del above — a failure here just means
	// the stale entry expires naturally within 5m, not a security hole.
	if s.authInvalidator != nil {
		_ = s.authInvalidator.Invalidate(ctx, userID)
	}
	// A3: purge the coach/nutritionist catalog LIST caches so a deleted user
	// stops appearing in GET /coaches and GET /nutritionists within one request
	// instead of after CatalogTTL (the SQL erasure filter sits behind them).
	// Best-effort — a failure just means the leak persists until the TTL lapses.
	if s.catalogInvalidator != nil {
		_ = s.catalogInvalidator.InvalidateCatalogs(ctx)
	}
	return nil
}
