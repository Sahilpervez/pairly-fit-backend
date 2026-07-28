package nutritionist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/pairly/fit-backend/internal/platform/cache"
)

// Sentinel errors mapped to HTTP status at the handler edge via errors.Is.
var (
	ErrNutritionistNotFound = errors.New("nutritionist not found")
	ErrDietPlanNotFound     = errors.New("diet plan not found")
	ErrNotOwner             = errors.New("not the owning nutritionist")
	ErrAccessDenied         = errors.New("diet plan not purchased")
)

// UserInfo holds basic user info needed for nutritionist listing.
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

// BookingAccessChecker defines the booking access check interface.
type BookingAccessChecker interface {
	HasConfirmedDietPlanAccess(ctx context.Context, clientID, nutritionistID uuid.UUID) (bool, error)
}

// Service handles nutritionist business logic.
type Service struct {
	repo        Repository
	userRepo    UserRepository
	bookingRepo BookingAccessChecker
	log         *slog.Logger
	cache       cache.Cache
	catalogTTL  time.Duration
}

// NewService creates a new nutritionist Service.
func NewService(repo Repository, userRepo UserRepository, bookingRepo BookingAccessChecker, log *slog.Logger, c cache.Cache, catalogTTL time.Duration) *Service {
	return &Service{
		repo:        repo,
		userRepo:    userRepo,
		bookingRepo: bookingRepo,
		log:         log,
		cache:       c,
		catalogTTL:  catalogTTL,
	}
}

// GetProfile retrieves a nutritionist profile with user info.
func (s *Service) GetProfile(ctx context.Context, nutritionistID uuid.UUID) (*NutritionistDetailResponse, error) {
	profile, err := s.repo.GetProfile(ctx, nutritionistID)
	if err != nil {
		return nil, fmt.Errorf("getting nutritionist profile: %w", err)
	}
	if profile == nil {
		return nil, ErrNutritionistNotFound
	}

	user, uerr := s.userRepo.FindByID(ctx, nutritionistID)
	if uerr != nil {
		s.log.Warn("nutritionist detail: user lookup failed", "user_id", nutritionistID, "error", uerr)
	}

	specialties := []string(profile.Specialties)

	var certs []Cert
	if profile.Certifications != nil {
		_ = json.Unmarshal([]byte(*profile.Certifications), &certs)
	}

	bio := ""
	if profile.Bio != nil {
		bio = *profile.Bio
	}

	return &NutritionistDetailResponse{
		ID:             profile.UserID,
		UserID:         profile.UserID,
		DisplayName:    user.DisplayName,
		City:           user.City,
		PhotoURL:       user.PhotoURL,
		Specialties:    specialties,
		Certifications: certs,
		PlanPriceCents: profile.PlanPriceCents,
		Bio:            bio,
	}, nil
}

// UpdateProfile updates the nutritionist's own profile.
func (s *Service) UpdateProfile(ctx context.Context, nutritionistID uuid.UUID, req UpdateProfileRequest) error {
	certsJSON, err := json.Marshal(req.Certifications)
	if err != nil {
		return fmt.Errorf("marshaling certifications: %w", err)
	}

	profile := &NutritionistProfile{
		UserID:         nutritionistID,
		Specialties:    pq.StringArray(req.Specialties),
		Certifications: strPtr(string(certsJSON)),
		PlanPriceCents: req.PlanPriceCents,
		Bio:            strPtr(req.Bio),
		IsActive:       true,
	}

	if err := s.repo.UpsertProfile(ctx, profile); err != nil {
		return fmt.Errorf("upserting nutritionist profile: %w", err)
	}
	_ = s.cache.Del(ctx, nutritionistCatalogListKey, nutritionistDetailKey(nutritionistID))
	return nil
}

// InvalidateCatalogCache clears the cached nutritionist catalog list. Called on
// account deletion (Phase 9 A3) so a deleted nutritionist's name/city/photo
// stops being served by GET /nutritionists within one request rather than
// lingering for CatalogTTL — the A3 SQL erasure filter sits behind this cache.
func (s *Service) InvalidateCatalogCache(ctx context.Context) error {
	return s.cache.Del(ctx, nutritionistCatalogListKey)
}

// ListDietPlans returns diet plans for a nutritionist.
func (s *Service) ListDietPlans(ctx context.Context, nutritionistID uuid.UUID, includeUnpublished bool) ([]DietPlanResponse, error) {
	plans, err := s.repo.ListDietPlans(ctx, nutritionistID, !includeUnpublished)
	if err != nil {
		return nil, fmt.Errorf("listing diet plans: %w", err)
	}

	result := make([]DietPlanResponse, len(plans))
	for i, p := range plans {
		desc := ""
		if p.Description != nil {
			desc = *p.Description
		}
		contentURL := ""
		if p.ContentURL != nil {
			contentURL = *p.ContentURL
		}
		result[i] = DietPlanResponse{
			ID:             p.ID,
			NutritionistID: p.NutritionistID,
			Title:          p.Title,
			Description:    desc,
			PriceCents:     p.PriceCents,
			ContentURL:     contentURL,
			IsPublished:    p.IsPublished,
			CreatedAt:      p.CreatedAt,
		}
	}
	return result, nil
}

// ListPublishedDietPlans returns the published diet plans for a nutritionist,
// content_url omitted. 404 for an unknown nutritionist; empty slice (not 404)
// for a known nutritionist with no published plans.
func (s *Service) ListPublishedDietPlans(ctx context.Context, nutritionistID uuid.UUID) ([]PublicDietPlanResponse, error) {
	profile, err := s.repo.GetProfile(ctx, nutritionistID)
	if err != nil {
		return nil, fmt.Errorf("getting nutritionist profile: %w", err)
	}
	if profile == nil {
		return nil, ErrNutritionistNotFound
	}
	plans, err := s.repo.ListDietPlans(ctx, nutritionistID, true) // publishedOnly
	if err != nil {
		return nil, fmt.Errorf("listing published diet plans: %w", err)
	}
	out := make([]PublicDietPlanResponse, len(plans))
	for i, p := range plans {
		desc := ""
		if p.Description != nil {
			desc = *p.Description
		}
		out[i] = PublicDietPlanResponse{
			ID:             p.ID,
			NutritionistID: p.NutritionistID,
			Title:          p.Title,
			Description:    desc,
			PriceCents:     p.PriceCents,
			IsPublished:    p.IsPublished,
			CreatedAt:      p.CreatedAt,
		}
	}
	return out, nil
}

// CreateDietPlan creates a new diet plan for the nutritionist.
func (s *Service) CreateDietPlan(ctx context.Context, nutritionistID uuid.UUID, req CreateDietPlanRequest) (*DietPlanResponse, error) {
	plan := &DietPlan{
		ID:             uuid.New(),
		NutritionistID: nutritionistID,
		Title:          req.Title,
		PriceCents:     req.PriceCents,
		IsPublished:    false,
	}
	if req.Description != "" {
		plan.Description = &req.Description
	}
	if req.ContentURL != "" {
		plan.ContentURL = &req.ContentURL
	}

	if err := s.repo.CreateDietPlan(ctx, plan); err != nil {
		return nil, fmt.Errorf("creating diet plan: %w", err)
	}

	return &DietPlanResponse{
		ID:             plan.ID,
		NutritionistID: plan.NutritionistID,
		Title:          plan.Title,
		Description:    req.Description,
		PriceCents:    plan.PriceCents,
		ContentURL:     req.ContentURL,
		IsPublished:    plan.IsPublished,
		CreatedAt:      plan.CreatedAt,
	}, nil
}

// UpdateDietPlan updates an existing diet plan.
func (s *Service) UpdateDietPlan(ctx context.Context, nutritionistID uuid.UUID, planID uuid.UUID, req UpdateDietPlanRequest) (*DietPlanResponse, error) {
	plan, err := s.repo.GetDietPlan(ctx, planID)
	if err != nil {
		return nil, fmt.Errorf("getting diet plan: %w", err)
	}
	if plan == nil {
		return nil, ErrDietPlanNotFound
	}
	if plan.NutritionistID != nutritionistID {
		return nil, ErrNotOwner
	}

	if req.Title != "" {
		plan.Title = req.Title
	}
	if req.Description != "" {
		plan.Description = &req.Description
	}
	if req.PriceCents != nil {
		plan.PriceCents = *req.PriceCents
	}
	if req.ContentURL != "" {
		plan.ContentURL = &req.ContentURL
	}
	if req.IsPublished != nil {
		plan.IsPublished = *req.IsPublished
	}

	if err := s.repo.UpdateDietPlan(ctx, plan); err != nil {
		return nil, fmt.Errorf("updating diet plan: %w", err)
	}

	desc := ""
	if plan.Description != nil {
		desc = *plan.Description
	}
	contentURL := ""
	if plan.ContentURL != nil {
		contentURL = *plan.ContentURL
	}

	return &DietPlanResponse{
		ID:             plan.ID,
		NutritionistID: plan.NutritionistID,
		Title:          plan.Title,
		Description:    desc,
		PriceCents:     plan.PriceCents,
		ContentURL:     contentURL,
		IsPublished:    plan.IsPublished,
		CreatedAt:      plan.CreatedAt,
	}, nil
}

// DeleteDietPlan soft-deletes a diet plan.
func (s *Service) DeleteDietPlan(ctx context.Context, nutritionistID uuid.UUID, planID uuid.UUID) error {
	plan, err := s.repo.GetDietPlan(ctx, planID)
	if err != nil {
		return fmt.Errorf("getting diet plan: %w", err)
	}
	if plan == nil {
		return ErrDietPlanNotFound
	}
	if plan.NutritionistID != nutritionistID {
		return ErrNotOwner
	}

	if err := s.repo.DeleteDietPlan(ctx, planID); err != nil {
		return fmt.Errorf("deleting diet plan: %w", err)
	}

	return nil
}

// GetDietPlanContent returns the diet plan content if the user has access.
func (s *Service) GetDietPlanContent(ctx context.Context, userID, planID uuid.UUID) (*DietPlanResponse, error) {
	plan, err := s.repo.GetDietPlan(ctx, planID)
	if err != nil {
		return nil, fmt.Errorf("getting diet plan: %w", err)
	}
	if plan == nil {
		return nil, ErrDietPlanNotFound
	}

	// Check if user has confirmed booking for this diet plan
	hasAccess, err := s.bookingRepo.HasConfirmedDietPlanAccess(ctx, userID, plan.NutritionistID)
	if err != nil {
		return nil, fmt.Errorf("checking booking access: %w", err)
	}
	if !hasAccess {
		return nil, ErrAccessDenied
	}

	desc := ""
	if plan.Description != nil {
		desc = *plan.Description
	}
	contentURL := ""
	if plan.ContentURL != nil {
		contentURL = *plan.ContentURL
	}

	return &DietPlanResponse{
		ID:             plan.ID,
		NutritionistID: plan.NutritionistID,
		Title:          plan.Title,
		Description:    desc,
		PriceCents:     plan.PriceCents,
		ContentURL:     contentURL,
		IsPublished:    plan.IsPublished,
		CreatedAt:      plan.CreatedAt,
	}, nil
}

// ListNutritionists returns all active nutritionists, enriched best-effort with
// user display info. A failed per-row user lookup degrades that row to a
// name-less card rather than failing the whole catalog.
func (s *Service) ListNutritionists(ctx context.Context) ([]NutritionistListResponse, error) {
	var cached []NutritionistListResponse
	if found, _ := s.cache.GetJSON(ctx, nutritionistCatalogListKey, &cached); found {
		return cached, nil
	}

	rows, err := s.repo.ListNutritionists(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing nutritionists: %w", err)
	}

	result := make([]NutritionistListResponse, 0, len(rows))
	for _, row := range rows {
		specialties := []string(row.Specialties)
		bio := ""
		if row.Bio != nil {
			bio = *row.Bio
		}

		resp := NutritionistListResponse{
			ID:             row.UserID,
			UserID:         row.UserID,
			Specialties:    specialties,
			PlanPriceCents: row.PlanPriceCents,
			Bio:            bio,
		}
		if u, uerr := s.userRepo.FindByID(ctx, row.UserID); uerr == nil {
			resp.DisplayName = u.DisplayName
			resp.City = u.City
			resp.PhotoURL = u.PhotoURL
		} else {
			s.log.Warn("nutritionist list: user lookup failed", "user_id", row.UserID, "error", uerr)
		}
		result = append(result, resp)
	}
	_ = s.cache.SetJSON(ctx, nutritionistCatalogListKey, result, s.catalogTTL)
	return result, nil
}

func strPtr(s string) *string {
	return &s
}

// nutritionistCatalogListKey is the cache key for the full nutritionist list.
const nutritionistCatalogListKey = "pf:nutritionist:catalog:list:v1"

// nutritionistDetailKey returns the cache key for a single nutritionist's detail.
func nutritionistDetailKey(id uuid.UUID) string {
	return "pf:nutritionist:catalog:" + id.String() + ":v1"
}

// Compile-time interface check
var _ ServiceI = (*Service)(nil)

// ServiceI defines the interface for the nutritionist service.
type ServiceI interface {
	GetProfile(ctx context.Context, nutritionistID uuid.UUID) (*NutritionistDetailResponse, error)
	UpdateProfile(ctx context.Context, nutritionistID uuid.UUID, req UpdateProfileRequest) error
	ListDietPlans(ctx context.Context, nutritionistID uuid.UUID, includeUnpublished bool) ([]DietPlanResponse, error)
	ListPublishedDietPlans(ctx context.Context, nutritionistID uuid.UUID) ([]PublicDietPlanResponse, error)
	CreateDietPlan(ctx context.Context, nutritionistID uuid.UUID, req CreateDietPlanRequest) (*DietPlanResponse, error)
	UpdateDietPlan(ctx context.Context, nutritionistID uuid.UUID, planID uuid.UUID, req UpdateDietPlanRequest) (*DietPlanResponse, error)
	DeleteDietPlan(ctx context.Context, nutritionistID uuid.UUID, planID uuid.UUID) error
	GetDietPlanContent(ctx context.Context, userID, planID uuid.UUID) (*DietPlanResponse, error)
	ListNutritionists(ctx context.Context) ([]NutritionistListResponse, error)
}