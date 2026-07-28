package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	App struct {
		Env  string
		Port string
		// AllowedOrigins is the CORS allowlist (CORS_ALLOWED_ORIGINS,
		// comma-separated). Defaults to ["*"] in development; required in
		// every other environment.
		AllowedOrigins []string
	}
	Log struct {
		Level string
	}
	DB struct {
		URL            string
		MigrationsPath string
	}
	JWT struct {
		AccessSecret  string
		RefreshPepper string
		AccessTTL     time.Duration
		RefreshTTL    time.Duration
	}
	OAuth struct {
		GoogleClientIDs []string
		AppleClientIDs  []string
	}
	Supabase struct {
		URL            string
		ServiceRoleKey string

		// --- ES256 path (B4.5) ---
		// Inline PEM string — CI/secret-manager escape hatch; takes precedence over path.
		JWTPrivateKeyPEM string // SUPABASE_JWT_PRIVATE_KEY_PEM
		// Filesystem path to the PKCS#8 PEM; default secrets/supabase-jwt-private.pem.
		JWTPrivateKeyPath string // SUPABASE_JWT_PRIVATE_KEY_PATH
		// Inline kid string — takes precedence over path.
		JWTKid string // SUPABASE_JWT_KID
		// Filesystem path to the kid file; default secrets/supabase-jwt-kid.
		JWTKidPath string // SUPABASE_JWT_KID_PATH
		// Issuer URL embedded in the JWT iss claim; must match the Supabase third-party config.
		JWKSIssuer string // SUPABASE_JWKS_ISSUER

		JWTTokenTTL   time.Duration // default 1h; env SUPABASE_JWT_TOKEN_TTL
		WebhookSecret string        // SUPABASE_WEBHOOK_SECRET — required; HMAC key
		WebhookURL    string        // SUPABASE_WEBHOOK_URL    — required; URL for cmd/supabase-setup
		DBUrl         string        // SUPABASE_DB_URL         — required; direct PG wire URL
	}
	BlobStore string
	S3        struct {
		Region    string
		Bucket    string
		AccessKey string
		SecretKey string
		Endpoint  string
	}
	FCM struct {
		CredentialsPath string
	}
	QR struct {
		HMACSecret string
	}
	FaceScan struct {
		Provider   string
		HMACSecret string
	}
	Subscription struct {
		WebhookSecret          string            // SUBSCRIPTION_WEBHOOK_SECRET — NOT boot-required; empty ⇒ webhook 503s.
		RevenueCatAuthHeader   string            // REVENUECAT_AUTH_HEADER — NOT boot-required; empty ⇒ /subscriptions/webhook/revenuecat 503s.
		RevenueCatProductTiers map[string]string // REVENUECAT_PRODUCT_TIERS — product_id -> tier ("plus"/"gold"). Ships empty; unmapped product_id ⇒ 200 + Warn.
	}
	SMTP struct {
		Host string
		Port string
		User string
		Pass string
		From string
	}
	OTP struct {
		Length         int
		TTL            time.Duration
		MaxAttempts    int
		ResendCooldown time.Duration
	}
	Firebase struct {
		CredentialsPath string
	}
	AutoApproveUpgrades  bool
	FreeSwipesPerDay     int
	FreeSuperlikesPerDay int
	Outbox               struct {
		PollInterval time.Duration // OUTBOX_POLL_INTERVAL; default 2s
		BatchSize    int           // OUTBOX_BATCH_SIZE; default 50
		MaxAttempts  int           // OUTBOX_MAX_ATTEMPTS; default 10
	}
	Cache struct {
		ValkeyURL      string        // VALKEY_URL; empty => NoopCache
		OpTimeout      time.Duration // VALKEY_OP_TIMEOUT; default 50ms
		ProfileTTL     time.Duration // CACHE_TTL_PROFILE; default 5m
		FeedTTL        time.Duration // CACHE_TTL_FEED; default 45s
		CatalogTTL     time.Duration // CACHE_TTL_CATALOG; default 10m
		EntitlementTTL time.Duration // CACHE_TTL_ENTITLEMENT; default 2m
	}
	RateLimit struct {
		IPLimit        int           // RL_IP_LIMIT; default 10
		IPWindow       time.Duration // RL_IP_WINDOW; default 60s
		OTPEmailLimit  int           // RL_OTP_EMAIL_LIMIT; default 5
		OTPEmailWindow time.Duration // RL_OTP_EMAIL_WINDOW; default 10m
		NotifSeenTTL   time.Duration // RL_NOTIF_SEEN_TTL; default 24h
	}
}

func Load() (*Config, error) {
	cfg := &Config{}
	var env envErrs

	cfg.App.Env = getEnv("APP_ENV", "development")
	cfg.App.Port = getEnv("APP_PORT", "8080")
	cfg.Log.Level = getEnv("LOG_LEVEL", "info")

	// CORS: wildcard is a development convenience only. Outside development an
	// explicit allowlist is required rather than silently defaulting to "*"
	// with Authorization in the allowed headers (GAPS #9).
	if raw := getEnv("CORS_ALLOWED_ORIGINS", ""); raw != "" {
		for _, o := range strings.Split(raw, ",") {
			if o = strings.TrimSpace(o); o != "" {
				cfg.App.AllowedOrigins = append(cfg.App.AllowedOrigins, o)
			}
		}
	}
	if len(cfg.App.AllowedOrigins) == 0 {
		if cfg.App.Env != "development" {
			return nil, fmt.Errorf("CORS_ALLOWED_ORIGINS is required when APP_ENV is not development (use \"*\" to opt back into the wildcard)")
		}
		cfg.App.AllowedOrigins = []string{"*"}
	}

	cfg.DB.URL = getEnv("DATABASE_URL", "")
	if cfg.DB.URL == "" {
		return nil, fmt.Errorf("DATABASE_URL is required")
	}
	cfg.DB.MigrationsPath = getEnv("MIGRATIONS_PATH", "./migrations")

	cfg.JWT.AccessSecret = getEnv("JWT_ACCESS_SECRET", "")
	if cfg.JWT.AccessSecret == "" {
		return nil, fmt.Errorf("JWT_ACCESS_SECRET is required")
	}
	cfg.JWT.RefreshPepper = getEnv("JWT_REFRESH_PEPPER", "")
	if cfg.JWT.RefreshPepper == "" {
		return nil, fmt.Errorf("JWT_REFRESH_PEPPER is required")
	}

	accessTTL, err := time.ParseDuration(getEnv("JWT_ACCESS_TTL", "15m"))
	if err != nil {
		return nil, fmt.Errorf("invalid JWT_ACCESS_TTL: %w", err)
	}
	cfg.JWT.AccessTTL = accessTTL

	refreshTTL, err := time.ParseDuration(getEnv("JWT_REFRESH_TTL", "720h"))
	if err != nil {
		return nil, fmt.Errorf("invalid JWT_REFRESH_TTL: %w", err)
	}
	cfg.JWT.RefreshTTL = refreshTTL

	if ids := getEnv("OAUTH_GOOGLE_CLIENT_IDS", ""); ids != "" {
		cfg.OAuth.GoogleClientIDs = strings.Split(ids, ",")
	}
	if ids := getEnv("OAUTH_APPLE_CLIENT_IDS", ""); ids != "" {
		cfg.OAuth.AppleClientIDs = strings.Split(ids, ",")
	}

	cfg.Supabase.URL = getEnv("SUPABASE_URL", "")
	cfg.Supabase.ServiceRoleKey = getEnv("SUPABASE_SERVICE_ROLE_KEY", "")
	cfg.Supabase.JWTPrivateKeyPEM = getEnv("SUPABASE_JWT_PRIVATE_KEY_PEM", "")
	cfg.Supabase.JWTPrivateKeyPath = getEnv("SUPABASE_JWT_PRIVATE_KEY_PATH", "secrets/supabase-jwt-private.pem")
	cfg.Supabase.JWTKid = getEnv("SUPABASE_JWT_KID", "")
	cfg.Supabase.JWTKidPath = getEnv("SUPABASE_JWT_KID_PATH", "secrets/supabase-jwt-kid")
	cfg.Supabase.JWKSIssuer = getEnv("SUPABASE_JWKS_ISSUER", "")
	supabaseJWTTTL, err := time.ParseDuration(getEnv("SUPABASE_JWT_TOKEN_TTL", "1h"))
	if err != nil {
		return nil, fmt.Errorf("invalid SUPABASE_JWT_TOKEN_TTL: %w", err)
	}
	cfg.Supabase.JWTTokenTTL = supabaseJWTTTL

	cfg.Supabase.WebhookSecret = getEnv("SUPABASE_WEBHOOK_SECRET", "")
	if cfg.Supabase.WebhookSecret == "" {
		return nil, fmt.Errorf("SUPABASE_WEBHOOK_SECRET is required")
	}

	cfg.Supabase.WebhookURL = getEnv("SUPABASE_WEBHOOK_URL", "")
	if cfg.Supabase.WebhookURL == "" {
		return nil, fmt.Errorf("SUPABASE_WEBHOOK_URL is required")
	}

	cfg.Supabase.DBUrl = getEnv("SUPABASE_DB_URL", "")
	if cfg.Supabase.DBUrl == "" {
		return nil, fmt.Errorf("SUPABASE_DB_URL is required")
	}

	cfg.BlobStore = getEnv("BLOB_STORE", "supabase")
	cfg.S3.Region = getEnv("S3_REGION", "us-east-1")
	cfg.S3.Bucket = getEnv("S3_BUCKET", "")
	cfg.S3.AccessKey = getEnv("S3_ACCESS_KEY", "")
	cfg.S3.SecretKey = getEnv("S3_SECRET_KEY", "")
	cfg.S3.Endpoint = getEnv("S3_ENDPOINT", "")

	cfg.FCM.CredentialsPath = getEnv("FCM_CREDENTIALS_PATH", "")

	cfg.SMTP.Host = getEnv("SMTP_HOST", "")
	cfg.SMTP.Port = getEnv("SMTP_PORT", "587")
	cfg.SMTP.User = getEnv("SMTP_USER", "")
	cfg.SMTP.Pass = getEnv("SMTP_PASS", "")
	cfg.SMTP.From = getEnv("SMTP_FROM", "no-reply@pairly.fit")

	cfg.OTP.Length = env.intVal("OTP_LENGTH", 6)
	otpTTL, err := time.ParseDuration(getEnv("OTP_TTL", "3m"))
	if err != nil {
		return nil, fmt.Errorf("invalid OTP_TTL: %w", err)
	}
	cfg.OTP.TTL = otpTTL
	cfg.OTP.MaxAttempts = env.intVal("OTP_MAX_ATTEMPTS", 5)
	resendCooldown, err := time.ParseDuration(getEnv("OTP_RESEND_COOLDOWN", "30s"))
	if err != nil {
		return nil, fmt.Errorf("invalid OTP_RESEND_COOLDOWN: %w", err)
	}
	cfg.OTP.ResendCooldown = resendCooldown

	// FCM block is loaded above; FIREBASE_CREDENTIALS_PATH falls back to FCM path.
	cfg.Firebase.CredentialsPath = getEnv("FIREBASE_CREDENTIALS_PATH", cfg.FCM.CredentialsPath)

	cfg.QR.HMACSecret = getEnv("QR_HMAC_SECRET", "")
	if cfg.QR.HMACSecret == "" {
		return nil, fmt.Errorf("QR_HMAC_SECRET is required")
	}

	cfg.FaceScan.Provider = getEnv("FACE_SCAN_PROVIDER", "stub")
	cfg.FaceScan.HMACSecret = getEnv("FACE_SCAN_HMAC_SECRET", "")

	cfg.Subscription.WebhookSecret = getEnv("SUBSCRIPTION_WEBHOOK_SECRET", "")
	cfg.Subscription.RevenueCatAuthHeader = getEnv("REVENUECAT_AUTH_HEADER", "")
	cfg.Subscription.RevenueCatProductTiers = parseProductTierMap(getEnv("REVENUECAT_PRODUCT_TIERS", ""))

	cfg.AutoApproveUpgrades = env.boolVal("AUTO_APPROVE_UPGRADES", false)
	cfg.FreeSwipesPerDay = env.intVal("FREE_SWIPES_PER_DAY", 20)
	cfg.FreeSuperlikesPerDay = env.intVal("FREE_SUPERLIKES_PER_DAY", 1)

	outboxPoll, err := time.ParseDuration(getEnv("OUTBOX_POLL_INTERVAL", "2s"))
	if err != nil {
		return nil, fmt.Errorf("invalid OUTBOX_POLL_INTERVAL: %w", err)
	}
	cfg.Outbox.PollInterval = outboxPoll
	cfg.Outbox.BatchSize = env.intVal("OUTBOX_BATCH_SIZE", 50)
	cfg.Outbox.MaxAttempts = env.intVal("OUTBOX_MAX_ATTEMPTS", 10)

	cfg.Cache.ValkeyURL = getEnv("VALKEY_URL", "") // no required-check; empty => NoopCache

	cacheOpTimeout, err := time.ParseDuration(getEnv("VALKEY_OP_TIMEOUT", "50ms"))
	if err != nil {
		return nil, fmt.Errorf("invalid VALKEY_OP_TIMEOUT: %w", err)
	}
	cfg.Cache.OpTimeout = cacheOpTimeout

	cacheProfileTTL, err := time.ParseDuration(getEnv("CACHE_TTL_PROFILE", "5m"))
	if err != nil {
		return nil, fmt.Errorf("invalid CACHE_TTL_PROFILE: %w", err)
	}
	cfg.Cache.ProfileTTL = cacheProfileTTL

	cacheFeedTTL, err := time.ParseDuration(getEnv("CACHE_TTL_FEED", "45s"))
	if err != nil {
		return nil, fmt.Errorf("invalid CACHE_TTL_FEED: %w", err)
	}
	cfg.Cache.FeedTTL = cacheFeedTTL

	cacheCatalogTTL, err := time.ParseDuration(getEnv("CACHE_TTL_CATALOG", "10m"))
	if err != nil {
		return nil, fmt.Errorf("invalid CACHE_TTL_CATALOG: %w", err)
	}
	cfg.Cache.CatalogTTL = cacheCatalogTTL

	cacheEntitlementTTL, err := time.ParseDuration(getEnv("CACHE_TTL_ENTITLEMENT", "2m"))
	if err != nil {
		return nil, fmt.Errorf("invalid CACHE_TTL_ENTITLEMENT: %w", err)
	}
	cfg.Cache.EntitlementTTL = cacheEntitlementTTL

	cfg.RateLimit.IPLimit = env.intVal("RL_IP_LIMIT", 10)
	rlIPWindow, err := time.ParseDuration(getEnv("RL_IP_WINDOW", "60s"))
	if err != nil {
		return nil, fmt.Errorf("invalid RL_IP_WINDOW: %w", err)
	}
	cfg.RateLimit.IPWindow = rlIPWindow

	cfg.RateLimit.OTPEmailLimit = env.intVal("RL_OTP_EMAIL_LIMIT", 5)
	rlOTPEmailWindow, err := time.ParseDuration(getEnv("RL_OTP_EMAIL_WINDOW", "10m"))
	if err != nil {
		return nil, fmt.Errorf("invalid RL_OTP_EMAIL_WINDOW: %w", err)
	}
	cfg.RateLimit.OTPEmailWindow = rlOTPEmailWindow

	notifSeenTTL, err := time.ParseDuration(getEnv("RL_NOTIF_SEEN_TTL", "24h"))
	if err != nil {
		return nil, fmt.Errorf("invalid RL_NOTIF_SEEN_TTL: %w", err)
	}
	cfg.RateLimit.NotifSeenTTL = notifSeenTTL

	// Malformed int/bool values fail boot, matching the duration vars above.
	if err := env.err(); err != nil {
		return nil, err
	}

	return cfg, nil
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// envErrs collects malformed-value errors from the typed env helpers below.
//
// These used to swallow parse failures and silently fall back to the default —
// FREE_SWIPES_PER_DAY=twenty quietly became 20 — while every duration var
// hard-failed at boot. That inconsistency could mask a misconfiguration in
// production (GAPS #13). Now every var type fails boot the same way; the
// collector exists so a single bad value doesn't hide the next one.
type envErrs struct {
	errs []error
}

// err returns the joined parse failures, or nil when everything parsed.
func (e *envErrs) err() error {
	return errors.Join(e.errs...)
}

// boolVal reads a bool env var, recording a boot-failing error when the value
// is present but unparseable. An unset (or empty) var uses the fallback.
func (e *envErrs) boolVal(key string, fallback bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		e.errs = append(e.errs, fmt.Errorf("invalid %s: %q is not a boolean", key, v))
		return fallback
	}
	return b
}

// intVal reads an int env var, recording a boot-failing error when the value is
// present but unparseable. An unset (or empty) var uses the fallback.
func (e *envErrs) intVal(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	i, err := strconv.Atoi(v)
	if err != nil {
		e.errs = append(e.errs, fmt.Errorf("invalid %s: %q is not an integer", key, v))
		return fallback
	}
	return i
}

// parseProductTierMap parses "product_id:tier,product_id2:tier2" into a map.
// Malformed pairs (missing ":", empty key, or empty value) are silently
// skipped — an unmapped-by-typo product_id degrades to the existing
// "unmapped ⇒ 200 + Warn" behavior rather than failing boot.
func parseProductTierMap(s string) map[string]string {
	m := map[string]string{}
	if s == "" {
		return m
	}
	for _, pair := range strings.Split(s, ",") {
		parts := strings.SplitN(strings.TrimSpace(pair), ":", 2)
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
			m[parts[0]] = parts[1]
		}
	}
	return m
}
