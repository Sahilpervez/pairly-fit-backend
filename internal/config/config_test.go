package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setRequiredEnv sets the minimum env for Load() to reach the end of parsing.
func setRequiredEnv(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{
		"DATABASE_URL":              "postgres://u:p@localhost:5432/db?sslmode=disable",
		"JWT_ACCESS_SECRET":         "test-secret-32-characters-long!!",
		"JWT_REFRESH_PEPPER":        "test-pepper-32-characters-long!!",
		"SUPABASE_WEBHOOK_SECRET":   "whsec",
		"SUPABASE_WEBHOOK_URL":      "https://example.test/hook",
		"SUPABASE_DB_URL":           "postgres://u:p@db.example:5432/postgres",
		"SUPABASE_URL":              "https://example.supabase.co",
		"SUPABASE_SERVICE_ROLE_KEY": "srk",
		"QR_HMAC_SECRET":            "qr-secret-32-characters-long!!!!",
	} {
		t.Setenv(k, v)
	}
}

// ---------------------------------------------------------------------------
// GAPS #13 — malformed int/bool env values used to be silently swallowed
// ---------------------------------------------------------------------------

func TestLoad_MalformedIntFailsBoot(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("FREE_SWIPES_PER_DAY", "twenty")

	cfg, err := Load()
	require.Error(t, err, "a malformed int must fail boot, not silently use the default")
	assert.Nil(t, cfg)
	assert.Contains(t, err.Error(), "FREE_SWIPES_PER_DAY")
}

func TestLoad_MalformedBoolFailsBoot(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("AUTO_APPROVE_UPGRADES", "yes-please")

	cfg, err := Load()
	require.Error(t, err)
	assert.Nil(t, cfg)
	assert.Contains(t, err.Error(), "AUTO_APPROVE_UPGRADES")
}

// TestLoad_ReportsEveryMalformedValue proves the collector does not stop at
// the first bad value — a misconfigured deploy sees the whole list at once.
func TestLoad_ReportsEveryMalformedValue(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("FREE_SWIPES_PER_DAY", "twenty")
	t.Setenv("OTP_LENGTH", "six")

	_, err := Load()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "FREE_SWIPES_PER_DAY")
	assert.Contains(t, err.Error(), "OTP_LENGTH")
}

func TestLoad_UnsetIntUsesDefault(t *testing.T) {
	setRequiredEnv(t)

	cfg, err := Load()
	require.NoError(t, err)
	assert.Equal(t, 20, cfg.FreeSwipesPerDay)
	assert.False(t, cfg.AutoApproveUpgrades)
}

// ---------------------------------------------------------------------------
// GAPS #9 — CORS allowlist
// ---------------------------------------------------------------------------

func TestLoad_CORSDefaultsToWildcardInDevelopment(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("APP_ENV", "development")

	cfg, err := Load()
	require.NoError(t, err)
	assert.Equal(t, []string{"*"}, cfg.App.AllowedOrigins)
}

func TestLoad_CORSRequiredOutsideDevelopment(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("APP_ENV", "production")

	_, err := Load()
	require.Error(t, err, "a non-development env must not silently get the wildcard")
	assert.Contains(t, err.Error(), "CORS_ALLOWED_ORIGINS")
}

func TestLoad_CORSParsesAndTrimsList(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("APP_ENV", "production")
	t.Setenv("CORS_ALLOWED_ORIGINS", "https://a.example, https://b.example ,")

	cfg, err := Load()
	require.NoError(t, err)
	assert.Equal(t, []string{"https://a.example", "https://b.example"}, cfg.App.AllowedOrigins)
}
