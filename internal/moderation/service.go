package moderation

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// Service handles moderation business logic.
type Service struct {
	repo ModerationRepository
}

// NewService creates a new moderation Service.
func NewService(repo ModerationRepository) *Service {
	return &Service{repo: repo}
}

// ReportUser creates a report against a user.
func (s *Service) ReportUser(ctx context.Context, reporterID, targetUserID uuid.UUID, reason string, details *string) error {
	rep := &Report{
		ID:           uuid.New(),
		ReporterID:   reporterID,
		TargetUserID: targetUserID,
		Reason:       reason,
		Details:      details,
		Status:       "open",
	}
	if err := s.repo.CreateReport(ctx, rep); err != nil {
		return fmt.Errorf("creating report: %w", err)
	}
	return nil
}

// BlockUser creates a block and removes any active matches between the two users.
func (s *Service) BlockUser(ctx context.Context, blockerID, blockedID uuid.UUID) error {
	if err := s.repo.Block(ctx, blockerID, blockedID); err != nil {
		return fmt.Errorf("blocking user: %w", err)
	}
	if err := s.repo.RemoveMatchesBetween(ctx, blockerID, blockedID); err != nil {
		return fmt.Errorf("removing matches: %w", err)
	}
	return nil
}

// UnblockUser removes a block relationship.
func (s *Service) UnblockUser(ctx context.Context, blockerID, blockedID uuid.UUID) error {
	if err := s.repo.Unblock(ctx, blockerID, blockedID); err != nil {
		return fmt.Errorf("unblocking user: %w", err)
	}
	return nil
}

// GetBlocks returns all blocked user IDs for a user.
func (s *Service) GetBlocks(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, error) {
	return s.repo.GetBlocks(ctx, userID)
}