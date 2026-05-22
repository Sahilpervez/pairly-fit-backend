package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/push"
	"github.com/pairly/fit-backend/internal/auth"
)

// CoachProfile maps to the coach_profiles table.
type CoachProfile struct {
	UserID          uuid.UUID      `gorm:"type:uuid;primary_key"`
	Specialties     pq.StringArray `gorm:"type:text[];column:specialties"`
	Certifications  *string        `gorm:"column:certifications"`
	SessionModes    pq.StringArray `gorm:"type:text[];column:session_modes"`
	HourlyRateCents *int           `gorm:"column:hourly_rate_cents"`
	Bio             *string    `gorm:"column:bio"`
	IsActive        bool       `gorm:"column:is_active;not null;default:true"`
	CreatedAt       time.Time  `gorm:"not null;default:now()"`
	UpdatedAt       time.Time  `gorm:"not null;default:now()"`
}

// TableName implements gorm.Tabler.
func (CoachProfile) TableName() string {
	return "coach_profiles"
}

// NutritionistProfile maps to the nutritionist_profiles table.
type NutritionistProfile struct {
	UserID          uuid.UUID      `gorm:"type:uuid;primary_key"`
	Specialties     pq.StringArray `gorm:"type:text[];column:specialties"`
	Certifications  *string        `gorm:"column:certifications"`
	PlanPriceCents  *int           `gorm:"column:plan_price_cents"`
	Bio             *string    `gorm:"column:bio"`
	IsActive        bool       `gorm:"column:is_active;not null;default:true"`
	CreatedAt       time.Time  `gorm:"not null;default:now()"`
	UpdatedAt       time.Time  `gorm:"not null;default:now()"`
}

// TableName implements gorm.Tabler.
func (NutritionistProfile) TableName() string {
	return "nutritionist_profiles"
}

// UserRepository defines user data access for upgrades.
type UserRepository interface {
	FindByID(ctx context.Context, id uuid.UUID) (*auth.User, error)
	Update(ctx context.Context, user *auth.User) error
}

// CoachRepository defines coach profile data access.
type CoachRepository interface {
	UpsertProfile(ctx context.Context, p *CoachProfile) error
}

// NutritionistRepository defines nutritionist profile data access.
type NutritionistRepository interface {
	UpsertProfile(ctx context.Context, p *NutritionistProfile) error
}

// NotificationService defines the notification interface.
type NotificationService interface {
	SendToTokens(ctx context.Context, tokens []string, payload push.PushPayload) error
}

// Service handles upgrade business logic.
type Service struct {
	repo      Repository
	userRepo  UserRepository
	coachRepo CoachRepository
	nutRepo   NutritionistRepository
	cfg       *config.Config
	notifSvc  NotificationService
	log       *slog.Logger
}

// NewService creates a new upgrade Service.
func NewService(
	repo Repository,
	userRepo UserRepository,
	coachRepo CoachRepository,
	nutRepo NutritionistRepository,
	cfg *config.Config,
	notifSvc NotificationService,
	log *slog.Logger,
) *Service {
	return &Service{
		repo:      repo,
		userRepo:  userRepo,
		coachRepo: coachRepo,
		nutRepo:   nutRepo,
		cfg:       cfg,
		notifSvc:  notifSvc,
		log:       log,
	}
}

// Submit creates or auto-approves an upgrade request.
func (s *Service) Submit(ctx context.Context, userID uuid.UUID, req SubmitUpgradeRequest) (*UpgradeStatusResponse, error) {
	certsJSON, err := json.Marshal(req.Certifications)
	if err != nil {
		return nil, fmt.Errorf("marshaling certifications: %w", err)
	}

	upgradeReq := &UpgradeRequest{
		ID:              uuid.New(),
		UserID:          userID,
		RequestedRole:   req.RequestedRole,
		Certifications:  strPtr(string(certsJSON)),
		Specialties:     pq.StringArray(req.Specialties),
		HourlyRateCents: req.HourlyRateCents,
		Status:          string(domain.UpgradePending),
	}
	if req.Bio != "" {
		upgradeReq.Bio = &req.Bio
	}

	if s.cfg.AutoApproveUpgrades {
		if err := s.executeApproval(ctx, upgradeReq, nil); err != nil {
			return nil, fmt.Errorf("auto-approving upgrade: %w", err)
		}
	} else {
		if err := s.repo.Create(ctx, upgradeReq); err != nil {
			return nil, fmt.Errorf("creating upgrade request: %w", err)
		}
	}

	return &UpgradeStatusResponse{
		ID:            upgradeReq.ID,
		Status:        upgradeReq.Status,
		RequestedRole: upgradeReq.RequestedRole,
		CreatedAt:     upgradeReq.CreatedAt,
	}, nil
}

// GetMyRequest retrieves the current user's most recent upgrade request.
func (s *Service) GetMyRequest(ctx context.Context, userID uuid.UUID) (*UpgradeStatusResponse, error) {
	req, err := s.repo.FindByUser(ctx, userID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("finding upgrade request: %w", err)
	}
	return &UpgradeStatusResponse{
		ID:            req.ID,
		Status:        req.Status,
		RequestedRole: req.RequestedRole,
		CreatedAt:     req.CreatedAt,
	}, nil
}

// AdminList returns all pending upgrade requests for admin review.
func (s *Service) AdminList(ctx context.Context, limit, offset int) ([]UpgradeRequest, error) {
	return s.repo.ListPending(ctx, limit, offset)
}

// AdminApprove approves an upgrade request and creates the appropriate profile.
func (s *Service) AdminApprove(ctx context.Context, requestID, adminID uuid.UUID) error {
	req, err := s.repo.FindByID(ctx, requestID)
	if err != nil {
		return fmt.Errorf("finding upgrade request: %w", err)
	}
	if req.Status != string(domain.UpgradePending) {
		return errors.New("upgrade request is not pending")
	}

	if err := s.executeApproval(ctx, req, &adminID); err != nil {
		return fmt.Errorf("executing approval: %w", err)
	}

	return nil
}

// executeApproval updates user role and creates the provider profile.
func (s *Service) executeApproval(ctx context.Context, req *UpgradeRequest, reviewedBy *uuid.UUID) error {
	// Update user role
	user, err := s.userRepo.FindByID(ctx, req.UserID)
	if err != nil {
		return fmt.Errorf("finding user: %w", err)
	}
	user.Role = req.RequestedRole
	if err := s.userRepo.Update(ctx, user); err != nil {
		return fmt.Errorf("updating user role: %w", err)
	}

	// Create coach or nutritionist profile
	switch req.RequestedRole {
	case string(domain.RoleCoach):
		profile := &CoachProfile{
			UserID:          req.UserID,
			Specialties:     req.Specialties,
			Certifications:  req.Certifications,
			SessionModes:    pq.StringArray{"online", "offline"},
			HourlyRateCents: req.HourlyRateCents,
			Bio:             req.Bio,
			IsActive:        true,
		}
		if err := s.coachRepo.UpsertProfile(ctx, profile); err != nil {
			return fmt.Errorf("upserting coach profile: %w", err)
		}
	case string(domain.RoleNutritionist):
		profile := &NutritionistProfile{
			UserID:         req.UserID,
			Specialties:    req.Specialties,
			Certifications: req.Certifications,
			PlanPriceCents: req.HourlyRateCents,
			Bio:            req.Bio,
			IsActive:       true,
		}
		if err := s.nutRepo.UpsertProfile(ctx, profile); err != nil {
			return fmt.Errorf("upserting nutritionist profile: %w", err)
		}
	}

	// Update status
	if err := s.repo.UpdateStatus(ctx, req.ID, string(domain.UpgradeApproved), reviewedBy, nil); err != nil {
		return fmt.Errorf("updating request status: %w", err)
	}

	return nil
}

// AdminReject rejects an upgrade request.
func (s *Service) AdminReject(ctx context.Context, requestID, adminID uuid.UUID, reason string) error {
	req, err := s.repo.FindByID(ctx, requestID)
	if err != nil {
		return fmt.Errorf("finding upgrade request: %w", err)
	}
	if req.Status != string(domain.UpgradePending) {
		return errors.New("upgrade request is not pending")
	}

	if err := s.repo.UpdateStatus(ctx, req.ID, string(domain.UpgradeRejected), &adminID, &reason); err != nil {
		return fmt.Errorf("updating status to rejected: %w", err)
	}

	return nil
}

func strPtr(s string) *string {
	return &s
}

// Compile-time interface checks
var _ ServiceI = (*Service)(nil)

type ServiceI interface {
	Submit(ctx context.Context, userID uuid.UUID, req SubmitUpgradeRequest) (*UpgradeStatusResponse, error)
	GetMyRequest(ctx context.Context, userID uuid.UUID) (*UpgradeStatusResponse, error)
	AdminList(ctx context.Context, limit, offset int) ([]UpgradeRequest, error)
	AdminApprove(ctx context.Context, requestID, adminID uuid.UUID) error
	AdminReject(ctx context.Context, requestID, adminID uuid.UUID, reason string) error
}