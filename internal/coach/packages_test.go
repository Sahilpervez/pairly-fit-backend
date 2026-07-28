package coach

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakePackageRepo is a configurable, counting PackageRepository fake.
type fakePackageRepo struct {
	published    []CoachPackage
	all          []CoachPackage
	createCalled bool
	updateResult *CoachPackage // nil ⇒ UpdateOwned returns (nil, nil): not-found/not-owned
	deleteCalled bool
}

func (f *fakePackageRepo) ListPublished(context.Context, uuid.UUID) ([]CoachPackage, error) {
	return f.published, nil
}
func (f *fakePackageRepo) ListByCoach(context.Context, uuid.UUID) ([]CoachPackage, error) {
	return f.all, nil
}
func (f *fakePackageRepo) CreatePackage(_ context.Context, p *CoachPackage) error {
	f.createCalled = true
	return nil
}
func (f *fakePackageRepo) UpdateOwned(context.Context, uuid.UUID, uuid.UUID, map[string]any) (*CoachPackage, error) {
	return f.updateResult, nil
}
func (f *fakePackageRepo) DeleteOwned(context.Context, uuid.UUID, uuid.UUID) error {
	f.deleteCalled = true
	return nil
}

func newPackagesTestSvc(pkgRepo PackageRepository, c *cachetest.FakeCache) *Service {
	return NewService(&countingCoachRepo{}, &stubCoachUserRepo{}, &stubRatingSource{}, slog.Default(), c, 5*time.Minute, pkgRepo)
}

// withAuthContext injects userID/userRole into every request, mirroring
// discovery/handler_test.go's pattern for bypassing middleware.RequireAuth in tests.
func withAuthContext(userID uuid.UUID, role domain.Role) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set("userID", userID.String())
		c.Set("userRole", role)
		c.Next()
	}
}

func newPackagesRouter(svc ServiceI, userID uuid.UUID, role domain.Role) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(withAuthContext(userID, role))
	rg := r.Group("/api/v1")
	NewHandler(svc).Register(rg)
	return r
}

func TestListCoachPackages_PublishedOnly(t *testing.T) {
	coachID := uuid.New()
	fc := cachetest.NewFakeCache()
	repo := &fakePackageRepo{published: []CoachPackage{{ID: uuid.New(), CoachID: coachID, Name: "Starter", IsPublished: true}}}
	svc := newPackagesTestSvc(repo, fc)
	r := newPackagesRouter(svc, uuid.New(), domain.RoleUser)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/coaches/"+coachID.String()+"/packages", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var body struct {
		Data []CoachPackageResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Len(t, body.Data, 1)
	assert.True(t, body.Data[0].IsPublished)
}

func TestListMyPackages_ForbiddenForNonCoach(t *testing.T) {
	svc := newPackagesTestSvc(&fakePackageRepo{}, cachetest.NewFakeCache())
	r := newPackagesRouter(svc, uuid.New(), domain.RoleUser)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/coaches/me/packages", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusForbidden, w.Code)
}

func TestUpdatePackage_NotOwned_404NotForbidden(t *testing.T) {
	coachID := uuid.New()
	repo := &fakePackageRepo{updateResult: nil} // simulates nonexistent OR not-owned
	svc := newPackagesTestSvc(repo, cachetest.NewFakeCache())
	r := newPackagesRouter(svc, coachID, domain.RoleCoach)

	body := `{"name":"Renamed"}`
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/coaches/me/packages/"+uuid.New().String(), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusNotFound, w.Code, "must be 404, never 403, when unowned or nonexistent")
}

func TestUpdatePackage_Owned_200(t *testing.T) {
	coachID := uuid.New()
	pkgID := uuid.New()
	repo := &fakePackageRepo{updateResult: &CoachPackage{ID: pkgID, CoachID: coachID, Name: "Renamed", SessionsPerMonth: 4}}
	svc := newPackagesTestSvc(repo, cachetest.NewFakeCache())
	r := newPackagesRouter(svc, coachID, domain.RoleCoach)

	body := `{"name":"Renamed"}`
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/coaches/me/packages/"+pkgID.String(), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
}

func TestCreatePackage_InvalidatesCache(t *testing.T) {
	coachID := uuid.New()
	fc := cachetest.NewFakeCache()
	repo := &fakePackageRepo{}
	svc := newPackagesTestSvc(repo, fc)

	// Prime the cache.
	_, err := svc.ListPublishedPackages(context.Background(), coachID)
	require.NoError(t, err)

	_, err = svc.CreatePackage(context.Background(), coachID, CreateCoachPackageRequest{
		Name: "New Package", SessionsPerMonth: 4,
	})
	require.NoError(t, err)

	assert.True(t, repo.createCalled)
	assert.Contains(t, fc.Dels, packagesCacheKey(coachID))
}

func TestDeletePackage_AlwaysNoContent(t *testing.T) {
	coachID := uuid.New()
	repo := &fakePackageRepo{}
	svc := newPackagesTestSvc(repo, cachetest.NewFakeCache())
	r := newPackagesRouter(svc, coachID, domain.RoleCoach)

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/coaches/me/packages/"+uuid.New().String(), nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusNoContent, w.Code)
	assert.True(t, repo.deleteCalled)
}
