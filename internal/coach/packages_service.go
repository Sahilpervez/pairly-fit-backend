package coach

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// ErrPackageNotFound is returned by UpdatePackage when the package id doesn't
// exist or isn't owned by the caller. The handler maps this to 404 — never
// 403 — per Decision D2-5.
var ErrPackageNotFound = errors.New("coach package not found")

// packagesCacheKey returns the cache key for a coach's published package list.
func packagesCacheKey(coachID uuid.UUID) string {
	return "pf:coach:packages:" + coachID.String() + ":v1"
}

// ListPublishedPackages returns a coach's published packages for any authed
// viewer. Cache-aside, CatalogTTL — see Decision D2-3.
func (s *Service) ListPublishedPackages(ctx context.Context, coachID uuid.UUID) ([]CoachPackageResponse, error) {
	key := packagesCacheKey(coachID)
	var cached []CoachPackageResponse
	if found, _ := s.cache.GetJSON(ctx, key, &cached); found {
		return cached, nil
	}

	pkgs, err := s.pkgRepo.ListPublished(ctx, coachID)
	if err != nil {
		return nil, fmt.Errorf("listing published packages: %w", err)
	}
	resp := make([]CoachPackageResponse, len(pkgs))
	for i := range pkgs {
		resp[i] = pkgs[i].ToResponse()
	}
	_ = s.cache.SetJSON(ctx, key, resp, s.catalogTTL)
	return resp, nil
}

// ListMyPackages returns all of a coach's own packages, published or not.
// Never cached — see Decision D2-3.
func (s *Service) ListMyPackages(ctx context.Context, coachID uuid.UUID) ([]CoachPackageResponse, error) {
	pkgs, err := s.pkgRepo.ListByCoach(ctx, coachID)
	if err != nil {
		return nil, fmt.Errorf("listing my packages: %w", err)
	}
	resp := make([]CoachPackageResponse, len(pkgs))
	for i := range pkgs {
		resp[i] = pkgs[i].ToResponse()
	}
	return resp, nil
}

// CreatePackage creates a new (unpublished by default) package for coachID
// and invalidates the published-catalog cache.
func (s *Service) CreatePackage(ctx context.Context, coachID uuid.UUID, req CreateCoachPackageRequest) (CoachPackageResponse, error) {
	p := &CoachPackage{
		ID:               uuid.New(),
		CoachID:          coachID,
		Name:             req.Name,
		Description:      req.Description,
		PriceCents:       req.PriceCents,
		SessionsPerMonth: req.SessionsPerMonth,
		IsPublished:      false,
	}
	if err := s.pkgRepo.CreatePackage(ctx, p); err != nil {
		return CoachPackageResponse{}, fmt.Errorf("creating package: %w", err)
	}
	_ = s.cache.Del(ctx, packagesCacheKey(coachID))
	return p.ToResponse(), nil
}

// UpdatePackage applies a partial update scoped to (packageID, coachID).
// Returns ErrPackageNotFound — 404, not 403 — when the id doesn't exist or
// belongs to a different coach. See Decision D2-5.
func (s *Service) UpdatePackage(ctx context.Context, coachID, packageID uuid.UUID, req UpdateCoachPackageRequest) (CoachPackageResponse, error) {
	updates := map[string]any{"updated_at": time.Now()}
	if req.Name != nil {
		updates["name"] = *req.Name
	}
	if req.Description != nil {
		updates["description"] = *req.Description
	}
	if req.PriceCents != nil {
		updates["price_cents"] = *req.PriceCents
	}
	if req.SessionsPerMonth != nil {
		updates["sessions_per_month"] = *req.SessionsPerMonth
	}
	if req.IsPublished != nil {
		updates["is_published"] = *req.IsPublished
	}

	p, err := s.pkgRepo.UpdateOwned(ctx, packageID, coachID, updates)
	if err != nil {
		return CoachPackageResponse{}, fmt.Errorf("updating package: %w", err)
	}
	if p == nil {
		return CoachPackageResponse{}, ErrPackageNotFound
	}
	_ = s.cache.Del(ctx, packagesCacheKey(coachID))
	return p.ToResponse(), nil
}

// DeletePackage is idempotent — 204 regardless of whether a row existed. The
// SQL WHERE clause scopes the delete to (packageID, coachID), so it can never
// affect another coach's row. See Decision D2-5.
func (s *Service) DeletePackage(ctx context.Context, coachID, packageID uuid.UUID) error {
	if err := s.pkgRepo.DeleteOwned(ctx, packageID, coachID); err != nil {
		return fmt.Errorf("deleting package: %w", err)
	}
	_ = s.cache.Del(ctx, packagesCacheKey(coachID))
	return nil
}
