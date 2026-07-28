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

// AuthStatusInvalidator is the consumer-local interface for invalidating a
// user's cached auth-status entry after a ban, unban, or delete. Satisfied
// structurally by *authstatus.Checker. See docs/phase9-design.md §9.A/A2.
type AuthStatusInvalidator interface {
	Invalidate(ctx context.Context, userID uuid.UUID) error
}

// CatalogInvalidator clears the coach/nutritionist catalog LIST caches when an
// admin deletes a user, so a deleted coach/nutritionist stops being served by
// GET /coaches and GET /nutritionists within one request instead of after
// CatalogTTL. Cross-domain (rule #1) → injected via a main.go adapter and a
// setter (see user.CatalogInvalidator). May be nil (no-op).
type CatalogInvalidator interface {
	InvalidateCatalogs(ctx context.Context) error
}

type Service struct {
	repo               AdminRepository
	outbox             OutboxEnqueuer
	authInvalidator    AuthStatusInvalidator // may be nil (test-only guard; production always injects) — D7
	catalogInvalidator CatalogInvalidator    // may be nil; set post-construction via SetCatalogInvalidator
}

func NewService(repo AdminRepository, outbox OutboxEnqueuer, authInvalidator AuthStatusInvalidator) *Service {
	return &Service{repo: repo, outbox: outbox, authInvalidator: authInvalidator}
}

// SetCatalogInvalidator injects the cross-domain catalog-cache invalidator
// after construction. Safe to leave unset — DeleteUser nil-checks it.
func (s *Service) SetCatalogInvalidator(ci CatalogInvalidator) {
	s.catalogInvalidator = ci
}

func (s *Service) ListUsers(ctx context.Context, q string, limit, offset int) ([]UserListItem, int64, error) {
	return s.repo.ListUsers(ctx, q, limit, offset)
}

func (s *Service) BanUser(ctx context.Context, userID uuid.UUID) error {
	if err := s.repo.BanUser(ctx, userID); err != nil {
		return err
	}
	if s.authInvalidator != nil {
		_ = s.authInvalidator.Invalidate(ctx, userID)
	}
	return nil
}

func (s *Service) UnbanUser(ctx context.Context, userID uuid.UUID) error {
	if err := s.repo.UnbanUser(ctx, userID); err != nil {
		return err
	}
	// Not explicitly required by the design; added for symmetry — see D9.
	if s.authInvalidator != nil {
		_ = s.authInvalidator.Invalidate(ctx, userID)
	}
	return nil
}

// DeleteUser soft-deletes a user on behalf of an admin.
// Writes an audit log entry and enqueues user.delete (no-op B1; real B2).
// Same soft-delete semantics as user.Service.DeleteAccount.
func (s *Service) DeleteUser(ctx context.Context, adminID, targetID uuid.UUID, reason string) error {
	if err := s.repo.DeleteUser(ctx, adminID, targetID, reason, s.outbox); err != nil {
		return err
	}
	if s.authInvalidator != nil {
		_ = s.authInvalidator.Invalidate(ctx, targetID)
	}
	// A3: purge the catalog LIST caches so an admin-deleted coach/nutritionist
	// stops appearing in GET /coaches and GET /nutritionists within one request
	// (the SQL erasure filter sits behind those caches). Best-effort.
	if s.catalogInvalidator != nil {
		_ = s.catalogInvalidator.InvalidateCatalogs(ctx)
	}
	return nil
}

func (s *Service) ListReports(ctx context.Context, status string, limit, offset int) ([]ReportListItem, int64, error) {
	return s.repo.ListReports(ctx, status, limit, offset)
}

func (s *Service) ResolveReport(ctx context.Context, reportID uuid.UUID, status string) error {
	return s.repo.ResolveReport(ctx, reportID, status)
}