package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	if err := db.PingContext(ctx); err != nil {
		t.Skipf("SUPABASE_DB_URL not reachable: %v", err)
	}

	// Use a name that should not exist.
	err = updateVaultSecret(ctx, db, "pairly_nonexistent_test_secret_b3", "value", true)
	require.Error(t, err, "missing row must return an error")
	assert.Contains(t, err.Error(), "not found", "error must mention not found")
}

// configureThirdPartyAuthWithBase is a test-only variant that uses a custom
// base URL instead of the hardcoded "https://api.supabase.com".
// This mirrors the production logic exactly, pointing HTTP calls at a fake server.
func configureThirdPartyAuthWithBase(
	ctx context.Context,
	baseURL string,
	accessToken, projectRef, jwksURL, issuerURL string,
) error {
	endpointPath := fmt.Sprintf("/v1/projects/%s/config/auth/third-party-auth", projectRef)

	client := &http.Client{}

	getReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+endpointPath, nil)
	if err != nil {
		return fmt.Errorf("build GET request: %w", err)
	}
	getReq.Header.Set("Authorization", "Bearer "+accessToken)
	getReq.Header.Set("Content-Type", "application/json")

	getResp, err := client.Do(getReq)
	if err != nil {
		return fmt.Errorf("GET third-party-auth: %w", err)
	}
	defer func() { _ = getResp.Body.Close() }()

	if getResp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET third-party-auth: status %d", getResp.StatusCode)
	}

	var providers []struct {
		OIDCIssuerURL string `json:"oidc_issuer_url"`
	}
	if err := json.NewDecoder(getResp.Body).Decode(&providers); err != nil {
		return fmt.Errorf("decode GET response: %w", err)
	}
	for _, p := range providers {
		if p.OIDCIssuerURL == issuerURL {
			return nil // already configured
		}
	}

	payload, _ := json.Marshal(map[string]string{
		"jwks_url":        jwksURL,
		"oidc_issuer_url": issuerURL,
	})

	postReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+endpointPath,
		bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build POST request: %w", err)
	}
	postReq.Header.Set("Authorization", "Bearer "+accessToken)
	postReq.Header.Set("Content-Type", "application/json")

	postResp, err := client.Do(postReq)
	if err != nil {
		return fmt.Errorf("POST third-party-auth: %w", err)
	}
	defer func() { _ = postResp.Body.Close() }()

	postBody, err := io.ReadAll(postResp.Body)
	if err != nil {
		return fmt.Errorf("read POST response: %w", err)
	}

	switch postResp.StatusCode {
	case http.StatusOK, http.StatusCreated:
		return nil
	case http.StatusUnprocessableEntity:
		return fmt.Errorf(
			"Supabase could not fetch your JWKS URL (%s) — is it publicly reachable over HTTPS? Raw response: %s",
			jwksURL, string(postBody),
		)
	default:
		return fmt.Errorf("POST third-party-auth: status %d: %s", postResp.StatusCode, string(postBody))
	}
}

// TestConfigureThirdPartyAuth_AlreadyConfigured verifies that when the GET
// returns the issuer already present, no POST is made and nil error is returned.
func TestConfigureThirdPartyAuth_AlreadyConfigured(t *testing.T) {
	const issuer = "https://test.pairly.fit"

	postCalled := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			data, _ := json.Marshal([]map[string]string{{"oidc_issuer_url": issuer}})
			_, _ = w.Write(data)
		case http.MethodPost:
			postCalled <- struct{}{}
			w.WriteHeader(http.StatusCreated)
		}
	}))
	defer srv.Close()

	err := configureThirdPartyAuthWithBase(
		context.Background(),
		srv.URL,
		"token", "proj-ref",
		"https://test.pairly.fit/.well-known/jwks.json",
		issuer,
	)
	assert.NoError(t, err, "already configured must return nil error")
	select {
	case <-postCalled:
		t.Error("POST must NOT be called when issuer already configured")
	default:
		// good — no POST made
	}
}

// TestConfigureThirdPartyAuth_AddsProvider verifies that when the GET returns
// an empty list, a POST is made with correct body and nil error returned.
func TestConfigureThirdPartyAuth_AddsProvider(t *testing.T) {
	const (
		issuer  = "https://new.pairly.fit"
		jwksURL = "https://new.pairly.fit/.well-known/jwks.json"
	)

	// Use a channel to safely pass the decoded body from the handler goroutine.
	postedBodyCh := make(chan map[string]string, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("[]"))
		case http.MethodPost:
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			postedBodyCh <- body
			w.WriteHeader(http.StatusCreated)
		}
	}))
	defer srv.Close()

	err := configureThirdPartyAuthWithBase(
		context.Background(),
		srv.URL,
		"token", "proj-ref",
		jwksURL, issuer,
	)
	assert.NoError(t, err)

	select {
	case postedBody := <-postedBodyCh:
		assert.Equal(t, jwksURL, postedBody["jwks_url"])
		assert.Equal(t, issuer, postedBody["oidc_issuer_url"])
	default:
		t.Error("POST must be called when issuer not yet configured")
	}
}

// TestConfigureThirdPartyAuth_422FetchFailure verifies that a 422 from POST
// returns an error containing "publicly reachable over HTTPS".
func TestConfigureThirdPartyAuth_422FetchFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("[]"))
		case http.MethodPost:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message":"Fetching of the JWT signing keys (JWKS) for this Third-Party Auth integration failed."}`))
		}
	}))
	defer srv.Close()

	err := configureThirdPartyAuthWithBase(
		context.Background(),
		srv.URL,
		"token", "proj-ref",
		"https://unreachable.example.com/.well-known/jwks.json",
		"https://unreachable.example.com",
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "publicly reachable over HTTPS")
}

// TestConfigureThirdPartyAuth_UnknownFieldNamePostsAnyway verifies graceful behavior
// when Supabase's GET response uses an unexpected field name (e.g. "issuer_url"
// instead of "oidc_issuer_url"). The decoder silently produces empty structs;
// the idempotency check then sees no match and POSTs cleanly. Importantly,
// this must NOT panic or return an error before the POST is attempted.
//
// This guards against the spec's known soft spot (Forge flag #1): the GET response
// field name is inferred, not confirmed against the live Management API.
func TestConfigureThirdPartyAuth_UnknownFieldNamePostsAnyway(t *testing.T) {
	const issuer = "https://test.pairly.fit"

	postCalled := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			// Return a provider with a DIFFERENT field name than the code expects.
			// The decoder will produce a struct with OIDCIssuerURL == "", so
			// the idempotency check skips it and the code proceeds to POST.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"issuer_url":"https://test.pairly.fit","jwks_url":"https://x.fit/jwks.json"}]`))
		case http.MethodPost:
			postCalled <- struct{}{}
			w.WriteHeader(http.StatusCreated)
		}
	}))
	defer srv.Close()

	err := configureThirdPartyAuthWithBase(
		context.Background(),
		srv.URL,
		"token", "proj-ref",
		"https://test.pairly.fit/.well-known/jwks.json",
		issuer,
	)
	assert.NoError(t, err, "must not panic or error on unknown GET field shape")
	select {
	case <-postCalled:
		// good — code defaults to POSTing when no match is found
	default:
		t.Error("POST must be called when GET response uses unknown field name")
	}
}

// TestConfigureThirdPartyAuth_GETFailure verifies that a 500 on GET returns an error.
func TestConfigureThirdPartyAuth_GETFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	err := configureThirdPartyAuthWithBase(
		context.Background(),
		srv.URL,
		"token", "proj-ref",
		"https://test.pairly.fit/.well-known/jwks.json",
		"https://test.pairly.fit",
	)
	require.Error(t, err)
}
