// @title           pairly.fit API
// @version         1.0
// @description     Gym buddy matching app — find your perfect workout partner.

// @contact.name   pairly.fit Support
// @contact.email  support@pairly.fit

// @license.name  MIT

// @BasePath  /api/v1
// Note: @host intentionally omitted so Swagger UI's "Try it out" targets whatever
// host serves the page (localhost in dev, the ngrok/public domain when tunneled).

// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description Type "Bearer" followed by a space and your JWT token.

package main

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/joho/godotenv"

	"github.com/pairly/fit-backend/internal/admin"
	"github.com/pairly/fit-backend/internal/auth"
	"github.com/pairly/fit-backend/internal/booking"
	"github.com/pairly/fit-backend/internal/chatadmin"
	"github.com/pairly/fit-backend/internal/coach"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/discovery"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/email"
	"github.com/pairly/fit-backend/internal/event"
	"github.com/pairly/fit-backend/internal/match"
	"github.com/pairly/fit-backend/internal/middleware"
	"github.com/pairly/fit-backend/internal/moderation"
	"github.com/pairly/fit-backend/internal/notification"
	"github.com/pairly/fit-backend/internal/nutritionist"
	"github.com/pairly/fit-backend/internal/outbox"
	"github.com/pairly/fit-backend/internal/platform/authstatus"
	"github.com/pairly/fit-backend/internal/platform/cache"
	"github.com/pairly/fit-backend/internal/platform/db"
	"github.com/pairly/fit-backend/internal/platform/logger"
	"github.com/pairly/fit-backend/internal/push"
	"github.com/pairly/fit-backend/internal/qr"
	"github.com/pairly/fit-backend/internal/server"
	"github.com/pairly/fit-backend/internal/storage"
	"github.com/pairly/fit-backend/internal/subscription"
	"github.com/pairly/fit-backend/internal/supabase"
	"github.com/pairly/fit-backend/internal/upgrade"
	"github.com/pairly/fit-backend/internal/user"
	"gorm.io/gorm"
)

func main() {
	if err := godotenv.Load(); err != nil {
		log.Println("no .env file found, reading environment variables directly")
	}

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	slogger := logger.New(cfg.Log.Level, cfg.App.Env)
	slog.SetDefault(slogger)

	if cfg.Subscription.WebhookSecret == "" {
		slogger.Warn("SUBSCRIPTION_WEBHOOK_SECRET not set — POST /subscriptions/webhook is disabled (503) until configured")
	}
	if cfg.Subscription.RevenueCatAuthHeader == "" {
		slogger.Warn("REVENUECAT_AUTH_HEADER not set — POST /subscriptions/webhook/revenuecat is disabled (503) until configured")
	}

	database, err := db.New(cfg.DB.URL, slogger)
	if err != nil {
		slogger.Error("connect to database", "error", err)
		os.Exit(1)
	}

	checkMigrations(database, slogger)

	blob, err := storage.New(cfg)
	if err != nil {
		slogger.Error("init blob store", "error", err)
		os.Exit(1)
	}

	pusher, err := push.New(cfg.FCM.CredentialsPath)
	if err != nil {
		slogger.Error("init push", "error", err)
		os.Exit(1)
	}

	emailer, err := email.New(cfg.SMTP.Host, cfg.SMTP.Port, cfg.SMTP.User, cfg.SMTP.Pass, cfg.SMTP.From)
	if err != nil {
		slogger.Error("init email", "error", err)
		os.Exit(1)
	}

	fbVerif, err := auth.NewFirebaseVerifier(cfg.Firebase.CredentialsPath)
	if err != nil {
		slogger.Error("init firebase verifier", "error", err)
		os.Exit(1)
	}

	supabaseClient := supabase.New(cfg.Supabase.URL, cfg.Supabase.ServiceRoleKey)

	jwt := auth.NewJWTService(cfg)

	// Supabase JWT minting: soft-fail per design §J.2 #4 — if the ES256 private key
	// is missing or unloadable, log a warning and pass nil so login still succeeds
	// with empty supabase_token fields. Chat-side recovery is via /auth/supabase-token.
	supabaseJWT, err := auth.NewSupabaseJWTService(cfg)
	if err != nil {
		slogger.Warn("supabase jwt minting disabled (soft-fail)", "error", err)
		supabaseJWT = nil
	} else {
		slogger.Info("supabase es256 jwt loaded", "kid", supabaseJWT.Kid())
	}

	jwksH := auth.NewJWKSHandler(supabaseJWT) // nil-safe; serves {"keys":[]} on soft-fail

	// B2 outbox: real service writing to supabase_outbox.
	// The API only enqueues — it never calls Run. The worker binary drains.
	outboxRepo := outbox.NewPGRepository(database)
	outboxRegistry := outbox.NewRegistry(slogger)
	// Dispatchers are registered in cmd/worker/main.go; the API only enqueues.
	// The registry here is empty intentionally — the API does not dispatch.
	outboxSvc := outbox.NewService(
		outboxRepo,
		database,
		outboxRegistry,
		slogger,
		cfg.Outbox.PollInterval,
		cfg.Outbox.BatchSize,
		cfg.Outbox.MaxAttempts,
	)

	cacheClient, err := cache.New(cfg.Cache.ValkeyURL, slogger, cfg.Cache.OpTimeout)
	if err != nil {
		slogger.Error("init cache", "error", err)
		os.Exit(1)
	}

	// A2: account-revocation checker, shared by RequireAuth (read), user.Service
	// (invalidate on self-delete), and admin.Service (invalidate on ban/unban/
	// delete). One *authstatus.Checker instance satisfies all three consumer
	// interfaces structurally — no adapter struct. See docs/phase9-design.md §9.A/A2.
	authStatusLookup := func(ctx context.Context, userID uuid.UUID) (bool, error) {
		var active bool
		err := database.WithContext(ctx).Raw(
			`SELECT EXISTS(SELECT 1 FROM users WHERE id = ? AND deleted_at IS NULL AND is_banned = false)`,
			userID,
		).Scan(&active).Error
		return active, err
	}
	authChecker := authstatus.NewChecker(cacheClient, authStatusLookup, slogger)

	var faceVerif auth.Verifier = &auth.StubVerifier{}

	// Repositories
	authRepo := auth.NewPGRepository(database)
	userRepo := user.NewPGRepository(database)
	discoveryRepo := discovery.NewPGRepository(database)
	matchRepo := match.NewPGRepository(database)
	eventRepo := event.NewPGRepository(database)
	qrRepo := qr.NewPGRepository(database)
	upgradeRepo := upgrade.NewPGRepository(database)
	coachRepo := coach.NewPGRepository(database)
	nutritionistRepo := nutritionist.NewPGRepository(database)
	moderationRepo := moderation.NewPGRepository(database)
	notificationRepo := notification.NewPGRepository(database)
	subscriptionRepo := subscription.NewPGRepository(database)
	bookingRepo := booking.NewPGRepository(database)
	adminRepo := admin.NewPGRepository(database)

	idCache := notification.NewMessageIDCache(2048)
	notifSvc := notification.NewService(notificationRepo, pusher, supabaseClient, idCache, cacheClient, cfg, slogger)

	// Cross-domain adapters
	matchNotifier := &matchNotifierAdapter{notif: notifSvc, userRepo: userRepo, log: slogger}
	upgradeUsers := &upgradeUserAdapter{inner: authRepo}
	upgradeCoach := &upgradeCoachAdapter{inner: coachRepo}
	upgradeNut := &upgradeNutAdapter{inner: nutritionistRepo}
	coachUsers := &coachUserAdapter{inner: userRepo}
	coachRatings := &coachRatingAdapter{inner: bookingRepo}
	nutritionistUsers := &nutritionistUserAdapter{inner: userRepo}

	// Services
	matchSvc := match.NewService(matchRepo, outboxSvc, database)
	coachSvc := coach.NewService(coachRepo, coachUsers, coachRatings, slogger, cacheClient, cfg.Cache.CatalogTTL, coachRepo)
	moderationSvc := moderation.NewService(moderationRepo)
	authSvc := auth.NewService(authRepo, jwt, supabaseJWT, cfg, faceVerif, emailer, fbVerif, outboxSvc, database, cacheClient)
	userSvc := user.NewService(userRepo, blob, cfg, outboxSvc, cacheClient, authChecker)
	// qrSvc is built before eventSvc: internal/qr owns the meetups table and
	// event delegates to it through eventMeetupAdapter (GAPS #10).
	qrSvc := qr.NewService(qrRepo, cfg.QR.HMACSecret)
	eventSvc := event.NewService(eventRepo, eventMeetupAdapter{qr: qrSvc})
	subscriptionSvc := subscription.NewService(subscriptionRepo, cfg, slogger, cacheClient)
	// discoveryUsers is constructed after subscriptionSvc so IsPremium enrichment is in scope.
	discoveryUsers := &discoveryUserAdapter{inner: userRepo, sub: subscriptionSvc}
	discoverySvc := discovery.NewService(
		&discoveryQuotaAdapter{PGRepository: discoveryRepo, sub: subscriptionSvc, cfg: cfg},
		discoveryUsers, matchNotifier, outboxSvc, cfg, cacheClient,
	)
	chatadminSvc := chatadmin.NewService(supabaseClient, slogger)
	bookingNames := &bookingUserAdapter{inner: userRepo}
	bookingSvc := booking.NewService(bookingRepo, notifSvc, slogger, outboxSvc, database, bookingNames)
	nutritionistSvc := nutritionist.NewService(nutritionistRepo, nutritionistUsers, bookingRepo, slogger, cacheClient, cfg.Cache.CatalogTTL)
	upgradeSvc := upgrade.NewService(upgradeRepo, upgradeUsers, upgradeCoach, upgradeNut, cfg, notifSvc, slogger)
	adminSvc := admin.NewService(adminRepo, outboxSvc, authChecker)

	// A3: wire account-deletion → marketplace catalog-cache invalidation. Done
	// here (not in the constructors) because userSvc is built before
	// nutritionistSvc; the adapter fans out to both catalog caches.
	catalogInv := catalogInvalidatorAdapter{coach: coachSvc, nutritionist: nutritionistSvc}
	userSvc.SetCatalogInvalidator(catalogInv)
	adminSvc.SetCatalogInvalidator(catalogInv)

	// Handlers
	authH := auth.NewHandler(authSvc)
	userH := user.NewHandler(userSvc)
	discoveryH := discovery.NewHandler(discoverySvc)
	matchH := match.NewHandler(matchSvc)
	eventH := event.NewHandler(eventSvc)
	qrH := qr.NewHandler(qrSvc)
	upgradeH := upgrade.NewHandler(upgradeSvc)
	coachH := coach.NewHandler(coachSvc)
	moderationH := moderation.NewHandler(moderationSvc)
	notificationH := notification.NewHandler(notifSvc, []byte(cfg.Supabase.WebhookSecret))
	chatadminH := chatadmin.NewHandler(chatadminSvc)
	subscriptionH := subscription.NewHandler(subscriptionSvc, cfg.Subscription.WebhookSecret, cfg.Subscription.RevenueCatAuthHeader)
	bookingH := booking.NewHandler(bookingSvc)
	nutritionistH := nutritionist.NewHandler(nutritionistSvc)
	adminH := admin.NewHandler(adminSvc)

	srv := server.New(server.Options{
		Config:   cfg,
		DB:       database,
		Log:      slogger,
		Supabase: supabaseClient,
	})

	authRL := middleware.AuthRateLimit(cacheClient, cfg.RateLimit.IPLimit, cfg.RateLimit.IPWindow)
	srv.RegisterV1Routes(func(rg *gin.RouterGroup) {
		wireRoutes(rg, jwt, authChecker, authRL, authH, userH, discoveryH, matchH, eventH, qrH, upgradeH, coachH, moderationH, notificationH, chatadminH, subscriptionH, bookingH, nutritionistH, adminH)
	})

	srv.RegisterPublicWellKnown(func(rg *gin.RouterGroup) {
		jwksH.Register(rg)
	})

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		if err := srv.Start(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slogger.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	slogger.Info("server started", "port", cfg.App.Port, "env", cfg.App.Env)
	<-quit
	slogger.Info("shutting down server gracefully")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		slogger.Error("shutdown error", "error", err)
	}
	slogger.Info("server stopped")
}

// wireRoutes mounts all domain handlers under the /api/v1 group.
func wireRoutes(
	rg *gin.RouterGroup,
	jwt *auth.JWTService,
	authChecker *authstatus.Checker,
	authRL gin.HandlerFunc,
	authH *auth.Handler,
	userH *user.Handler,
	discoveryH *discovery.Handler,
	matchH *match.Handler,
	eventH *event.Handler,
	qrH *qr.Handler,
	upgradeH *upgrade.Handler,
	coachH *coach.Handler,
	moderationH *moderation.Handler,
	notificationH *notification.Handler,
	chatadminH *chatadmin.Handler,
	subscriptionH *subscription.Handler,
	bookingH *booking.Handler,
	nutritionistH *nutritionist.Handler,
	adminH *admin.Handler,
) {
	// Public auth surface — rate-limited, no JWT.
	authPublic := rg.Group("", authRL)
	authH.RegisterPublic(authPublic)

	// Payment webhook — public, no JWT, and deliberately NOT rate-limited:
	// it is HMAC-verified internally, and a provider's retry storm must not
	// be throttled into 429s (which the provider would treat as failures).
	webhookPublic := rg.Group("")
	subscriptionH.RegisterPublic(webhookPublic)
	notificationH.RegisterWebhook(webhookPublic)

	// Authenticated surface — valid JWT required.
	authed := rg.Group("", middleware.RequireAuth(jwt, authChecker))
	admin := authed.Group("/admin", middleware.RequireRole(domain.RoleAdmin))

	authH.RegisterAuthed(authed)
	userH.Register(authed)
	discoveryH.Register(authed)
	matchH.Register(authed)
	eventH.Register(authed)
	qrH.Register(authed)
	coachH.Register(authed)
	moderationH.Register(authed)
	notificationH.Register(authed)
	chatadminH.Register(authed)
	subscriptionH.Register(authed)
	bookingH.Register(authed)
	nutritionistH.Register(authed)
	upgradeH.RegisterUser(authed)
	upgradeH.RegisterAdmin(admin)
	adminH.Register(admin)
}

// checkMigrations probes the golang-migrate schema_migrations table.
// A missing table is a warning (migrate may not have run yet); a dirty
// state or any other error is fatal.
func checkMigrations(database *gorm.DB, slogger *slog.Logger) {
	var mig struct {
		Version int64
		Dirty   bool
	}
	err := database.Raw("SELECT version, dirty FROM schema_migrations LIMIT 1").Scan(&mig).Error
	switch {
	case err != nil && strings.Contains(err.Error(), "does not exist"):
		slogger.Warn("schema_migrations table missing — has migrate run?")
	case err != nil:
		slogger.Error("migrations preflight failed", "error", err)
		os.Exit(1)
	case mig.Dirty:
		slogger.Error("migrations are dirty", "version", mig.Version)
		os.Exit(1)
	default:
		slogger.Info("migrations preflight ok", "version", mig.Version)
	}
}

// eventMeetupAdapter satisfies event.MeetupService by forwarding to
// *qr.Service, the sole owner of the meetups table, and translating qr.Meetup
// into event's own response DTO. This is the rule #1 boundary that lets
// internal/event use meetups without importing internal/qr (GAPS #10).
type eventMeetupAdapter struct {
	qr *qr.Service
}

func (a eventMeetupAdapter) CreateMeetup(ctx context.Context, eventID, hostID, attendeeID uuid.UUID) (event.MeetupResponse, error) {
	m, err := a.qr.CreateMeetup(ctx, eventID, hostID, attendeeID)
	if err != nil {
		return event.MeetupResponse{}, err
	}
	return toEventMeetupResponse(m), nil
}

func (a eventMeetupAdapter) GetMeetupForAttendee(ctx context.Context, eventID, attendeeID uuid.UUID) (event.MeetupResponse, error) {
	m, err := a.qr.GetMeetupForAttendee(ctx, eventID, attendeeID)
	if err != nil {
		return event.MeetupResponse{}, err
	}
	return toEventMeetupResponse(m), nil
}

func toEventMeetupResponse(m *qr.Meetup) event.MeetupResponse {
	return event.MeetupResponse{
		ID:          m.ID,
		EventID:     m.EventID,
		HostID:      m.HostID,
		AttendeeID:  m.AttendeeID,
		QRToken:     m.QRToken,
		QRExpiresAt: m.QRExpiresAt,
		VerifiedAt:  m.VerifiedAt,
	}
}

// discoveryUserAdapter satisfies discovery.UserRepository by projecting a
// user.Profile into the minimal discovery.UserProfile shape. It also enriches
// IsPremium from the live subscription tier (best-effort: a subscription
// lookup failure must not break the feed — IsPremium stays false).
type discoveryUserAdapter struct {
	inner *user.PGRepository
	sub   *subscription.Service
}

func (a *discoveryUserAdapter) FindUserByID(ctx context.Context, id uuid.UUID) (*discovery.UserProfile, error) {
	p, err := a.inner.GetProfile(ctx, id)
	if err != nil {
		if errors.Is(err, user.ErrNotFound) {
			return nil, discovery.ErrProfileNotFound
		}
		return nil, err
	}
	up := &discovery.UserProfile{
		ID:            id,
		Lat:           p.Lat,
		Lng:           p.Lng,
		Geohash:       p.Geohash,
		WomenOnlyMode: p.WomenOnlyMode,
		Birthdate:     p.Birthdate,
		FitnessLevel:  p.FitnessLevel,
	}
	if p.DisplayName != nil {
		up.Name = *p.DisplayName
	}
	if p.Bio != nil {
		up.Bio = *p.Bio
	}
	up.IsPremium = a.sub.IsPremium(ctx, id) // best-effort; IsPremium swallows lookup errors → false
	return up, nil
}

// discoveryQuotaAdapter decorates *discovery.PGRepository: it promotes the 8
// non-quota methods unchanged and overrides GetDailyQuota / IncrementSwipes /
// TryConsumeQuota to delegate to *subscription.Service, which now OWNS
// daily_quotas.
//
// discovery.PGRepository's swipes-derived GetDailyQuota / no-op IncrementSwipes
// are intentionally bypassed here and are no-longer-reached but retained for
// compile-time interface satisfaction (minimal-blast-radius mandate).
type discoveryQuotaAdapter struct {
	*discovery.PGRepository
	sub *subscription.Service
	cfg *config.Config
}

func (a *discoveryQuotaAdapter) GetDailyQuota(
	ctx context.Context, userID uuid.UUID, day time.Time,
) (*discovery.DailyQuota, error) {
	q, err := a.sub.QuotaSnapshot(ctx, userID, day)
	if err != nil {
		return nil, err // propagate: a swipe must not silently bypass quota
	}
	return &discovery.DailyQuota{
		Swipes:     q.SwipesUsed,
		Superlikes: q.SuperlikesUsed,
		IsPremium:  q.IsPremium,
	}, nil
}

func (a *discoveryQuotaAdapter) IncrementSwipes(
	ctx context.Context, userID uuid.UUID, day time.Time, isSuperlike bool,
) error {
	return a.sub.IncrementQuota(ctx, userID, day, isSuperlike)
}

func (a *discoveryQuotaAdapter) TryConsumeQuota(
	ctx context.Context, userID uuid.UUID, isSuperlike bool,
) (bool, *discovery.DailyQuota, error) {
	allowed, snap, err := a.sub.TryConsumeQuota(ctx, userID, isSuperlike)
	if err != nil {
		return false, nil, err
	}
	return allowed, &discovery.DailyQuota{
		Swipes:         snap.SwipesUsed,
		Superlikes:     snap.SuperlikesUsed,
		IsPremium:      snap.IsPremium,
		QuotaDate:      time.Now().UTC().Format("2006-01-02"),
		FreeSwipes:     a.cfg.FreeSwipesPerDay,
		FreeSuperlikes: a.cfg.FreeSuperlikesPerDay,
	}, nil
}

// matchNotifierAdapter satisfies discovery.MatchNotifier by persisting a
// notification (and best-effort push) for both matched users via the
// notification service. The match record itself is created inside
// discovery.Service.Swipe via the DiscoveryRepository. userRepo is used for
// a best-effort display-name lookup for the C2 push body — see
// docs/phase9-c-spec.md §2 D2.
type matchNotifierAdapter struct {
	notif    *notification.Service
	userRepo *user.PGRepository
	log      *slog.Logger
}

func (a *matchNotifierAdapter) NotifyMatch(ctx context.Context, userAID, userBID, matchID uuid.UUID) error {
	for _, uid := range [2]uuid.UUID{userAID, userBID} {
		other := userBID
		if uid == userBID {
			other = userAID
		}
		payload := map[string]any{
			"match_id":      matchID,
			"other_user_id": other, // C2: renamed from "user_id" to match the mobile contract table — see §2 D2
		}
		if p, err := a.userRepo.GetProfile(ctx, other); err == nil && p.DisplayName != nil {
			payload["display_name"] = *p.DisplayName
		}
		if err := a.notif.Notify(ctx, uid, string(domain.NotifMatch), payload); err != nil {
			a.log.Error("match notify failed", "user_id", uid, "match_id", matchID, "error", err)
		}
	}
	return nil
}

// upgradeUserAdapter bridges upgrade.UserRepository to auth.PGRepository,
// whose method names differ (FindUserByID/UpdateUser vs FindByID/Update).
type upgradeUserAdapter struct{ inner *auth.PGRepository }

func (a *upgradeUserAdapter) FindByID(ctx context.Context, id uuid.UUID) (*auth.User, error) {
	return a.inner.FindUserByID(ctx, id)
}

func (a *upgradeUserAdapter) Update(ctx context.Context, u *auth.User) error {
	return a.inner.UpdateUser(ctx, u)
}

// upgradeCoachAdapter field-copies between upgrade.CoachProfile and the
// structurally identical coach.CoachProfile.
type upgradeCoachAdapter struct{ inner *coach.PGRepository }

func (a *upgradeCoachAdapter) UpsertProfile(ctx context.Context, p *upgrade.CoachProfile) error {
	return a.inner.UpsertProfile(ctx, &coach.CoachProfile{
		UserID:          p.UserID,
		Specialties:     p.Specialties,
		Certifications:  p.Certifications,
		SessionModes:    p.SessionModes,
		HourlyRateCents: p.HourlyRateCents,
		Bio:             p.Bio,
		IsActive:        p.IsActive,
	})
}

// upgradeNutAdapter field-copies between upgrade.NutritionistProfile and the
// structurally identical nutritionist.NutritionistProfile.
type upgradeNutAdapter struct{ inner *nutritionist.PGRepository }

func (a *upgradeNutAdapter) UpsertProfile(ctx context.Context, p *upgrade.NutritionistProfile) error {
	return a.inner.UpsertProfile(ctx, &nutritionist.NutritionistProfile{
		UserID:         p.UserID,
		Specialties:    p.Specialties,
		Certifications: p.Certifications,
		PlanPriceCents: p.PlanPriceCents,
		Bio:            p.Bio,
		IsActive:       p.IsActive,
	})
}

// bookingUserAdapter satisfies booking.DisplayNameLookup by wrapping
// user.PGRepository.GetProfile. An adapter (not structural satisfaction) is
// required because GetProfile returns *user.Profile, not (string, error) —
// see docs/phase9-c-spec.md §2 D3.
type bookingUserAdapter struct{ inner *user.PGRepository }

func (a *bookingUserAdapter) DisplayName(ctx context.Context, userID uuid.UUID) (string, error) {
	p, err := a.inner.GetProfile(ctx, userID)
	if err != nil {
		return "", err
	}
	if p.DisplayName == nil {
		return "", nil
	}
	return *p.DisplayName, nil
}

// coachUserAdapter satisfies coach.UserRepository by projecting a
// user.Profile into coach.UserInfo.
type coachUserAdapter struct{ inner *user.PGRepository }

func (a *coachUserAdapter) FindByID(ctx context.Context, id uuid.UUID) (coach.UserInfo, error) {
	p, err := a.inner.GetProfile(ctx, id)
	if err != nil {
		return coach.UserInfo{}, err
	}
	info := coach.UserInfo{ID: id}
	if p.DisplayName != nil {
		info.DisplayName = *p.DisplayName
	}
	if p.City != nil {
		info.City = *p.City
	}
	return info, nil
}

// coachRatingAdapter satisfies coach.RatingSource by mapping booking.RatingAgg
// into coach.RatingAgg. Booking owns the session_feedback aggregate query.
type coachRatingAdapter struct{ inner *booking.PGRepository }

func (a *coachRatingAdapter) RatingsForCoaches(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]coach.RatingAgg, error) {
	src, err := a.inner.RatingsForCoaches(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]coach.RatingAgg, len(src))
	for id, agg := range src {
		out[id] = coach.RatingAgg{Avg: agg.Avg, Count: agg.Count}
	}
	return out, nil
}

// nutritionistUserAdapter satisfies nutritionist.UserRepository by projecting a
// user.Profile (+ primary photo) into nutritionist.UserInfo. Photo lookup is
// best-effort: PhotoURL stays "" if the user has no photos or the lookup fails —
// a missing avatar must not break the nutritionist list.
type nutritionistUserAdapter struct{ inner *user.PGRepository }

func (a *nutritionistUserAdapter) FindByID(ctx context.Context, id uuid.UUID) (nutritionist.UserInfo, error) {
	p, err := a.inner.GetProfile(ctx, id)
	if err != nil {
		return nutritionist.UserInfo{}, err
	}
	info := nutritionist.UserInfo{ID: id}
	if p.DisplayName != nil {
		info.DisplayName = *p.DisplayName
	}
	if p.City != nil {
		info.City = *p.City
	}
	if photos, perr := a.inner.GetPhotos(ctx, id); perr == nil {
		for _, ph := range photos {
			if ph.IsPrimary {
				info.PhotoURL = ph.URL
				break
			}
		}
		if info.PhotoURL == "" && len(photos) > 0 {
			info.PhotoURL = photos[0].URL // photos are ordered position ASC
		}
	}
	return info, nil
}

// catalogInvalidatorAdapter satisfies user.CatalogInvalidator and
// admin.CatalogInvalidator, fanning an account-deletion out to both marketplace
// catalog-list caches (Phase 9 A3). Cross-domain wiring lives here per rule #1;
// injected via SetCatalogInvalidator because userSvc is constructed before
// nutritionistSvc. Best-effort — each Del is already fail-open in the service.
type catalogInvalidatorAdapter struct {
	coach        *coach.Service
	nutritionist *nutritionist.Service
}

func (a catalogInvalidatorAdapter) InvalidateCatalogs(ctx context.Context) error {
	_ = a.coach.InvalidateCatalogCache(ctx)
	_ = a.nutritionist.InvalidateCatalogCache(ctx)
	return nil
}
