package main

import (
	"context"
	"database/sql"
	"os"
	"testing"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUpdateVaultSecret_MissingRow verifies that updateVaultSecret returns an
// error containing "not found" when the named secret does not exist.
// Requires SUPABASE_DB_URL to be set; skips otherwise.
func TestUpdateVaultSecret_MissingRow(t *testing.T) {
	dbURL := os.Getenv("SUPABASE_DB_URL")
	if dbURL == "" {
		t.Skip("requires SUPABASE_DB_URL")
	}

	db, err := sql.Open("postgres", dbURL)
	require.NoError(t, err)
	defer db.Close()

	ctx := context.Background()
	if err := db.PingContext(ctx); err != nil {
		t.Skipf("SUPABASE_DB_URL not reachable: %v", err)
	}

	// Use a name that should not exist.
	err = updateVaultSecret(ctx, db, "pairly_nonexistent_test_secret_b3", "value", true)
	require.Error(t, err, "missing row must return an error")
	assert.Contains(t, err.Error(), "not found", "error must mention not found")
}
