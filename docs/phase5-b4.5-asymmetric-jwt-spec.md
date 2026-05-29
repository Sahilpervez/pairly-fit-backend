# Phase 5 — B4.5 Asymmetric JWT Signing (ES256 + JWKS): Implementation Spec

**Status:** ready for Forge
**Design source:** `docs/phase5-b4.5-asymmetric-jwt-design.md`
**Author:** Quill
**Date:** 2026-05-27

---

## 1. Purpose and Scope

B4.5 switches the Go API's Supabase JWT minting from HS256 (shared secret) to ES256 (ECDSA P-256, asymmetric). It adds a public `GET /.well-known/jwks.json` endpoint and extends `cmd/supabase-setup` to register the JWKS issuer with Supabase's Management API automatically.

Deliverable groups:

1. **Key-generation helper** — `scripts/gen-supabase-jwt-key.sh` + `Makefile` target `gen-supabase-jwt-key`. Produces `secrets/supabase-jwt-private.pem` (PKCS#8 EC P-256) and `secrets/supabase-jwt-kid` (UUID v4).
2. **`internal/auth/supabase_jwt.go` modifications** — replace HS256 with ES256; add `LoadECPrivateKey`, `jwkEncodeCoord`, `JWK` type, and `PublicJWKs()` method. Hard cutover: no HS256 fallback in Go.
3. **`internal/auth/jwks_handler.go` (new)** — `JWKSHandler` serving `GET /.well-known/jwks.json` with correct JWKS shape, Cache-Control headers, and nil-safe soft-fail behavior.
4. **`cmd/supabase-setup` extension** — new `configureThirdPartyAuth` function using the Supabase Management API; wired after the existing Vault step.
5. **Config + env example** — five new `Supabase` config fields; three new env vars documented in `.env.example`.

This phase has **zero Supabase schema migrations**. There are no new SQL files. Supabase-side configuration is done entirely via the Management API from `cmd/supabase-setup` (or the Dashboard fallback). No `supabase db push` required.

One PR. No sub-phases.

---

## 2. File-by-File Spec

---

### Group 1: Key-generation helper

---

#### `scripts/gen-supabase-jwt-key.sh` (new)

The Makefile does not currently reference any `scripts/` directory, but no pattern prohibits adding one. Using a bash script keeps the generation logic visible and independently runnable.

```bash
#!/usr/bin/env bash
# scripts/gen-supabase-jwt-key.sh
#
# Generates an ECDSA P-256 keypair (PKCS#8 PEM) and a UUID v4 kid for
# Supabase JWT signing (Phase 5 B4.5 ES256 migration).
#
# Usage:
#   ./scripts/gen-supabase-jwt-key.sh        # prompts before overwriting existing key
#   ./scripts/gen-supabase-jwt-key.sh -f     # force-overwrite without prompting
#
# Outputs:
#   secrets/supabase-jwt-private.pem  — PKCS#8-encoded EC P-256 private key (no passphrase)
#   secrets/supabase-jwt-kid          — UUID v4 (lowercase, no trailing newline)
#
# If you prefer to run the OpenSSL commands by hand:
#   openssl ecparam -name prime256v1 -genkey -noout -out /tmp/sb-jwt-sec1.pem
#   openssl pkcs8 -topk8 -nocrypt -in /tmp/sb-jwt-sec1.pem -out secrets/supabase-jwt-private.pem
#   rm /tmp/sb-jwt-sec1.pem
#   uuidgen | tr 'A-Z' 'a-z' > secrets/supabase-jwt-kid
#
# Verify the key (should show "ASN1 OID: prime256v1" and "NIST CURVE: P-256"):
#   openssl pkey -in secrets/supabase-jwt-private.pem -noout -text

set -euo pipefail

FORCE=0
if [[ "${1:-}" == "-f" ]]; then
  FORCE=1
fi

mkdir -p secrets

PRIVATE_KEY_FILE="secrets/supabase-jwt-private.pem"
KID_FILE="secrets/supabase-jwt-kid"

if [[ -f "$PRIVATE_KEY_FILE" && "$FORCE" -eq 0 ]]; then
  echo ""
  echo "WARNING: $PRIVATE_KEY_FILE already exists."
  echo "Overwriting rotates the signing key. All in-flight JWTs will be"
  echo "unverifiable until the new JWKS is fetched by Supabase."
  echo ""
  read -r -p "Overwrite? [y/N] " answer
  case "$answer" in
    [yY][eE][sS]|[yY]) ;;
    *)
      echo "Aborted. Existing key is unchanged."
      exit 0
      ;;
  esac
fi

echo "Generating ECDSA P-256 keypair..."

# Step 1: generate raw EC key in SEC1 format
TMP_SEC1=$(mktemp /tmp/sb-jwt-sec1-XXXXXX.pem)
openssl ecparam -name prime256v1 -genkey -noout -out "$TMP_SEC1"

# Step 2: convert to PKCS#8 (unencrypted) — the format Go's x509.ParsePKCS8PrivateKey reads
openssl pkcs8 -topk8 -nocrypt -in "$TMP_SEC1" -out "$PRIVATE_KEY_FILE"
rm -f "$TMP_SEC1"

echo "wrote $PRIVATE_KEY_FILE"

# Step 3: generate a stable UUID v4 kid
if command -v uuidgen &>/dev/null; then
  uuidgen | tr 'A-Z' 'a-z' | tr -d '\n' > "$KID_FILE"
elif command -v python3 &>/dev/null; then
  python3 -c "import uuid; print(str(uuid.uuid4()), end='')" > "$KID_FILE"
else
  echo "ERROR: neither uuidgen nor python3 found; cannot generate UUID kid."
  echo "Run manually: uuidgen | tr 'A-Z' 'a-z' > $KID_FILE"
  exit 1
fi

echo "wrote $KID_FILE: $(cat "$KID_FILE")"
echo ""
echo "Verify the key (should show prime256v1 / P-256):"
echo "  openssl pkey -in $PRIVATE_KEY_FILE -noout -text"
```

The script:
- Refuses to overwrite an existing key without confirmation (or `-f`).
- Generates PKCS#8 format directly (no SEC1 file left on disk).
- Derives the kid via `uuidgen` or `python3 uuid` as fallback.
- Is idempotent in the sense that re-running (and confirming) regenerates cleanly.

`.gitignore` status: `/secrets` is already on line 32 of `.gitignore`. The entire directory is ignored. No change needed.

---

#### `Makefile` — add `gen-supabase-jwt-key` target

Add after the existing `docker-down` target:

```make
.PHONY: gen-supabase-jwt-key
gen-supabase-jwt-key:
	@bash scripts/gen-supabase-jwt-key.sh $(if $(F),-f,)
```

Usage:
- `make gen-supabase-jwt-key` — prompts before overwriting.
- `make gen-supabase-jwt-key F=1` — force-overwrite.

Also update the `.PHONY` line at the top to include `gen-supabase-jwt-key`.

---

### Group 2: `internal/auth/supabase_jwt.go` modifications

This is the core of the PR. Replace the file's body in-place; do NOT create a new file.

#### Struct changes

Before:
```go
type SupabaseJWTService struct {
    secret []byte
    ttl    time.Duration
    issuer string
}
```

After:
```go
type SupabaseJWTService struct {
    privateKey *ecdsa.PrivateKey
    kid        string
    issuer     string        // SUPABASE_JWKS_ISSUER, e.g. "https://api.pairly.fit"
    ttl        time.Duration
}
```

#### New types and helpers (add at package level, same file)

```go
// JWK is the JSON shape of a single JWKS entry per RFC 7517 / 7518.
type JWK struct {
    Kty string `json:"kty"`
    Alg string `json:"alg"`
    Crv string `json:"crv"`
    Use string `json:"use"`
    Kid string `json:"kid"`
    X   string `json:"x"`
    Y   string `json:"y"`
}

// LoadECPrivateKey parses a PEM block containing an EC private key.
// Accepts PKCS#8 ("BEGIN PRIVATE KEY") and SEC1 ("BEGIN EC PRIVATE KEY").
// Rejects RSA and any non-P-256 EC curve.
func LoadECPrivateKey(pemBytes []byte) (*ecdsa.PrivateKey, error) {
    block, _ := pem.Decode(pemBytes)
    if block == nil {
        return nil, fmt.Errorf("decoding PEM block: no PEM data found")
    }
    var (
        key any
        err error
    )
    switch block.Type {
    case "PRIVATE KEY":
        key, err = x509.ParsePKCS8PrivateKey(block.Bytes)
    case "EC PRIVATE KEY":
        key, err = x509.ParseECPrivateKey(block.Bytes)
    default:
        return nil, fmt.Errorf("unsupported PEM type %q (want PRIVATE KEY or EC PRIVATE KEY)", block.Type)
    }
    if err != nil {
        return nil, fmt.Errorf("parsing key bytes: %w", err)
    }
    ec, ok := key.(*ecdsa.PrivateKey)
    if !ok {
        return nil, fmt.Errorf("parsed key is not ECDSA (got %T)", key)
    }
    if ec.Curve != elliptic.P256() {
        return nil, fmt.Errorf("unsupported curve %s (want P-256 for ES256)", ec.Curve.Params().Name)
    }
    return ec, nil
}

// jwkEncodeCoord left-pads the big.Int byte representation to 32 bytes
// and base64url-encodes (no padding) per RFC 7518 §6.2.1.2.
// P-256 coordinates are always 32 bytes; big.Int.Bytes() strips leading zeros,
// which would produce a malformed JWK — FillBytes prevents that.
func jwkEncodeCoord(coord *big.Int) string {
    b := coord.FillBytes(make([]byte, 32))
    return base64.RawURLEncoding.EncodeToString(b)
}
```

#### `NewSupabaseJWTService` replacement

The external signature `func NewSupabaseJWTService(cfg *config.Config) (*SupabaseJWTService, error)` is unchanged.

Logic:

1. Resolve private key bytes (precedence order):
   a. `cfg.Supabase.JWTPrivateKeyPEM` non-empty → parse inline.
   b. Else resolve file path: use `cfg.Supabase.JWTPrivateKeyPath` if non-empty, else default `"secrets/supabase-jwt-private.pem"`.
   c. Read file at path. If `os.IsNotExist(err)`, return `nil, fmt.Errorf("supabase ES256 private key not found at %s — run make gen-supabase-jwt-key", path)`.
2. Call `LoadECPrivateKey(pemBytes)` — propagate error.
3. Resolve kid (same precedence):
   a. `cfg.Supabase.JWTKid` non-empty → use as-is.
   b. Else resolve path: `cfg.Supabase.JWTKidPath` if non-empty, else default `"secrets/supabase-jwt-kid"`.
   c. Read file; trim whitespace. If empty after trim, return `nil, fmt.Errorf("supabase JWT kid is empty — check %s", kidPath)`.
4. Validate `cfg.Supabase.JWKSIssuer`. If empty, return `nil, fmt.Errorf("SUPABASE_JWKS_ISSUER is required when ES256 private key is configured")`.
5. Resolve TTL (`cfg.Supabase.JWTTokenTTL`; default 1h if zero).
6. Return `&SupabaseJWTService{privateKey, kid, issuer, ttl}`.

All errors from steps 1–4 cause soft-fail in `cmd/api/main.go` (existing pattern, no change needed there).

**Decision confirmed: hard cutover.** `NewSupabaseJWTService` never falls back to HS256. The legacy `JWTSecret` field stays in config for the migration window (removed in a follow-up commit post-deploy per §F.6 of the design).

#### `MintToken` replacement

```go
func (s *SupabaseJWTService) MintToken(userID uuid.UUID) (token string, expiresIn int64, err error) {
    now := time.Now()
    exp := now.Add(s.ttl)

    claims := supabaseClaims{
        RegisteredClaims: jwt.RegisteredClaims{
            Subject:   userID.String(),
            Audience:  jwt.ClaimStrings{"authenticated"},
            Issuer:    s.issuer,               // now a URL, not the literal "pairly-fit-api"
            IssuedAt:  jwt.NewNumericDate(now),
            ExpiresAt: jwt.NewNumericDate(exp),
        },
        Role: "authenticated",
    }

    t := jwt.NewWithClaims(jwt.SigningMethodES256, claims) // ES256
    t.Header["kid"] = s.kid                                // kid in header

    signed, err := t.SignedString(s.privateKey)
    if err != nil {
        return "", 0, fmt.Errorf("signing supabase token: %w", err)
    }
    return signed, int64(s.ttl.Seconds()), nil
}
```

#### New method: `PublicJWKs()`

```go
// PublicJWKs returns the JWKS entries for this service.
// Returns a single-element slice in v1 (multi-key rotation is deferred).
func (s *SupabaseJWTService) PublicJWKs() []JWK {
    pub := &s.privateKey.PublicKey
    return []JWK{{
        Kty: "EC",
        Alg: "ES256",
        Crv: "P-256",
        Use: "sig",
        Kid: s.kid,
        X:   jwkEncodeCoord(pub.X),
        Y:   jwkEncodeCoord(pub.Y),
    }}
}
```

#### Imports needed in `supabase_jwt.go`

Add: `"crypto/ecdsa"`, `"crypto/elliptic"`, `"crypto/x509"`, `"encoding/base64"`, `"encoding/pem"`, `"math/big"`, `"os"`, `"strings"` (for `strings.TrimSpace` on kid file read).

Remove: none (jwt/v5 and uuid already present; `fmt` and `time` stay).

---

### Group 3: `internal/auth/jwks_handler.go` (new)

```go
package auth

import (
    "encoding/json"
    "net/http"

    "github.com/gin-gonic/gin"
)

// JWKSHandler serves the public JWKS document at GET /.well-known/jwks.json.
// It is nil-safe: when svc is nil (soft-fail startup), it returns {"keys":[]}
// with HTTP 200 so Supabase does not mark the issuer as permanently unhealthy.
type JWKSHandler struct {
    svc *SupabaseJWTService
}

// NewJWKSHandler creates a JWKSHandler. svc may be nil.
func NewJWKSHandler(svc *SupabaseJWTService) *JWKSHandler {
    return &JWKSHandler{svc: svc}
}

// Register mounts the JWKS route on rg (expected to be the root group).
func (h *JWKSHandler) Register(rg *gin.RouterGroup) {
    rg.GET("/.well-known/jwks.json", h.jwks)
}

func (h *JWKSHandler) jwks(c *gin.Context) {
    c.Header("Cache-Control", "public, max-age=3600")

    var keys []JWK
    if h.svc != nil {
        keys = h.svc.PublicJWKs()
    } else {
        keys = []JWK{}
    }

    // Use encoding/json directly to guarantee the exact shape.
    // gin.JSON also works, but being explicit here makes the handler self-contained.
    body, _ := json.Marshal(map[string]any{"keys": keys})
    c.Data(http.StatusOK, "application/json; charset=utf-8", body)
}
```

Note: `json.Marshal` on a non-nil `[]JWK{}` produces `{"keys":[]}` (not `{"keys":null}`). This is correct — Supabase expects an array. The `_ =` on the marshal error is acceptable because `JWK` is a fixed struct with only string fields; marshal cannot fail.

---

### Group 4: `internal/server/server.go` modifications

Add one new public method. The design specifies `RegisterPublicWellKnown`. The existing `RegisterV1Routes` is the pattern to mirror.

```go
// RegisterPublicWellKnown mounts routes at the root (/) of the server, outside /api/v1.
// Use for RFC 8615 well-known URIs such as /.well-known/jwks.json.
func (s *Server) RegisterPublicWellKnown(fn func(rg *gin.RouterGroup)) {
    root := s.router.Group("")
    fn(root)
}
```

No other changes to `server.go`.

---

### Group 5: `cmd/api/main.go` modifications

Two additions. The existing soft-fail block for `supabaseJWT` is unchanged.

**Addition 1 — construct JWKSHandler** (immediately after the `supabaseJWT` soft-fail block, before `outboxRepo`):

```go
jwksH := auth.NewJWKSHandler(supabaseJWT) // nil-safe; serves {"keys":[]} on soft-fail
```

**Addition 2 — mount well-known route** (after `srv.RegisterV1Routes(...)`):

```go
srv.RegisterPublicWellKnown(func(rg *gin.RouterGroup) {
    jwksH.Register(rg)
})
```

No changes to `wireRoutes` signature. No new imports beyond `auth` which is already imported.

---

### Group 6: `cmd/supabase-setup/main.go` extension

#### New env vars consumed

Three new required env vars for the third-party-auth step:

| Var | Required | Source |
|---|---|---|
| `SUPABASE_ACCESS_TOKEN` | yes | Personal Access Token from Supabase Dashboard |
| `SUPABASE_PROJECT_REF` | yes | Project reference string (e.g. `zhuqlquisogwhnlpnrwx`) |
| `SUPABASE_JWKS_URL` | yes | Full public HTTPS URL of the JWKS endpoint (e.g. `https://api.pairly.fit/.well-known/jwks.json`) |
| `SUPABASE_JWKS_ISSUER` | yes | The `iss` value in minted JWTs; must match `SUPABASE_JWKS_ISSUER` in Go config |

These are loaded with `requireEnv` (same helper already in the file).

#### `main()` additions

After the existing `slogger.Info("supabase-setup complete", "secrets_written", 2)` line, add:

```go
// Step 2: Configure Supabase third-party JWT issuer via Management API.
accessToken := requireEnv("SUPABASE_ACCESS_TOKEN")
projectRef  := requireEnv("SUPABASE_PROJECT_REF")
jwksURL     := requireEnv("SUPABASE_JWKS_URL")
jwksIssuer  := requireEnv("SUPABASE_JWKS_ISSUER")

if _, err := url.ParseRequestURI(jwksURL); err != nil {
    slogger.Error("SUPABASE_JWKS_URL is not a valid URL", "error", err)
    os.Exit(1)
}
if _, err := url.ParseRequestURI(jwksIssuer); err != nil {
    slogger.Error("SUPABASE_JWKS_ISSUER is not a valid URL", "error", err)
    os.Exit(1)
}

if err := configureThirdPartyAuth(ctx, slogger, accessToken, projectRef, jwksURL, jwksIssuer); err != nil {
    slogger.Error("configure third-party auth", "error", err)
    os.Exit(1)
}
slogger.Info("supabase third-party auth configured",
    "jwks_url",    jwksURL,
    "issuer_host", mustHost(jwksIssuer),
)

slogger.Info("supabase-setup complete", "steps", "vault+third-party-auth")
```

Replace the old `slogger.Info("supabase-setup complete", ...)` line with the block above (it now falls at the end).

Also add a helper `mustHost(rawURL string) string` at the bottom of the file that returns the host portion of a URL for safe logging (mirrors the existing `parsed.Host` pattern).

#### New function: `configureThirdPartyAuth`

```go
// configureThirdPartyAuth registers our JWKS issuer with the Supabase Management API.
// It is idempotent: if the issuer is already configured, it logs and returns nil.
//
// API reference (confirmed available on Free tier, 2026-05-27):
//   GET  https://api.supabase.com/v1/projects/{ref}/config/auth/third-party-auth
//   POST https://api.supabase.com/v1/projects/{ref}/config/auth/third-party-auth
//
// Failure surface:
//   - HTTP 422 with "Fetching of the JWT signing keys (JWKS) for this Third-Party Auth
//     integration failed." means Supabase could not reach or parse the JWKS URL.
//     Most likely cause: jwksURL is not yet publicly reachable over HTTPS.
func configureThirdPartyAuth(
    ctx context.Context,
    log *slog.Logger,
    accessToken, projectRef, jwksURL, issuerURL string,
) error {
    baseURL := "https://api.supabase.com"
    endpointPath := fmt.Sprintf("/v1/projects/%s/config/auth/third-party-auth", projectRef)

    // Step 1: GET — list existing providers to check idempotency.
    getReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+endpointPath, nil)
    if err != nil {
        return fmt.Errorf("build GET request: %w", err)
    }
    getReq.Header.Set("Authorization", "Bearer "+accessToken)
    getReq.Header.Set("Content-Type", "application/json")

    httpClient := &http.Client{Timeout: 15 * time.Second}
    getResp, err := httpClient.Do(getReq)
    if err != nil {
        return fmt.Errorf("GET third-party-auth: %w", err)
    }
    defer getResp.Body.Close()

    getBody, err := io.ReadAll(getResp.Body)
    if err != nil {
        return fmt.Errorf("read GET response: %w", err)
    }
    if getResp.StatusCode != http.StatusOK {
        return fmt.Errorf("GET third-party-auth: status %d: %s", getResp.StatusCode, string(getBody))
    }

    // Step 2: parse provider list; check if our issuer is already present.
    var providers []struct {
        OIDCIssuerURL string `json:"oidc_issuer_url"`
    }
    if err := json.Unmarshal(getBody, &providers); err != nil {
        return fmt.Errorf("decode GET response: %w", err)
    }
    for _, p := range providers {
        if p.OIDCIssuerURL == issuerURL {
            log.Info("third-party auth already configured for issuer — skipping POST",
                "issuer", issuerURL,
            )
            return nil
        }
    }

    // Step 3: POST to register the new provider.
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

    postResp, err := httpClient.Do(postReq)
    if err != nil {
        return fmt.Errorf("POST third-party-auth: %w", err)
    }
    defer postResp.Body.Close()

    postBody, err := io.ReadAll(postResp.Body)
    if err != nil {
        return fmt.Errorf("read POST response: %w", err)
    }

    switch postResp.StatusCode {
    case http.StatusOK, http.StatusCreated:
        return nil
    case http.StatusUnprocessableEntity:
        // Supabase returns 422 when it cannot fetch/parse the JWKS URL.
        // Surface a clear message: the URL must be publicly reachable over HTTPS.
        return fmt.Errorf(
            "Supabase could not fetch your JWKS URL (%s) — is it publicly reachable over HTTPS? "+
                "For local dev, start a cloudflared tunnel first. Raw response: %s",
            jwksURL, string(postBody),
        )
    default:
        return fmt.Errorf("POST third-party-auth: status %d: %s", postResp.StatusCode, string(postBody))
    }
}

func mustHost(rawURL string) string {
    u, err := url.ParseRequestURI(rawURL)
    if err != nil {
        return rawURL
    }
    return u.Host
}
```

**Import additions for `cmd/supabase-setup/main.go`:** `"bytes"`, `"encoding/json"`, `"io"`, `"net/http"`. All others (`context`, `fmt`, `log`, `log/slog`, `net/url`, `os`, `time`) are already present.

---

### Group 7: `internal/config/config.go` modifications

Add five new fields to the `Supabase` struct:

```go
Supabase struct {
    URL            string
    ServiceRoleKey string
    AnonKey        string

    // --- HS256 path (kept for the migration overlap window — see B4.5 §F) ---
    // Remove in the follow-up commit ~2h post-deploy once all in-flight HS256 tokens expire.
    JWTSecret      string

    // --- ES256 path (B4.5) ---
    // Inline PEM string — CI/secret-manager escape hatch; takes precedence over path.
    JWTPrivateKeyPEM  string // SUPABASE_JWT_PRIVATE_KEY_PEM
    // Filesystem path to the PKCS#8 PEM; default secrets/supabase-jwt-private.pem.
    JWTPrivateKeyPath string // SUPABASE_JWT_PRIVATE_KEY_PATH
    // Inline kid string — takes precedence over path.
    JWTKid            string // SUPABASE_JWT_KID
    // Filesystem path to the kid file; default secrets/supabase-jwt-kid.
    JWTKidPath        string // SUPABASE_JWT_KID_PATH
    // Issuer URL embedded in the JWT iss claim; must match the Supabase third-party config.
    JWKSIssuer        string // SUPABASE_JWKS_ISSUER

    JWTTokenTTL    time.Duration
    WebhookSecret  string
    WebhookURL     string
    DBUrl          string
}
```

In `Load()`, add after the existing `cfg.Supabase.JWTSecret = getEnv(...)` line:

```go
cfg.Supabase.JWTPrivateKeyPEM  = getEnv("SUPABASE_JWT_PRIVATE_KEY_PEM", "")
cfg.Supabase.JWTPrivateKeyPath = getEnv("SUPABASE_JWT_PRIVATE_KEY_PATH", "secrets/supabase-jwt-private.pem")
cfg.Supabase.JWTKid            = getEnv("SUPABASE_JWT_KID", "")
cfg.Supabase.JWTKidPath        = getEnv("SUPABASE_JWT_KID_PATH", "secrets/supabase-jwt-kid")
cfg.Supabase.JWKSIssuer        = getEnv("SUPABASE_JWKS_ISSUER", "")
```

No new `required` guards in `Load()` — all five fields are optional at config load time. `NewSupabaseJWTService` performs its own validation and errors into the soft-fail path if any required value is missing.

---

### Group 8: `.env.example` modifications

Replace the existing `SUPABASE_JWT_SECRET` line block (lines 22–24) with:

```dotenv
# SUPABASE_JWT_SECRET is deprecated (HS256 legacy). Kept in config during the
# B4.5 migration overlap window (≈2h post-deploy). Remove after all in-flight
# HS256 tokens expire. See docs/phase5-b4.5-asymmetric-jwt-design.md §F.
# SUPABASE_JWT_SECRET=your-supabase-jwt-secret

# --- Phase 5 B4.5: ES256 asymmetric JWT signing ---
# Run `make gen-supabase-jwt-key` to create secrets/supabase-jwt-private.pem and
# secrets/supabase-jwt-kid. Both files are gitignored (secrets/ directory).

# Filesystem path to the PKCS#8 EC P-256 private key (default shown).
SUPABASE_JWT_PRIVATE_KEY_PATH=secrets/supabase-jwt-private.pem

# Filesystem path to the UUID v4 kid file (default shown).
SUPABASE_JWT_KID_PATH=secrets/supabase-jwt-kid

# Issuer URL embedded in JWT iss claim. Must match the SUPABASE_JWKS_ISSUER value
# registered in Supabase via cmd/supabase-setup (or Dashboard fallback).
# Local dev: use your cloudflared tunnel root URL (same tunnel as B3 webhook).
# Prod: stable API URL.
SUPABASE_JWKS_ISSUER=https://your-tunnel.trycloudflare.com

# Inline PEM override — for CI / secret managers that inject env vars, not files.
# If set, takes precedence over SUPABASE_JWT_PRIVATE_KEY_PATH.
# SUPABASE_JWT_PRIVATE_KEY_PEM=

# Inline kid override — same precedence as above.
# SUPABASE_JWT_KID=
```

Also add to the existing B3 block (after `SUPABASE_DB_URL`):

```dotenv
# --- Phase 5 B4.5: Supabase Management API (for cmd/supabase-setup third-party auth step) ---
# Personal Access Token from https://supabase.com/dashboard/account/tokens
SUPABASE_ACCESS_TOKEN=your-supabase-personal-access-token

# Project reference string (the subdomain prefix of your Supabase URL).
# Example: if SUPABASE_URL=https://zhuqlquisogwhnlpnrwx.supabase.co then
#          SUPABASE_PROJECT_REF=zhuqlquisogwhnlpnrwx
SUPABASE_PROJECT_REF=your-project-ref

# Full HTTPS URL of your JWKS endpoint (registered with Supabase via supabase-setup).
# Must be publicly reachable by Supabase servers.
# Local dev: https://your-tunnel.trycloudflare.com/.well-known/jwks.json
# Prod:      https://api.pairly.fit/.well-known/jwks.json
SUPABASE_JWKS_URL=https://your-tunnel.trycloudflare.com/.well-known/jwks.json
```

---

## 3. Migration / SQL Summary

**This phase has zero Supabase schema migrations.**

No SQL files are added, modified, or applied via `supabase db push`. The Supabase-side configuration (third-party JWT issuer registration) is done entirely via the Management API from `cmd/supabase-setup`. The Go service itself has no new DB-resident state.

Running total of Supabase migrations after B4.5 (unchanged from B4):
- `20260525000001_chat_schema_baseline.sql` (B1)
- `20260525000002_chat_rls.sql` (B1)
- `20260526000001_webhook_vault_placeholders.sql` (B3)
- `20260526000002_message_webhook_trigger.sql` (B3)
- `20260527000001_chat_attachments_bucket.sql` (B4)

---

## 4. New Environment Variables

| Variable | Where used | Default | Required? |
|---|---|---|---|
| `SUPABASE_JWT_PRIVATE_KEY_PATH` | `config.go` → `NewSupabaseJWTService` | `secrets/supabase-jwt-private.pem` | No (soft-fail if missing) |
| `SUPABASE_JWT_PRIVATE_KEY_PEM` | `config.go` → `NewSupabaseJWTService` | — | No (CI override) |
| `SUPABASE_JWT_KID_PATH` | `config.go` → `NewSupabaseJWTService` | `secrets/supabase-jwt-kid` | No (soft-fail if missing) |
| `SUPABASE_JWT_KID` | `config.go` → `NewSupabaseJWTService` | — | No (inline override) |
| `SUPABASE_JWKS_ISSUER` | `config.go` → `NewSupabaseJWTService` + `cmd/supabase-setup` | — | Yes when ES256 is in use |
| `SUPABASE_ACCESS_TOKEN` | `cmd/supabase-setup` only | — | Yes for `supabase-setup` |
| `SUPABASE_PROJECT_REF` | `cmd/supabase-setup` only | — | Yes for `supabase-setup` |
| `SUPABASE_JWKS_URL` | `cmd/supabase-setup` only | — | Yes for `supabase-setup` |

`SUPABASE_JWT_SECRET` is deprecated but intentionally kept in config for the migration overlap window.

---

## 5. Acceptance Criteria

Each criterion is individually checkable.

**Key generation:**
- [ ] `make gen-supabase-jwt-key` produces `secrets/supabase-jwt-private.pem` (PKCS#8, "BEGIN PRIVATE KEY" header) and `secrets/supabase-jwt-kid` (single UUID v4 line, lowercase, no trailing newline).
- [ ] `openssl pkey -in secrets/supabase-jwt-private.pem -noout -text` shows `ASN1 OID: prime256v1` and `NIST CURVE: P-256`.
- [ ] Running `make gen-supabase-jwt-key` a second time prompts before overwriting; `-f` flag skips the prompt.
- [ ] `git status` shows `secrets/` as untracked or ignored — the PEM and kid files are never staged.

**API startup — key loaded:**
- [ ] `SUPABASE_JWT_PRIVATE_KEY_PATH=secrets/supabase-jwt-private.pem SUPABASE_JWKS_ISSUER=https://... make run` starts cleanly (no error log for supabase JWT).
- [ ] Startup log includes a line containing the loaded kid value (Forge adds `slogger.Info("supabase es256 jwt loaded", "kid", svc.kid)` after successful construction in `main.go`, or in `NewSupabaseJWTService` — either location is acceptable).

**API startup — soft-fail:**
- [ ] Starting the API with `SUPABASE_JWT_PRIVATE_KEY_PATH=/nonexistent` logs `"supabase jwt minting disabled (soft-fail)"` and does not crash.
- [ ] `POST /api/v1/auth/login` returns HTTP 200 with `supabase_token: ""` and `supabase_token_expires_in: 0` in soft-fail mode.

**JWKS endpoint — key loaded:**
- [ ] `GET /.well-known/jwks.json` returns HTTP 200.
- [ ] Response `Content-Type` is `application/json`.
- [ ] Response `Cache-Control` header is `public, max-age=3600`.
- [ ] Response body parses as `{"keys":[{"kty":"EC","alg":"ES256","crv":"P-256","use":"sig","kid":"<uuid>","x":"<43-char base64url>","y":"<43-char base64url>"}]}`.
- [ ] `x` and `y` values are exactly 43 characters each (32 bytes, base64url no-padding).

**JWKS endpoint — soft-fail:**
- [ ] `GET /.well-known/jwks.json` returns HTTP 200 with `{"keys":[]}` when API started in soft-fail mode.
- [ ] Cache-Control header is still `public, max-age=3600` in soft-fail mode.

**JWT shape:**
- [ ] A token minted via `POST /api/v1/auth/login` or `POST /api/v1/auth/supabase-token` has header `{"alg":"ES256","typ":"JWT","kid":"<uuid>"}` when key is loaded.
- [ ] The `kid` in the token header matches the content of `secrets/supabase-jwt-kid`.
- [ ] Claims body contains: `sub` (user UUID), `aud: ["authenticated"]`, `role: "authenticated"`, `iss` (matches `SUPABASE_JWKS_ISSUER`), `iat`, `exp`.
- [ ] The token verifies with the ECDSA public key derived from `secrets/supabase-jwt-private.pem`.

**`cmd/supabase-setup`:**
- [ ] Running `cmd/supabase-setup` with `SUPABASE_ACCESS_TOKEN`, `SUPABASE_PROJECT_REF`, `SUPABASE_JWKS_URL`, `SUPABASE_JWKS_ISSUER` set calls `configureThirdPartyAuth`.
- [ ] Running `supabase-setup` a second time when the issuer is already registered logs "already configured" and exits 0 (idempotent).
- [ ] Running `supabase-setup` with an unreachable `SUPABASE_JWKS_URL` logs a clear message containing "publicly reachable over HTTPS" and exits non-zero.

**End-to-end smoke:**
- [ ] RLS denial test passes using ES256 tokens (Alice participant 200, Carol non-participant 404) — see §7.

---

## 6. Test Strategy

### `internal/auth/supabase_jwt_test.go` — update existing + add new

All five existing tests keep their `TestSupabaseJWTService_*` names. Their assertions update to the ES256 world. The `buildSupabaseCfg` helper is replaced with `buildES256Cfg`.

**Helper (replace `buildSupabaseCfg`):**

```go
// buildES256Cfg creates a test *ecdsa.PrivateKey, writes it to a temp file,
// and returns a *config.Config pointing at it, plus the key for direct use.
func buildES256Cfg(t *testing.T, ttl time.Duration) (*config.Config, *ecdsa.PrivateKey) {
    t.Helper()
    key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
    require.NoError(t, err)

    // Write PKCS#8 PEM to a temp file
    pkcs8Bytes, err := x509.MarshalPKCS8PrivateKey(key)
    require.NoError(t, err)
    pemBlock := &pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8Bytes}
    tmpFile := filepath.Join(t.TempDir(), "test-private.pem")
    require.NoError(t, os.WriteFile(tmpFile, pem.EncodeToMemory(pemBlock), 0600))

    // Write kid to a separate temp file
    kid := "test-kid-" + uuid.New().String()
    kidFile := filepath.Join(t.TempDir(), "test-kid")
    require.NoError(t, os.WriteFile(kidFile, []byte(kid), 0600))

    cfg := &config.Config{}
    cfg.Supabase.JWTPrivateKeyPath = tmpFile
    cfg.Supabase.JWTKidPath = kidFile
    cfg.Supabase.JWKSIssuer = "https://test.pairly.fit"
    cfg.Supabase.JWTTokenTTL = ttl
    return cfg, key
}
```

**Updated tests:**

1. `TestNewSupabaseJWTService_RequiresPrivateKey` (renamed from `_RequiresSecret`) — pass a config with `JWTPrivateKeyPath` pointing to a nonexistent file; assert error and nil service.

2. `TestNewSupabaseJWTService_DefaultsTTL` — use `buildES256Cfg(t, 0)`; assert `svc.ttl == time.Hour`.

3. `TestSupabaseJWTService_MintToken_Claims` — use `buildES256Cfg(t, ttl)`. Parse with ES256 + `*ecdsa.PublicKey`. Assert `alg=ES256`, `kid` header present and matches config kid, `iss` matches `cfg.Supabase.JWKSIssuer`. All other claim assertions unchanged.

4. `TestSupabaseJWTService_MintToken_ES256Signature` (renamed from `_HS256Signature`) — assert `tok.Method.Alg() == "ES256"`; parse with the correct public key; assert tampered token fails; assert token fails with a different generated key (wrong public key path, not wrong secret string).

5. `TestSupabaseJWTService_MintToken_ExpiresInSeconds` — no change to assertion logic; update `buildSupabaseCfg` calls to `buildES256Cfg`.

**New tests:**

6. `TestSupabaseJWTService_PublicJWKs` — call `svc.PublicJWKs()`; assert slice length 1; assert `kty=EC`, `alg=ES256`, `crv=P-256`, `use=sig`; assert `kid` matches; assert `x` and `y` are 43 characters; assert `x` and `y` decode to exactly 32 bytes; assert round-trip: construct `ecdsa.PublicKey` from decoded x/y and verify a token signed by `svc` against that public key.

7. `TestLoadECPrivateKey_PKCS8` — generate a key, marshal as PKCS#8 PEM, call `LoadECPrivateKey`; assert no error and correct curve.

8. `TestLoadECPrivateKey_SEC1` — marshal as SEC1 (`"EC PRIVATE KEY"` PEM header via `x509.MarshalECPrivateKey`), call `LoadECPrivateKey`; assert no error.

9. `TestLoadECPrivateKey_RejectsRSA` — generate RSA-2048 key, marshal as PKCS#8 PEM, call `LoadECPrivateKey`; assert error.

10. `TestLoadECPrivateKey_RejectsP384` — generate EC P-384 key, marshal as PKCS#8 PEM, call `LoadECPrivateKey`; assert error containing "P-256".

**Imports to add:** `"crypto/ecdsa"`, `"crypto/elliptic"`, `"crypto/rand"`, `"crypto/rsa"`, `"crypto/x509"`, `"encoding/base64"`, `"encoding/pem"`, `"os"`, `"path/filepath"`. Remove `"github.com/golang-jwt/jwt/v5"` from the old HS256-specific parse calls (jwt/v5 is still used for ES256 parse). Remove `buildSupabaseCfg`.

---

### `internal/auth/jwks_handler_test.go` (new)

Use `net/http/httptest` + `gin.New()`. Match the style of `internal/notification/webhook_test.go`.

```go
package auth

import (
    "encoding/json"
    "net/http"
    "net/http/httptest"
    "testing"
    "crypto/ecdsa"
    "crypto/elliptic"
    "crypto/rand"

    "github.com/gin-gonic/gin"
    "github.com/stretchr/testify/assert"
    "github.com/stretchr/testify/require"
)
```

**Tests:**

1. `TestJWKSHandler_KeyLoaded` — construct a `*SupabaseJWTService` with a generated key; register handler on a test gin engine; `GET /.well-known/jwks.json`; assert HTTP 200; parse response body; assert `keys` array length 1; assert all six JWK fields present and non-empty; assert `kty=EC`, `alg=ES256`, `crv=P-256`, `use=sig`.

2. `TestJWKSHandler_SoftFail` — pass `nil` to `NewJWKSHandler`; `GET /.well-known/jwks.json`; assert HTTP 200; assert `{"keys":[]}` body (keys array empty, not null).

3. `TestJWKSHandler_CacheControlHeader` — with key loaded, assert `Cache-Control: public, max-age=3600`.

4. `TestJWKSHandler_CacheControlHeader_SoftFail` — with nil service, assert `Cache-Control: public, max-age=3600`.

5. `TestJWKSHandler_ContentType` — assert `Content-Type` contains `application/json`.

---

### `cmd/supabase-setup/` — extend or new test file

Since `cmd/supabase-setup/main_test.go` does not currently exist, create it.

Use `net/http/httptest` for a fake Supabase Management API server.

**Tests:**

1. `TestConfigureThirdPartyAuth_AlreadyConfigured` — fake GET returns `[{"oidc_issuer_url":"https://test.pairly.fit"}]`; call `configureThirdPartyAuth` with `issuerURL="https://test.pairly.fit"`; assert no POST is made; assert nil error.

2. `TestConfigureThirdPartyAuth_AddsProvider` — fake GET returns `[]`; fake POST returns HTTP 200 `{}`; call `configureThirdPartyAuth`; assert POST is called with correct `jwks_url` and `oidc_issuer_url` in body; assert nil error.

3. `TestConfigureThirdPartyAuth_422FetchFailure` — fake GET returns `[]`; fake POST returns HTTP 422 with `{"message":"Fetching of the JWT signing keys (JWKS) for this Third-Party Auth integration failed."}`, call `configureThirdPartyAuth`; assert error is non-nil and message contains "publicly reachable over HTTPS".

4. `TestConfigureThirdPartyAuth_GETFailure` — fake server returns HTTP 500 on GET; assert non-nil error.

Use hand-written `httptest.NewServer` fakes. No testify/mock.

---

## 7. Smoke Test

The smoke requires a publicly reachable JWKS URL because Supabase fetches it during the third-party auth registration. Use cloudflared (same tunnel pattern as B3).

### Step 0 — generate key (one-time)

```bash
make gen-supabase-jwt-key
# Confirm output:
#   wrote secrets/supabase-jwt-private.pem
#   wrote secrets/supabase-jwt-kid: <some-uuid>

openssl pkey -in secrets/supabase-jwt-private.pem -noout -text
# Confirm: ASN1 OID: prime256v1, NIST CURVE: P-256
```

### Step 1 — start the API with ES256 config

```bash
# In .env or inline:
export SUPABASE_JWKS_ISSUER=https://PLACEHOLDER    # filled in step 2
export SUPABASE_JWT_PRIVATE_KEY_PATH=secrets/supabase-jwt-private.pem
export SUPABASE_JWT_KID_PATH=secrets/supabase-jwt-kid

make run
# Confirm startup log: no "supabase jwt minting disabled" line
# Confirm: GET http://localhost:8080/.well-known/jwks.json returns JWKS

curl -s http://localhost:8080/.well-known/jwks.json | jq
# Expected shape: {"keys":[{"kty":"EC","alg":"ES256","crv":"P-256","use":"sig","kid":"...","x":"...","y":"..."}]}

curl -sI http://localhost:8080/.well-known/jwks.json | grep -E '^(HTTP|Cache-Control|Content-Type)'
# Expected:
#   HTTP/1.1 200 OK
#   Cache-Control: public, max-age=3600
#   Content-Type: application/json; charset=utf-8
```

### Step 2 — start cloudflared tunnel

```bash
cloudflared tunnel --url http://localhost:8080
# Capture the tunnel URL, e.g. https://abc-def-123.trycloudflare.com

# Verify JWKS is reachable publicly:
curl -s https://abc-def-123.trycloudflare.com/.well-known/jwks.json | jq
```

Set env vars to match the tunnel:

```bash
export SUPABASE_JWKS_ISSUER=https://abc-def-123.trycloudflare.com
export SUPABASE_JWKS_URL=https://abc-def-123.trycloudflare.com/.well-known/jwks.json
```

Restart the API with the updated `SUPABASE_JWKS_ISSUER`:

```bash
make run
```

The `iss` claim in minted tokens must exactly equal `SUPABASE_JWKS_ISSUER`. The JWKS URL must be reachable by Supabase's servers.

### Step 3 — run `cmd/supabase-setup`

```bash
export SUPABASE_ACCESS_TOKEN=<your-personal-access-token>
export SUPABASE_PROJECT_REF=<your-project-ref>
# SUPABASE_JWKS_URL and SUPABASE_JWKS_ISSUER already set above

go run ./cmd/supabase-setup
# Expected logs:
#   vault secret updated name=pairly_webhook_secret
#   vault secret updated name=pairly_webhook_url
#   third-party auth already configured (if re-running) OR
#   supabase third-party auth configured jwks_url=... issuer_host=...
#   supabase-setup complete
```

Verify idempotency:

```bash
go run ./cmd/supabase-setup
# Expected: "third-party auth already configured for issuer" log; exits 0
```

### Step 4 — verify token shape

```bash
TS=$(date +%s)
RESP=$(curl -s -X POST http://localhost:8080/api/v1/auth/signup \
    -H 'Content-Type: application/json' \
    -d "{\"email\":\"smoke-b45+${TS}@pairly.test\",\"password\":\"Smoke1234!\",\"name\":\"SmokeB45\",\"date_of_birth\":\"1995-01-01\",\"gender\":\"male\"}")

STOKEN=$(echo "$RESP" | jq -r '.data.supabase_token')
echo "supabase_token non-empty: $([ -n "$STOKEN" ] && echo YES || echo NO)"

# Decode header
echo "$STOKEN" | cut -d. -f1 | base64 -d 2>/dev/null | jq
# Expected: {"alg":"ES256","typ":"JWT","kid":"<uuid>"}

# Decode claims
echo "$STOKEN" | cut -d. -f2 | base64 -d 2>/dev/null | jq
# Expected: iss == "https://abc-def-123.trycloudflare.com"
#           aud == ["authenticated"]
#           role == "authenticated"
```

### Step 5 — RLS end-to-end (B4 retry with ES256 tokens)

Replay the B4 RLS denial smoke using ES256 tokens:

```bash
# Get Alice's app JWT (from prior B4 smoke user, or create new)
ALICE_APP=$(curl -s -X POST http://localhost:8080/api/v1/auth/login \
    -H 'Content-Type: application/json' \
    -d '{"email":"alice@smoke.test","password":"Alice1234!"}' | jq -r '.data.access_token')

ALICE_SB=$(curl -s -X POST http://localhost:8080/api/v1/auth/supabase-token \
    -H "Authorization: Bearer $ALICE_APP" | jq -r '.data.supabase_token')

# Confirm Alice's token header is ES256
echo "$ALICE_SB" | cut -d. -f1 | base64 -d 2>/dev/null | jq '.alg'
# Expected: "ES256"

ANON_KEY=$(grep SUPABASE_ANON_KEY .env | cut -d= -f2)
SUPABASE_URL=$(grep ^SUPABASE_URL .env | cut -d= -f2)

# Alice (participant) downloads the attachment: expect 200
curl -sI \
    -H "Authorization: Bearer $ALICE_SB" \
    -H "apikey: $ANON_KEY" \
    "$SUPABASE_URL/storage/v1/object/authenticated/chat-attachments/chat/$CONV_ID/$MSG_ID.jpg"
# Expected: HTTP/1.1 200

# Carol (non-participant) downloads: expect 400 or 404
curl -sI \
    -H "Authorization: Bearer $CAROL_SB" \
    -H "apikey: $ANON_KEY" \
    "$SUPABASE_URL/storage/v1/object/authenticated/chat-attachments/chat/$CONV_ID/$MSG_ID.jpg"
# Expected: HTTP/1.1 400 or 404 (Supabase RLS denial on storage.objects)
```

Both assertions passing confirms: Go signs ES256 → Supabase fetches JWKS → verifies → RLS evaluates.

### Step 6 — cleanup

```bash
# Remove smoke user
curl -s -X DELETE http://localhost:8080/api/v1/users/me \
    -H "Authorization: Bearer $ALICE_APP"

# Optional: remove the third-party auth provider via Management API
curl -s -X DELETE \
    -H "Authorization: Bearer $SUPABASE_ACCESS_TOKEN" \
    "https://api.supabase.com/v1/projects/$SUPABASE_PROJECT_REF/config/auth/third-party-auth/<provider-id>"

# Kill cloudflared tunnel (Ctrl-C in its terminal)
```

---

## 8. Open Questions

All five questions from design §I.7 are resolved. No blocking unknowns remain.

| # | Question | Resolution |
|---|---|---|
| Q1 | Management API availability | CONFIRMED: `POST /v1/projects/{ref}/config/auth/third-party-auth` accepts arbitrary `{jwks_url, oidc_issuer_url}`. See design §E.3. |
| Q2 | Supabase JWKS cache TTL | Operational concern, not blocking. `Cache-Control: max-age=3600` is the hint; empirical Supabase-side TTL is not documented but does not affect correctness. |
| Q3 | Free tier availability | CONFIRMED on Free tier. Design §I.4. |
| Q4 | HTTPS strict | YES, Supabase requires HTTPS. Local dev uses cloudflared (same as B3). |
| Q5 | Auto-fallback to HS256 | DECIDED NO. Hard cutover on Go side. Overlap is Supabase-side only (dual-issuer window per design §F.2). |

**One minor implementation detail for Forge to confirm:**

The `configureThirdPartyAuth` GET response schema is assumed to be `[]{"oidc_issuer_url": string, ...}` based on the design §E.3 probe. The actual shape was inferred from a 422 fetch-failure (not a successful GET with providers). Forge should log the raw GET response body on first run and verify the struct field name matches before merging. If the field name is different (e.g. `issuer_url` instead of `oidc_issuer_url`), update the struct in `configureThirdPartyAuth` accordingly. This is a one-field verification, not a design question.

---

## 9. Handoff to Forge

**Pre-conditions:**
- B4 is committed (or in progress). B4.5 only touches files that B4 does not: `supabase_jwt.go`, `config.go`, `server.go`, `main.go` (additive only), `cmd/supabase-setup/main.go` (additive only). There is no merge conflict risk with B4.
- `go build ./...` and `go vet ./...` are clean on current HEAD.
- `make gen-supabase-jwt-key` must be run once before the API can start in ES256 mode. This is a developer-local prerequisite, not a build step.

**Implementation order for Forge:**

1. Add `scripts/gen-supabase-jwt-key.sh` (chmod +x). Add `gen-supabase-jwt-key` target to `Makefile`. Run it once to populate `secrets/`.
2. Modify `internal/config/config.go` — add five new Supabase fields and their `getEnv` calls in `Load()`.
3. Modify `internal/auth/supabase_jwt.go` — replace struct, add imports, replace `NewSupabaseJWTService`, replace `MintToken`, add `JWK`, `LoadECPrivateKey`, `jwkEncodeCoord`, `PublicJWKs`.
4. Create `internal/auth/jwks_handler.go`.
5. Modify `internal/server/server.go` — add `RegisterPublicWellKnown`.
6. Modify `cmd/api/main.go` — construct `jwksH`, call `srv.RegisterPublicWellKnown`.
7. Modify `cmd/supabase-setup/main.go` — add imports, add `configureThirdPartyAuth`, add `mustHost`, extend `main()`.
8. Modify `.env.example`.
9. Write tests: update `internal/auth/supabase_jwt_test.go`, create `internal/auth/jwks_handler_test.go`, create `cmd/supabase-setup/main_test.go`.
10. `go build ./... && go vet ./... && go test ./internal/auth/... ./cmd/supabase-setup/... -race -count=1`.
11. Smoke (§7).

**Files to create:**
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/scripts/gen-supabase-jwt-key.sh`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/auth/jwks_handler.go`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/auth/jwks_handler_test.go`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/cmd/supabase-setup/main_test.go`

**Files to modify:**
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/Makefile`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/config/config.go`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/auth/supabase_jwt.go`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/auth/supabase_jwt_test.go`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/server/server.go`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/cmd/api/main.go`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/cmd/supabase-setup/main.go`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/.env.example`

**Files NOT to touch:**
- Any existing migration SQL files.
- `internal/chat/*`, `internal/chatadmin/*`, `internal/notification/*`, `internal/storage/*`, `internal/outbox/*` — untouched per B4.5 scope.
- `internal/auth/service.go`, `internal/auth/handler.go` — no changes needed; callers are oblivious to the algorithm switch.
- `docs/phase5-supabase-chat-design.md` — Forge may add the one-line callout under §D pointing to the design doc, but this is optional cosmetic.

**Suggested commit message** (Conventional Commits):
```
feat(auth): phase 5 B4.5 — ES256 JWT signing + JWKS endpoint + supabase-setup automation
```
