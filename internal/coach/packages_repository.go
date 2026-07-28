package coach

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// PackageRepository is declared separately from Repository (Decision D2-1) so
// the two existing Repository test fakes don't need five new stub methods.
// *PGRepository (already implementing Repository in repository.go) implements
// this one too — Go interfaces are structural.
type PackageRepository interface {
	ListPublished(ctx context.Context, coachID uuid.UUID) ([]CoachPackage, error)
	ListByCoach(ctx context.Context, coachID uuid.UUID) ([]CoachPackage, error)
	CreatePackage(ctx context.Context, p *CoachPackage) error
	// UpdateOwned scopes the update to (id, coachID). Returns (nil, nil) — not
	// an error — when zero rows matched (nonexistent id or a different
	// coach's id are indistinguishable by design; see Decision D2-5).
	UpdateOwned(ctx context.Context, id, coachID uuid.UUID, updates map[string]any) (*CoachPackage, error)
	// DeleteOwned scopes the delete to (id, coachID) and never errors on zero
	// rows affected — see Decision D2-5.
	DeleteOwned(ctx context.Context, id, coachID uuid.UUID) error
}

func (r *PGRepository) ListPublished(ctx context.Context, coachID uuid.UUID) ([]CoachPackage, error) {
	var pkgs []CoachPackage
	if err := r.db.WithContext(ctx).
		Where("coach_id = ? AND is_published = true", coachID).
		Order("created_at ASC").
		Find(&pkgs).Error; err != nil {
		return nil, fmt.Errorf("listing published coach packages: %w", err)
	}
	return pkgs, nil
}

func (r *PGRepository) ListByCoach(ctx context.Context, coachID uuid.UUID) ([]CoachPackage, error) {
	var pkgs []CoachPackage
	if err := r.db.WithContext(ctx).
		Where("coach_id = ?", coachID).
		Order("created_at ASC").
		Find(&pkgs).Error; err != nil {
		return nil, fmt.Errorf("listing coach packages: %w", err)
	}
	return pkgs, nil
}

func (r *PGRepository) CreatePackage(ctx context.Context, p *CoachPackage) error {
	if err := r.db.WithContext(ctx).Create(p).Error; err != nil {
		return fmt.Errorf("creating coach package: %w", err)
	}
	return nil
}

func (r *PGRepository) UpdateOwned(ctx context.Context, id, coachID uuid.UUID, updates map[string]any) (*CoachPackage, error) {
	res := r.db.WithContext(ctx).
		Model(&CoachPackage{}).
		Where("id = ? AND coach_id = ?", id, coachID).
		Updates(updates)
	if res.Error != nil {
		return nil, fmt.Errorf("updating coach package: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return nil, nil
	}
	var p CoachPackage
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&p).Error; err != nil {
		return nil, fmt.Errorf("reloading updated coach package: %w", err)
	}
	return &p, nil
}

func (r *PGRepository) DeleteOwned(ctx context.Context, id, coachID uuid.UUID) error {
	if err := r.db.WithContext(ctx).
		Where("id = ? AND coach_id = ?", id, coachID).
		Delete(&CoachPackage{}).Error; err != nil {
		return fmt.Errorf("deleting coach package: %w", err)
	}
	return nil
}

// Compile-time interface check.
var _ PackageRepository = (*PGRepository)(nil)
