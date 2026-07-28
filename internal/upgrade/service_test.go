package upgrade

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/auth"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- fakes -------------------------------------------------------------------

type fakeUpgradeRepo struct {
	created      []*UpgradeRequest
	findByIDFn   func(ctx context.Context, id uuid.UUID) (*UpgradeRequest, error)
	findByUserFn func(ctx context.Context, userID uuid.UUID) (*UpgradeRequest, error)

	statusUpdates []statusUpdate
}

type statusUpdate struct {
	id         uuid.UUID
	status     string
	reviewedBy *uuid.UUID
	reason     *string
}

func (r *fakeUpgradeRepo) Create(_ context.Context, req *UpgradeRequest) error {
	r.created = append(r.created, req)
	return nil
}

func (r *fakeUpgradeRepo) FindByUser(ctx context.Context, userID uuid.UUID) (*UpgradeRequest, error) {
	if r.findByUserFn != nil {
		return r.findByUserFn(ctx, userID)
	}
	return nil, ErrNotFound
}

func (r *fakeUpgradeRepo) FindByID(ctx context.Context, id uuid.UUID) (*UpgradeRequest, error) {
	if r.findByIDFn != nil {
		return r.findByIDFn(ctx, id)
	}
	return nil, ErrNotFound
}

func (r *fakeUpgradeRepo) ListPending(_ context.Context, _, _ int) ([]UpgradeRequest, error) {
	return nil, nil
}

func (r *fakeUpgradeRepo) UpdateStatus(_ context.Context, id uuid.UUID, status string, reviewedBy *uuid.UUID, reason *string) error {
	r.statusUpdates = append(r.statusUpdates, statusUpdate{id, status, reviewedBy, reason})
	return nil
}

var _ Repository = (*fakeUpgradeRepo)(nil)

type fakeUserRepo struct {
	user    *auth.User
	updated *auth.User
}

func (r *fakeUserRepo) FindByID(_ context.Context, _ uuid.UUID) (*auth.User, error) {
	return r.user, nil
}

func (r *fakeUserRepo) Update(_ context.Context, u *auth.User) error {
	r.updated = u
	return nil
}

type fakeCoachRepo struct{ upserted *CoachProfile }

func (r *fakeCoachRepo) UpsertProfile(_ context.Context, p *CoachProfile) error {
	r.upserted = p
	return nil
}

type fakeNutRepo struct{ upserted *NutritionistProfile }

func (r *fakeNutRepo) UpsertProfile(_ context.Context, p *NutritionistProfile) error {
	r.upserted = p
	return nil
}

func testSvc(t *testing.T, repo Repository, userRepo UserRepository, coach CoachRepository, nut NutritionistRepository, autoApprove bool) *Service {
	t.Helper()
	cfg := &config.Config{}
	cfg.AutoApproveUpgrades = autoApprove
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewService(repo, userRepo, coach, nut, cfg, nil, log)
}

func pendingRequest(userID uuid.UUID, role string) *UpgradeRequest {
	rate := 5000
	return &UpgradeRequest{
		ID:              uuid.New(),
		UserID:          userID,
		RequestedRole:   role,
		Specialties:     []string{"strength"},
		HourlyRateCents: &rate,
		Status:          string(domain.UpgradePending),
	}
}

// --- Submit ------------------------------------------------------------------

func TestSubmit_WithoutAutoApprove_StaysPending(t *testing.T) {
	repo := &fakeUpgradeRepo{}
	userRepo := &fakeUserRepo{user: &auth.User{ID: uuid.New(), Role: string(domain.RoleUser)}}
	svc := testSvc(t, repo, userRepo, &fakeCoachRepo{}, &fakeNutRepo{}, false)

	userID := uuid.New()
	resp, err := svc.Submit(context.Background(), userID, SubmitUpgradeRequest{
		RequestedRole: string(domain.RoleCoach),
		Specialties:   []string{"strength"},
		Bio:           "10 years coaching",
	})
	require.NoError(t, err)

	assert.Equal(t, string(domain.UpgradePending), resp.Status)
	require.Len(t, repo.created, 1)
	assert.Equal(t, userID, repo.created[0].UserID)
	assert.Nil(t, userRepo.updated, "a pending request must not change the user's role")
	assert.Empty(t, repo.statusUpdates)
}

// TestSubmit_CertificationsStoredAsJSON pins the wire shape of the
// certifications column: it is a JSON-encoded list, not a Go-formatted slice.
func TestSubmit_CertificationsStoredAsJSON(t *testing.T) {
	repo := &fakeUpgradeRepo{}
	svc := testSvc(t, repo, &fakeUserRepo{}, &fakeCoachRepo{}, &fakeNutRepo{}, false)

	_, err := svc.Submit(context.Background(), uuid.New(), SubmitUpgradeRequest{
		RequestedRole:  string(domain.RoleCoach),
		Certifications: []Cert{{Name: "NASM-CPT", URL: "https://example.test/c", IssuedAt: "2024-01-01"}},
	})
	require.NoError(t, err)

	require.Len(t, repo.created, 1)
	require.NotNil(t, repo.created[0].Certifications)

	var certs []Cert
	require.NoError(t, json.Unmarshal([]byte(*repo.created[0].Certifications), &certs))
	require.Len(t, certs, 1)
	assert.Equal(t, "NASM-CPT", certs[0].Name)
}

func TestSubmit_AutoApprove_PromotesImmediately(t *testing.T) {
	userID := uuid.New()
	repo := &fakeUpgradeRepo{}
	userRepo := &fakeUserRepo{user: &auth.User{ID: userID, Role: string(domain.RoleUser)}}
	coachRepo := &fakeCoachRepo{}
	svc := testSvc(t, repo, userRepo, coachRepo, &fakeNutRepo{}, true)

	_, err := svc.Submit(context.Background(), userID, SubmitUpgradeRequest{
		RequestedRole: string(domain.RoleCoach),
		Specialties:   []string{"mobility"},
	})
	require.NoError(t, err)

	require.NotNil(t, userRepo.updated)
	assert.Equal(t, string(domain.RoleCoach), userRepo.updated.Role)
	require.NotNil(t, coachRepo.upserted)
	assert.True(t, coachRepo.upserted.IsActive)
	require.Len(t, repo.statusUpdates, 1)
	assert.Equal(t, string(domain.UpgradeApproved), repo.statusUpdates[0].status)
	assert.Nil(t, repo.statusUpdates[0].reviewedBy, "an auto-approval has no human reviewer")
	assert.Empty(t, repo.created, "auto-approval writes through executeApproval, not Create")
}

// --- AdminApprove / AdminReject ---------------------------------------------

func TestAdminApprove_Coach_SetsRoleAndProfile(t *testing.T) {
	userID, adminID := uuid.New(), uuid.New()
	req := pendingRequest(userID, string(domain.RoleCoach))

	repo := &fakeUpgradeRepo{findByIDFn: func(_ context.Context, _ uuid.UUID) (*UpgradeRequest, error) { return req, nil }}
	userRepo := &fakeUserRepo{user: &auth.User{ID: userID, Role: string(domain.RoleUser)}}
	coachRepo := &fakeCoachRepo{}
	svc := testSvc(t, repo, userRepo, coachRepo, &fakeNutRepo{}, false)

	require.NoError(t, svc.AdminApprove(context.Background(), req.ID, adminID))

	assert.Equal(t, string(domain.RoleCoach), userRepo.updated.Role)
	require.NotNil(t, coachRepo.upserted)
	assert.Equal(t, userID, coachRepo.upserted.UserID)
	assert.Equal(t, req.HourlyRateCents, coachRepo.upserted.HourlyRateCents)
	require.Len(t, repo.statusUpdates, 1)
	assert.Equal(t, string(domain.UpgradeApproved), repo.statusUpdates[0].status)
	require.NotNil(t, repo.statusUpdates[0].reviewedBy)
	assert.Equal(t, adminID, *repo.statusUpdates[0].reviewedBy)
}

// TestAdminApprove_Nutritionist_MapsRateToPlanPrice pins the field rename: the
// request carries hourly_rate_cents, but a nutritionist profile stores it as
// plan_price_cents.
func TestAdminApprove_Nutritionist_MapsRateToPlanPrice(t *testing.T) {
	userID := uuid.New()
	req := pendingRequest(userID, string(domain.RoleNutritionist))

	repo := &fakeUpgradeRepo{findByIDFn: func(_ context.Context, _ uuid.UUID) (*UpgradeRequest, error) { return req, nil }}
	userRepo := &fakeUserRepo{user: &auth.User{ID: userID, Role: string(domain.RoleUser)}}
	nutRepo := &fakeNutRepo{}
	coachRepo := &fakeCoachRepo{}
	svc := testSvc(t, repo, userRepo, coachRepo, nutRepo, false)

	require.NoError(t, svc.AdminApprove(context.Background(), req.ID, uuid.New()))

	require.NotNil(t, nutRepo.upserted)
	assert.Equal(t, req.HourlyRateCents, nutRepo.upserted.PlanPriceCents)
	assert.Nil(t, coachRepo.upserted, "a nutritionist upgrade must not create a coach profile")
}

// TestAdminApprove_NonPending_Rejected stops a second approval from
// re-promoting (or, worse, re-promoting after a rejection).
func TestAdminApprove_NonPending_Rejected(t *testing.T) {
	req := pendingRequest(uuid.New(), string(domain.RoleCoach))
	req.Status = string(domain.UpgradeApproved)

	repo := &fakeUpgradeRepo{findByIDFn: func(_ context.Context, _ uuid.UUID) (*UpgradeRequest, error) { return req, nil }}
	userRepo := &fakeUserRepo{user: &auth.User{ID: req.UserID}}
	svc := testSvc(t, repo, userRepo, &fakeCoachRepo{}, &fakeNutRepo{}, false)

	err := svc.AdminApprove(context.Background(), req.ID, uuid.New())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not pending")
	assert.Nil(t, userRepo.updated)
	assert.Empty(t, repo.statusUpdates)
}

func TestAdminReject_RecordsReasonAndReviewer(t *testing.T) {
	adminID := uuid.New()
	req := pendingRequest(uuid.New(), string(domain.RoleCoach))

	repo := &fakeUpgradeRepo{findByIDFn: func(_ context.Context, _ uuid.UUID) (*UpgradeRequest, error) { return req, nil }}
	userRepo := &fakeUserRepo{user: &auth.User{ID: req.UserID}}
	svc := testSvc(t, repo, userRepo, &fakeCoachRepo{}, &fakeNutRepo{}, false)

	require.NoError(t, svc.AdminReject(context.Background(), req.ID, adminID, "certifications unreadable"))

	require.Len(t, repo.statusUpdates, 1)
	assert.Equal(t, string(domain.UpgradeRejected), repo.statusUpdates[0].status)
	require.NotNil(t, repo.statusUpdates[0].reason)
	assert.Equal(t, "certifications unreadable", *repo.statusUpdates[0].reason)
	require.NotNil(t, repo.statusUpdates[0].reviewedBy)
	assert.Equal(t, adminID, *repo.statusUpdates[0].reviewedBy)
	assert.Nil(t, userRepo.updated, "a rejection must never change the user's role")
}

func TestAdminReject_NonPending_Rejected(t *testing.T) {
	req := pendingRequest(uuid.New(), string(domain.RoleCoach))
	req.Status = string(domain.UpgradeRejected)

	repo := &fakeUpgradeRepo{findByIDFn: func(_ context.Context, _ uuid.UUID) (*UpgradeRequest, error) { return req, nil }}
	svc := testSvc(t, repo, &fakeUserRepo{}, &fakeCoachRepo{}, &fakeNutRepo{}, false)

	err := svc.AdminReject(context.Background(), req.ID, uuid.New(), "again")
	require.Error(t, err)
	assert.Empty(t, repo.statusUpdates)
}

// --- GetMyRequest ------------------------------------------------------------

func TestGetMyRequest_NotFound(t *testing.T) {
	svc := testSvc(t, &fakeUpgradeRepo{}, &fakeUserRepo{}, &fakeCoachRepo{}, &fakeNutRepo{}, false)

	_, err := svc.GetMyRequest(context.Background(), uuid.New())
	require.ErrorIs(t, err, ErrNotFound)
}
