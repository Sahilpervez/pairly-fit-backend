package admin

import (
	"context"
	"errors"

	"github.com/google/uuid"
)

var ErrNotFound = errors.New("not found")

type AdminRepository interface {
	ListUsers(ctx context.Context, q string, limit, offset int) ([]UserListItem, int64, error)
	BanUser(ctx context.Context, userID uuid.UUID) error
	UnbanUser(ctx context.Context, userID uuid.UUID) error
	ListReports(ctx context.Context, status string, limit, offset int) ([]ReportListItem, int64, error)
	ResolveReport(ctx context.Context, reportID uuid.UUID, status string) error
}

var _ AdminRepository = (*PGRepository)(nil)

type Service struct {
	repo AdminRepository
}

func NewService(repo AdminRepository) *Service {
	return &Service{repo: repo}
}

func (s *Service) ListUsers(ctx context.Context, q string, limit, offset int) ([]UserListItem, int64, error) {
	return s.repo.ListUsers(ctx, q, limit, offset)
}

func (s *Service) BanUser(ctx context.Context, userID uuid.UUID) error {
	return s.repo.BanUser(ctx, userID)
}

func (s *Service) UnbanUser(ctx context.Context, userID uuid.UUID) error {
	return s.repo.UnbanUser(ctx, userID)
}

func (s *Service) ListReports(ctx context.Context, status string, limit, offset int) ([]ReportListItem, int64, error) {
	return s.repo.ListReports(ctx, status, limit, offset)
}

func (s *Service) ResolveReport(ctx context.Context, reportID uuid.UUID, status string) error {
	return s.repo.ResolveReport(ctx, reportID, status)
}