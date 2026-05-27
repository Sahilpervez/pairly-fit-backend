// cmd/supabase-setup/main.go
//
// One-shot bootstrap program. Run AFTER `supabase db push --linked` and BEFORE
// the API/worker are deployed. Pushes real HMAC secret + webhook URL into Supabase Vault.
//
// Required env vars:
//
//	SUPABASE_DB_URL          — direct Postgres connection string (postgres://...)
//	SUPABASE_WEBHOOK_SECRET  — the HMAC key (random 32-byte hex; same value as in Go env)
//	SUPABASE_WEBHOOK_URL     — full URL Go receives webhooks at
//	                           (e.g. https://api.pairly.fit/internal/webhooks/supabase/new-message)
//
// Exit 0 on success, non-zero on any failure (CI-friendly).
package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"log/slog"
	"net/url"
	"os"
	"time"

	_ "github.com/lib/pq"
)

func main() {
	slogger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	dbURL := requireEnv("SUPABASE_DB_URL")
	webhookSecret := requireEnv("SUPABASE_WEBHOOK_SECRET")
	webhookURL := requireEnv("SUPABASE_WEBHOOK_URL")

	// Validate the URL is at least parseable before connecting to avoid
	// a confusing Vault write of an obviously-broken URL.
	if _, err := url.ParseRequestURI(webhookURL); err != nil {
		slogger.Error("SUPABASE_WEBHOOK_URL is not a valid URL", "error", err)
		os.Exit(1)
	}

	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		slogger.Error("open supabase db", "error", err)
		os.Exit(1)
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := db.PingContext(ctx); err != nil {
		slogger.Error("ping supabase db", "error", err)
		os.Exit(1)
	}

	// Detect which Vault update API is available and log which path is taken.
	useHelper, err := vaultUpdateSecretExists(ctx, db)
	if err != nil {
		slogger.Warn("vault.update_secret probe failed, defaulting to raw UPDATE path", "error", err)
		useHelper = false
	}
	if useHelper {
		slogger.Info("vault update path", "method", "vault.update_secret helper")
	} else {
		slogger.Info("vault update path", "method", "raw UPDATE vault.secrets")
	}

	if err := updateVaultSecret(ctx, db, "pairly_webhook_secret", webhookSecret, useHelper); err != nil {
		slogger.Error("update vault secret", "name", "pairly_webhook_secret", "error", err)
		os.Exit(1)
	}
	slogger.Info("vault secret updated",
		"name", "pairly_webhook_secret",
		"secret_len", len(webhookSecret), // log length, never the value
	)

	if err := updateVaultSecret(ctx, db, "pairly_webhook_url", webhookURL, useHelper); err != nil {
		slogger.Error("update vault secret", "name", "pairly_webhook_url", "error", err)
		os.Exit(1)
	}

	parsed, _ := url.ParseRequestURI(webhookURL) // already validated above
	slogger.Info("vault secret updated",
		"name", "pairly_webhook_url",
		"url_host", parsed.Host, // log host, never full URL (may carry auth)
	)

	slogger.Info("supabase-setup complete", "secrets_written", 2)
}

// vaultUpdateSecretExists probes pg_proc to determine whether the
// vault.update_secret(uuid, text) helper function is available.
// Returns true if the helper exists, false otherwise.
func vaultUpdateSecretExists(ctx context.Context, db *sql.DB) (bool, error) {
	var count int
	err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM pg_proc p
		JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname = 'vault'
		  AND p.proname = 'update_secret'
	`).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("probe vault.update_secret: %w", err)
	}
	return count > 0, nil
}

// updateVaultSecret looks up the Vault secret row by name and updates its value.
// If useHelper is true, calls vault.update_secret(uuid, text) — the preferred path.
// If useHelper is false, falls back to raw UPDATE vault.secrets SET secret = $1.
// If the row is missing (migration not applied) it returns an error.
func updateVaultSecret(ctx context.Context, db *sql.DB, name, newValue string, useHelper bool) error {
	// Step 1: resolve the UUID of the named secret.
	var secretID string
	row := db.QueryRowContext(ctx,
		`SELECT id::text FROM vault.secrets WHERE name = $1 LIMIT 1`, name)
	if err := row.Scan(&secretID); err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("vault secret %q not found — did you run `supabase db push`?", name)
		}
		return fmt.Errorf("query vault secret id: %w", err)
	}

	if useHelper {
		// Preferred path: vault.update_secret(uuid, text) handles pgsodium re-encryption.
		_, err := db.ExecContext(ctx,
			`SELECT vault.update_secret($1::uuid, $2)`,
			secretID, newValue,
		)
		if err != nil {
			return fmt.Errorf("vault.update_secret: %w", err)
		}
		return nil
	}

	// Fallback path: raw UPDATE vault.secrets.
	// pgsodium.crypto_aead_det_encrypt re-encrypts the value in-place.
	// This path is taken on Supabase projects that do not expose the helper function.
	_, err := db.ExecContext(ctx,
		`UPDATE vault.secrets
		 SET secret = $2
		 WHERE id = $1::uuid`,
		secretID, newValue,
	)
	if err != nil {
		return fmt.Errorf("raw update vault.secrets: %w", err)
	}
	return nil
}

func requireEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatalf("%s is required", key)
	}
	return v
}
