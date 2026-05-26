package admin

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

var ErrNotFound = errors.New("not found")

// OutboxEnqueuer is the consumer-local interface for admin.Service.
// Satisfied structurally by *outbox.StubEnqueuer (B1) and *outbox.Service (B2+).
type OutboxEnqueuer interface {
	Enqueue(ctx context.Context, tx *gorm.DB, eventType string, aggregateID uuid.UUID, payload any) error
}

type AdminRepository interface {
	ListUsers(ctx context.Context, q string, limit, offset int) ([]UserListItem, int64, error)
	BanUser(ctx context.Context, userID uuid.UUID) error
	UnbanUser(ctx context.Context, userID uuid.UUID) error
	DeleteUser(ctx context.Context, adminID, targetID uuid.UUID, reason string, outbox OutboxEnqueuer) error
	ListReports(ctx context.Context, status string, limit, offset int) ([]ReportListItem, int64, error)
	ResolveReport(ctx context.Context, reportID uuid.UUID, status string) error
}

var _ AdminRepository = (*PGRepository)(nil)

type Service struct {
	repo   AdminRepository
	outbox OutboxEnqueuer
}

func NewService(repo AdminRepository, outbox OutboxEnqueuer) *Service {
	return &Service{repo: repo, outbox: outbox}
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

// DeleteUser soft-deletes a user on behalf of an admin.
// Writes an audit log entry and enqueues user.delete (no-op B1; real B2).
// Same soft-delete semantics as user.Service.DeleteAccount.
func (s *Service) DeleteUser(ctx context.Context, adminID, targetID uuid.UUID, reason string) error {
	return s.repo.DeleteUser(ctx, adminID, targetID, reason, s.outbox)
}

func (s *Service) ListReports(ctx context.Context, status string, limit, offset int) ([]ReportListItem, int64, error) {
	return s.repo.ListReports(ctx, status, limit, offset)
}

func (s *Service) ResolveReport(ctx context.Context, reportID uuid.UUID, status string) error {
	return s.repo.ResolveReport(ctx, reportID, status)
}