# Phase 5 — B4.5 Asymmetric JWT Signing (ES256 + JWKS): Design

**Status:** ready for Quill
**Author:** Atlas
**Date:** 2026-05-27
**Scope:** focused sub-phase. NOT a Phase 5 sibling — a single algorithm switch + JWKS endpoint on the user-JWT path that Go mints for Supabase.
**Parent design:** `docs/phase5-supabase-chat-design.md` §D (JWT/auth flow), §J.2 #4 (soft-fail), §J.2 #5 (1h TTL).
**Deferred-ledger entry being closed:** `docs/supabase-chat-deferred-features.md` → "Asymmetric JWT signing (RS256 / ES256 + JWKS)".

---

## 0. Purpose and Scope

### What this sub-phase does

Switch the Go API's user-JWT minting from HS256 (shared secret with the hosted Supabase project) to ES256 (asymmetric, EC P-256). Publish our public key via `GET /.well-known/jwks.json`. Configure the hosted Supabase project (one-time Dashboard step) to trust our JWKS URL as a third-party JWT issuer.

### Why

Closes a long-standing item on the deferred ledger (user-directed Plan A on 2026-05-27, after the false-alarm B4 incident clarified that HS256 is functionally fine but strategically wrong for the long run):

- Compliance posture (SOC2 / HIPAA / PCI-DSS readiness): no shared secrets between two distinct trust boundaries.
- Reduced blast radius: a leaked Go-side private key can be rotated unilaterally without coordinating with Supabase Dashboard for new keys.
- Aligned with Supabase's own direction (Supabase's first-party signing keys are already ES256; HS256 is grandfathered).
- Enables a clean third-party issuer pattern if we ever shard out auth.

### What is explicitly OUT of scope

- Multi-key rotation / overlap. v1 ships one key. Rotation runbook is a `[DEFERRED]` ledger item; we only sketch §I.5 to validate that the kid + JWKS array design accommodates it.
- Anon and service-role key changes. Those are perpetual HS256 keys controlled by Supabase Dashboard, not by us.
- Auth0 / Clerk / Supabase-Auth integration. We ARE the third party here. No proxying, no token exchange.
- Mobile-client changes. Token shape is byte-identical except for the `alg` header (HS256 → ES256) and a new `kid` header, neither of which mobile reads.
- B1–B4 schema, RLS, migration, or chat package changes.

### Why this is small

We are touching exactly one struct (`SupabaseJWTService`), adding one HTTP route (`GET /.well-known/jwks.json`), updating one signing call, and adding one config field. Everything else — claim shape, soft-fail rule, mobile contract, RLS, Supabase project DB — is byte-identical.

Target diff size: ~250 LOC Go + ~25 lines env/Makefile + design/spec docs. Aim for one PR.

---

## A. Architecture

### A.1 Trust chain (after B4.5)

```
+--------------------------+        +-------------------------+        +-----------------------+
|   Go API (pairly-fit)    |        |   Supabase (hosted)     |        |   Mobile client       |
|                          |        |                         |        |                       |
|  secrets/                |        |  Project config:        |        |  Holds:               |
|   supabase-jwt-private.  |        |   Third-Party JWT URL = |        |   - app access token  |
|   pem      (priv key)    |        |   https://api.pairly.   |        |   - supabase_token    |
|   supabase-jwt-kid       |        |   fit/.well-known/      |        |     (ES256, kid set)  |
|                          |        |   jwks.json             |        |                       |
|  In-memory:              |        |                         |        |                       |
|   *ecdsa.PrivateKey      |        |  Caches JWKS in-process |        |                       |
|   kid (string)           |        |  (Supabase-side TTL)    |        |                       |
|                          |        |                         |        |                       |
|  HTTP:                   |        |  Verifies incoming JWT: |        |                       |
|   GET /.well-known/      | <----- |   1. iss match          |        |                       |
|   jwks.json   (public)   |        |   2. kid -> JWKS lookup |        |                       |
|                          |        |   3. ES256 verify       |        |                       |
|  Mints ES256 JWT on:     |        |                         |        |                       |
|   - signup / login       |        |  RLS:                   |        |                       |
|   - /auth/supabase-token |        |   auth.uid() == jwt.sub |        |                       |
|                          |        |                         |        |                       |
+------------+-------------+        +-----------+-------------+        +-----------+-----------+
             |                                  ^                                  |
             |   1. login -> JWT(ES256, kid)    |                                  |
             |--------------------------------- | -------------------------------> |
             |                                  |                                  |
             |                                  |   2. PostgREST/Realtime/Storage  |
             |                                  |      Authorization: Bearer JWT   |
             |                                  | <------------------------------- |
             |                                  |                                  |
             |   3. JWKS fetch on cache miss    |                                  |
             | <------------------------------- |                                  |
             |   { keys: [{kty,alg,crv,kid,    |                                  |
             |             use,x,y}] }          |                                  |
             |--------------------------------- >                                  |
```

The cryptographic chain is: **Go-held private key signs → mobile carries → Supabase fetches Go's JWKS → Supabase verifies the signature against the public key matching the `kid`**. The Go API and Supabase no longer share any secret material.

### A.2 What changes vs. B1

| Stage | B1 (current, HS256) | B4.5 (ES256) |
|---|---|---|
| Key material on Go side | `cfg.Supabase.JWTSecret` (string, shared secret) | `*ecdsa.PrivateKey` loaded from `secrets/supabase-jwt-private.pem` |
| Key material on Supabase side | Same shared secret stored in Supabase project config (`auth.jwt_secret`) | Public key fetched from our JWKS URL; cached |
| Signing call | `jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(secret)` | `jwt.NewWithClaims(jwt.SigningMethodES256, claims).SignedString(privateKey)` + `Header["kid"] = kid` |
| JWT header | `{"alg":"HS256","typ":"JWT"}` | `{"alg":"ES256","kid":"<uuid>","typ":"JWT"}` |
| Claim shape | `sub, aud=[authenticated], role=authenticated, iss=pairly-fit-api, iat, exp` | **Same**, but `iss` flips from string literal `"pairly-fit-api"` to the API's public URL (`SUPABASE_JWKS_ISSUER`, e.g. `https://api.pairly.fit`) — Supabase third-party JWT requires `iss` to match the configured URL exactly. |
| New endpoint | none | `GET /.well-known/jwks.json` (public, no auth, no rate limit, cache-friendly) |
| Supabase config | Per-project shared secret | Third-party JWT issuer entry in Dashboard: JWKS URL + expected issuer |
| Mobile contract | unchanged | unchanged |

### A.3 Backward-compat surface

| Artifact | Changes? | Notes |
|---|---|---|
| `internal/auth/supabase_jwt.go` struct fields | Yes | secret bytes → ECDSA private key + kid + issuer (issuer was hardcoded string; now config-driven URL) |
| `internal/auth/supabase_jwt.go` external API | No | `NewSupabaseJWTService(cfg)` + `MintToken(userID)` signatures unchanged |
| `internal/auth/service.go` (`MintSupabaseToken`, `issueTokens`) | No | Callers are oblivious to algorithm switch |
| `internal/auth/handler.go` (`/auth/supabase-token`, `/auth/login`, `/auth/signup`) | No | Same DTOs, same response codes |
| `AuthResponse.SupabaseToken` JSON field | No | Same string |
| Mobile client | No | Treats `supabase_token` as opaque |
| Supabase migrations / RLS / triggers (B1–B4) | No | RLS still keys on `auth.uid()` which is `jwt.sub`; sub format unchanged |
| Anon key / service-role key paths (Go calling Supabase via service_role) | No | Those keys live in Supabase config and remain HS256 — service_role is a Supabase-internal concern |
| `cmd/worker` (no Supabase JWT minting) | No | Worker enqueues outbox rows; doesn't mint |
| Webhook path (Supabase → Go HMAC) | No | Webhook secret is separate (`SUPABASE_WEBHOOK_SECRET`) |
| `SUPABASE_JWT_SECRET` env var | **Deprecated, kept for migration window** | See §F |
| Phase 5 design doc §D | Annotated, not rewritten | Add a "B4.5 update" note pointing here |

---

## B. Key management

### B.1 Where the private key lives

```
secrets/
  supabase-jwt-private.pem   # PEM-encoded PKCS#8 ECDSA P-256 private key
  supabase-jwt-kid           # plain-text UUID (one line, no trailing newline required)
```

Both files are gitignored. The directory pattern matches the existing Firebase credentials convention (`secrets/firebase-credentials.json`). The `secrets/` directory should already exist; if not, the helper script in §G creates it.

### B.2 Env var resolution precedence

Two env vars are recognized; precedence is checked in this order, and the first non-empty value wins:

1. `SUPABASE_JWT_PRIVATE_KEY_PEM` — inline PEM string. Useful for CI / production secret managers that inject env vars rather than mounting files. If set, the inline PEM is parsed directly; no file read.
2. `SUPABASE_JWT_PRIVATE_KEY_PATH` — filesystem path. Default `secrets/supabase-jwt-private.pem`.
3. Neither set + the default path is missing → **soft-fail** (warn log, `supabaseJWT = nil`, login still works).

The `kid` is read from `SUPABASE_JWT_KID` (inline) or `SUPABASE_JWT_KID_PATH` (default `secrets/supabase-jwt-kid`), same precedence.

The issuer URL is read from `SUPABASE_JWKS_ISSUER` (required when the private key is configured; if missing, treat as a soft-fail — see §B.5).

**Decision: file-path is the primary shape; the inline PEM exists only as a CI escape hatch.** This matches Firebase's pattern (the credentials JSON has the same dual shape). The `.env.example` will document only the path var; the inline var is mentioned in a comment as a deploy-time-only override.

### B.3 PEM format on disk

The file is PKCS#8 PEM, EC P-256. The exact OpenSSL incantation to generate is:

```bash
# 1. Generate raw EC private key (SEC1 format, P-256 curve)
openssl ecparam -name prime256v1 -genkey -noout -out /tmp/sb-jwt-sec1.pem

# 2. Convert to PKCS#8 (the format Go's x509.ParsePKCS8PrivateKey reads).
#    Removing the SEC1 file in the same command keeps two formats from coexisting.
openssl pkcs8 -topk8 -nocrypt -in /tmp/sb-jwt-sec1.pem -out secrets/supabase-jwt-private.pem
rm /tmp/sb-jwt-sec1.pem

# 3. Inspect (sanity check) — should show "ASN1 OID: prime256v1" and "NIST CURVE: P-256"
openssl pkey -in secrets/supabase-jwt-private.pem -noout -text

# 4. Extract the public key (for human inspection or out-of-band sharing — JWKS endpoint
#    computes this on the fly, so this file is not consumed at runtime)
openssl pkey -in secrets/supabase-jwt-private.pem -pubout -out secrets/supabase-jwt-public.pem

# 5. Generate the kid (stable UUID, one per key)
uuidgen | tr 'A-Z' 'a-z' > secrets/supabase-jwt-kid
```

The generator script (`scripts/gen-supabase-jwt-key.sh`) wraps the above. See §G.

### B.4 Loading shape in Go

Parsing strategy (single function, exported for testability):

```go
// LoadECPrivateKey parses a PEM block. It accepts:
//   - PKCS#8: "BEGIN PRIVATE KEY"   (preferred, written by openssl pkcs8 -topk8)
//   - SEC1:   "BEGIN EC PRIVATE KEY" (legacy, accepted for resilience)
// Returns an error on any other key type, including RSA. ES256 requires P-256.
func LoadECPrivateKey(pemBytes []byte) (*ecdsa.PrivateKey, error) {
    block, _ := pem.Decode(pemBytes)
    if block == nil {
        return nil, fmt.Errorf("decoding PEM block: no PEM data found")
    }
    var key any
    var err error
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
```

This function is the single seam between PEM-on-disk and `*ecdsa.PrivateKey` in memory. Both the file-path and inline-PEM branches end up calling it with raw bytes.

### B.5 `kid` provenance

A `kid` is a stable, opaque string that ties one entry in our JWKS array to JWTs signed by that key. We generate it once, store it next to the private key, and never derive it from the key bytes:

- **Stored in `secrets/supabase-jwt-kid`** (one-line UUID, lowercase). Convention: UUIDv4.
- **Missing kid behavior: fail-loud.** If we can load the private key but cannot determine a kid, treat this as a misconfiguration and fall into soft-fail (warn + `supabaseJWT = nil`). Rationale: a JWT without a `kid` against a Supabase third-party config that expects a JWKS lookup will fail verification anyway; better to fail at startup than to mint un-verifiable tokens.
- **No auto-derivation from key bytes for v1.** The temptation is to default to `SHA-256(publicKey)`, but a deterministic kid couples key rotation to the key bytes themselves and removes the operator's ability to overlap two keys with the same fingerprint format. v2 (rotation) keeps the file-stored UUID approach.
- **Issuer missing behavior: fail-loud (soft-fail).** Same reasoning — without a valid `iss`, Supabase will reject.

### B.6 Local dev workflow

```bash
# One-time, per developer
make gen-supabase-jwt-key     # creates secrets/{supabase-jwt-private.pem, supabase-jwt-kid}
                              # (see §G for the Makefile target)

# Subsequent runs
make run                      # loads the key from secrets/ via the default path
```

CI / prod injects via env var (`SUPABASE_JWT_PRIVATE_KEY_PEM` for inline secret-manager-driven setups, or mount a file into the container at `secrets/supabase-jwt-private.pem`). The path-based default keeps the local-dev story unchanged.

### B.7 Issuer URL by environment

| Env | `SUPABASE_JWKS_ISSUER` | JWKS URL (Supabase-side config) |
|---|---|---|
| Local dev | The cloudflared tunnel URL (same trick as B3, e.g. `https://abc-def-123.trycloudflare.com`) | `https://abc-def-123.trycloudflare.com/.well-known/jwks.json` |
| Staging / prod | The API's stable public URL (e.g. `https://api.pairly.fit`) | `https://api.pairly.fit/.well-known/jwks.json` |

Supabase requires HTTPS — see §I open question 4.

---

## C. JWKS endpoint contract

### C.1 Path and mounting

- **Path:** `GET /.well-known/jwks.json`
- **Mount point:** root, NOT under `/api/v1/`. Well-known URIs (RFC 8615) are conventionally absolute at the host root.
- **Mechanism:** add a method `RegisterPublicWellKnown(fn func(*gin.RouterGroup))` on `*server.Server`, mirroring `RegisterV1Routes`. It mounts a router group at `""` (root). `main.go` calls it after `srv.RegisterV1Routes(...)`.

Why a new method and not just `srv.router.GET(...)` directly: the `router` field is unexported; adding a typed registration method preserves encapsulation and keeps the route mounting symmetric with the v1 group.

### C.2 Response shape

```json
{
  "keys": [
    {
      "kty": "EC",
      "alg": "ES256",
      "crv": "P-256",
      "use": "sig",
      "kid": "018f5e6c-0001-7000-8000-0000000000aa",
      "x":   "f83OJ3D2xF1Bckl7r6r9hO0jPjsCfVxlpZAr…",
      "y":   "x_FEzRu9m36HLN_tue659LNpXW6pCyStikYjKIWI…"
    }
  ]
}
```

- `kty`, `alg`, `crv`, `use` are constants for an ES256 signing key. Hard-code them in the handler.
- `x` and `y` are the **uncompressed P-256 public-key coordinates, base64url-encoded without padding** (per RFC 7518 §6.2.1.2). Each must be exactly 32 bytes (256 bits) before encoding; left-pad with zero bytes if the big.Int representation is shorter. This is a real bug class — `big.Int.Bytes()` strips leading zeros.

Encoding helper:

```go
// jwkEncodeCoord left-pads the big.Int byte representation to 32 bytes
// and base64url-encodes (no padding) per RFC 7518 §6.2.1.2.
func jwkEncodeCoord(coord *big.Int) string {
    b := coord.FillBytes(make([]byte, 32))  // 32 = P-256 byte length
    return base64.RawURLEncoding.EncodeToString(b)
}
```

### C.3 Cache headers

Supabase caches JWKS on its own side, but we hint anyway:

```
Cache-Control: public, max-age=3600
Content-Type: application/json
```

`max-age=3600` (1 hour) matches our JWT TTL. The intent is that any one cache miss lasts about as long as the token it verifies. Rotation cadence is independent of this header.

### C.4 Soft-fail behavior at the endpoint

When `supabaseJWT == nil` (private key unloaded), the endpoint serves an empty array:

```json
{ "keys": [] }
```

with `200 OK` and the same Cache-Control headers. Rationale:

- Returning `503` here makes Supabase mark the issuer as unhealthy and potentially refuse to retry for a longer-than-needed window.
- An empty `keys` array forces Supabase to reject any incoming JWT (no matching kid), which is the correct safety posture during a misconfiguration.
- Operators see the soft-fail in the Go startup log (`supabase jwt minting disabled (soft-fail)`) and Supabase-side rejections in metrics.

Trade-off: if the soft-fail is transient (e.g. file briefly missing), Supabase will hold the empty JWKS in its cache for up to 1 hour even after recovery. This is acceptable for v1; rotation runbook (§I.5) addresses cache propagation explicitly.

### C.5 Auth and rate limiting

- **Auth:** none. RFC 8615 well-known URIs must be reachable unauthenticated.
- **Rate limiting:** none beyond whatever applies globally. Supabase fetches on cache miss only, so traffic is low. The existing `middleware.AuthRateLimit()` does NOT apply here — it's only mounted on the public auth subgroup.

### C.6 Handler responsibility

A new file `internal/auth/jwks_handler.go` exposes:

```go
// JWKSHandler serves the public JWKS document.
type JWKSHandler struct {
    svc *SupabaseJWTService // nil-safe: empty keys array when nil
}

func NewJWKSHandler(svc *SupabaseJWTService) *JWKSHandler { ... }
func (h *JWKSHandler) Register(rg *gin.RouterGroup) {
    rg.GET("/.well-known/jwks.json", h.jwks)
}
func (h *JWKSHandler) jwks(c *gin.Context) { ... }
```

The handler does NOT know about ECDSA internals — it asks `SupabaseJWTService` for a `[]JWK` slice via a new method `PublicJWKs() []JWK` (see §D.5). This keeps the crypto code in one file.

---

## D. Signing flow changes

### D.1 `SupabaseJWTService` struct

Before (HS256):

```go
type SupabaseJWTService struct {
    secret []byte
    ttl    time.Duration
    issuer string
}
```

After (ES256):

```go
type SupabaseJWTService struct {
    privateKey *ecdsa.PrivateKey
    kid        string
    issuer     string        // SUPABASE_JWKS_ISSUER, e.g. "https://api.pairly.fit"
    ttl        time.Duration
}
```

The shared-secret `[]byte` field is gone. The struct no longer holds anything HMAC-shaped.

### D.2 `NewSupabaseJWTService(cfg)` signature

External signature unchanged: `func NewSupabaseJWTService(cfg *config.Config) (*SupabaseJWTService, error)`. Internally the function now:

1. Resolves the private-key source (inline PEM env var → file path env var → default path). If none yields bytes, return `("", error("private key not configured"))` so `main.go` falls into soft-fail.
2. Calls `LoadECPrivateKey` to parse.
3. Resolves the kid (inline env var → file path → default file). If none yields a non-empty string, return an error.
4. Resolves the issuer URL (`cfg.Supabase.JWKSIssuer`). If empty, return an error.
5. Resolves the TTL (`cfg.Supabase.JWTTokenTTL`, defaulting to 1h).
6. Returns a fully-constructed `*SupabaseJWTService`.

**Decision: hard cutover, not auto-fallback to HS256.** Once B4.5 ships, `SupabaseJWTService` only mints ES256. The legacy `SUPABASE_JWT_SECRET` env var is removed in the next phase (see §F for the migration window). Auto-fallback would mean carrying two signing paths indefinitely; we'd never delete the HS256 code. The transition strategy in §F handles the deploy-window overlap by leveraging Supabase's ability to accept both legacy HS256 AND third-party JWKS simultaneously — that overlap is configured Supabase-side, not Go-side.

### D.3 `MintToken` changes

```go
func (s *SupabaseJWTService) MintToken(userID uuid.UUID) (token string, expiresIn int64, err error) {
    now := time.Now()
    exp := now.Add(s.ttl)

    claims := supabaseClaims{
        RegisteredClaims: jwt.RegisteredClaims{
            Subject:   userID.String(),
            Audience:  jwt.ClaimStrings{"authenticated"},
            Issuer:    s.issuer,                         // changed: now a URL
            IssuedAt:  jwt.NewNumericDate(now),
            ExpiresAt: jwt.NewNumericDate(exp),
        },
        Role: "authenticated",
    }

    t := jwt.NewWithClaims(jwt.SigningMethodES256, claims) // changed: HS256 -> ES256
    t.Header["kid"] = s.kid                                // new: kid header

    signed, err := t.SignedString(s.privateKey)            // changed: priv key, not secret
    if err != nil {
        return "", 0, fmt.Errorf("signing supabase token: %w", err)
    }
    return signed, int64(s.ttl.Seconds()), nil
}
```

Three line-level changes; everything else identical.

### D.4 Soft-fail preserved

The soft-fail semantics in `cmd/api/main.go` are unchanged:

```go
supabaseJWT, err := auth.NewSupabaseJWTService(cfg)
if err != nil {
    slogger.Warn("supabase jwt minting disabled (soft-fail)", "error", err)
    supabaseJWT = nil
}
```

The only difference is the set of errors that can trigger this branch is wider (missing file, parse failure, wrong key type, missing kid, missing issuer URL). All collapse into the same warn-and-nil behavior, exactly as B1.

### D.5 New method: `PublicJWKs()`

Used by `JWKSHandler`:

```go
// JWK is the JSON shape of a single key entry.
type JWK struct {
    Kty string `json:"kty"`
    Alg string `json:"alg"`
    Crv string `json:"crv"`
    Use string `json:"use"`
    Kid string `json:"kid"`
    X   string `json:"x"`
    Y   string `json:"y"`
}

// PublicJWKs returns the JWKS entries for this service. Always a single-element
// slice in v1; rotation will extend this to multi-element.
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

The handler wraps this in `{"keys": [...]}`. When `s == nil`, the handler short-circuits and emits `{"keys": []}` without invoking the method.

### D.6 Claim header preservation

The claim payload schema is unchanged (`sub`, `aud=["authenticated"]`, `role="authenticated"`, `iss`, `iat`, `exp`). The only change is the value of `iss` (string literal → URL) and the addition of `kid` to the **header**, not the claims body.

---

## E. Supabase configuration step

### E.1 One-time Dashboard click-path (hosted project)

```
1. Open https://supabase.com/dashboard/project/zhuqlquisogwhnlpnrwx
2. Left sidebar: Authentication
3. Tab: "Sign In / Up"  (alternative label: "Providers")
4. Section: "Third Party Auth"   ←  if this section is absent, see §I open question 3
5. Click "Add provider"  →  choose "Custom (JWKS)" or similar
6. Fields:
   - JWKS URL:            https://api.pairly.fit/.well-known/jwks.json    (prod)
                          or the cloudflared URL for local dev
   - Issuer (iss):        https://api.pairly.fit                          (must match
                                                                          SUPABASE_JWKS_ISSUER)
   - Audience (optional): authenticated
7. Save.
8. Supabase fetches the JWKS URL synchronously; if it can't reach or parse,
   it shows an error in the form. Confirm green.
```

The exact label wording above is approximate — Supabase Dashboard UI labels drift. The deploy runbook (§K) calls out screenshot-worthy areas.

### E.2 What Supabase asks for, what we provide

| Supabase field | Source |
|---|---|
| JWKS URL | API's public URL + `/.well-known/jwks.json` |
| Issuer | Value of `SUPABASE_JWKS_ISSUER` (must match the JWT's `iss` exactly) |
| Audience (optional) | `"authenticated"` (matches our existing claim) |

### E.3 Management API automation — CONFIRMED AVAILABLE (2026-05-27, post-design probe)

The pre-design hedge ("does NOT expose third-party JWT issuer configuration") was WRONG. Empirical probe with our access token + project ref:

- **Endpoint**: `POST https://api.supabase.com/v1/projects/{ref}/config/auth/third-party-auth`
- **Auth**: `Authorization: Bearer <SUPABASE_ACCESS_TOKEN>` (personal access token).
- **Body schema** (validated by the API):
  ```json
  {
    "jwks_url":        "<our public JWKS URL>",
    "oidc_issuer_url": "<our iss value>"
  }
  ```
- **Validation behavior**: API fetches the JWKS URL on POST. Returns HTTP 200 on success; HTTP 422 with body `{"message":"Fetching of the JWT signing keys (JWKS) for this Third-Party Auth integration failed. Check the configuration for typos."}` when the URL is unreachable or doesn't return a valid JWKS. The fact that we got a *fetch-failure* 422 (and not a field-validation 400) means the schema fields are real.
- **GET shape** for idempotency: `GET https://api.supabase.com/v1/projects/{ref}/config/auth/third-party-auth` returns `[]` when no providers are configured; presumably an array of provider objects when populated. Quill verifies on first POST success.
- Dashboard's 5-provider dropdown (Firebase / Clerk / WorkOS / Auth0 / Cognito) is a UX simplification; the underlying API accepts arbitrary JWKS issuers — exactly the primitive we need.

**Implication**: §E.1 Dashboard click-path becomes the **manual fallback**, not the primary path. `cmd/supabase-setup` (the binary that already pushes Vault secrets in B3) gains a new step that POSTs the third-party auth config end-to-end. **No manual Dashboard work required in the happy path.**

`cmd/supabase-setup` new step sketch:
1. GET `/v1/projects/{ref}/config/auth/third-party-auth` → currently-configured providers.
2. If our `oidc_issuer_url` is already present (match on `iss`), log "already configured" and skip (idempotent).
3. Else POST with `{jwks_url, oidc_issuer_url}` derived from new env vars (`SUPABASE_JWKS_URL`, `SUPABASE_JWKS_ISSUER`).
4. Log success / fail; non-zero exit on fail (CI catches).

Quill verifies the exact GET response schema, the DELETE shape (for rollback), and confirms `SUPABASE_ACCESS_TOKEN` is the right credential.

### E.4 Confirmation test

After the Dashboard step, verify end-to-end:

```bash
# 1. Mint a token via the Go API
TOKEN=$(curl -s -X POST -H "Authorization: Bearer $APP_JWT" \
  https://api.pairly.fit/api/v1/auth/supabase-token | jq -r .supabase_token)

# 2. Decode header — should be ES256, kid present
echo "$TOKEN" | cut -d. -f1 | base64 -d 2>/dev/null | jq

# 3. POST to PostgREST using the Supabase token
curl -i "https://zhuqlquisogwhnlpnrwx.supabase.co/rest/v1/chat_users?id=eq.<self-uuid>" \
  -H "apikey: $SUPABASE_ANON_KEY" \
  -H "Authorization: Bearer $TOKEN"

# Expected: 200 with a single row (the caller's chat_users entry, RLS allows SELECT of self).
# Failure modes to recognize:
#   - 401 + "JWSError"     -> Supabase couldn't verify (JWKS fetch failed, kid mismatch, wrong alg)
#   - 401 + "InvalidIssuer" -> iss claim ≠ configured issuer
#   - 200 with empty []     -> RLS denied  (NOT a JWT problem; existing B1 behavior)
```

A new helper `cmd/supabase-verify-jwks` could automate this (mint + decode header + POST + assert), but it's optional. The B4-style smoke (§K below) covers the same ground.

---

## F. Backward compatibility / deploy plan

### F.1 The overlap window

When B4.5 ships and the Go binary is rolled out:

- New tokens minted **after** the deploy: ES256, `kid=<uuid>`, `iss=https://api.pairly.fit`.
- Tokens minted **before** the deploy and still held by mobile clients: HS256, no `kid`, `iss="pairly-fit-api"`. TTL is 1h.

Supabase must accept both for the duration of the longest live JWT TTL. The two valid strategies:

### F.2 Strategy 1: Dual-issuer overlap (RECOMMENDED)

Leave the existing HS256 shared-secret config in place (Supabase project's `auth.jwt_secret` value), AND configure the new third-party JWKS issuer (§E). Supabase verifies an incoming JWT by inspecting its `alg` and (for asymmetric) its `kid`:

- HS256 token, signed with the still-configured shared secret → verifies via the legacy path.
- ES256 token with our `kid` → verifies via JWKS fetch from our endpoint.

After 1 hour (max live TTL) + a safety buffer (recommend +1h, so 2h total), all in-flight HS256 tokens have expired. At that point we can:

- Rotate the Supabase shared secret to a random value we discard, OR
- Remove the `SUPABASE_JWT_SECRET` env var from Go and the deferred ledger.

Pros:
- Zero mobile-visible disruption. Clients in flight with HS256 tokens continue to work until natural expiry; their next refresh produces ES256.
- Easy rollback: if anything goes wrong with ES256 in the first hour, set `SUPABASE_JWT_PRIVATE_KEY_PATH=""` and let Go fall back to HS256 (one more deploy; see §F.4 for the contingency).

Cons:
- Briefly, two trust paths coexist. A compromised shared secret can still mint accepted tokens during the overlap window.

**Decision: Strategy 1.** The overlap cost is bounded (1–2h) and the safety win (no client-visible 401 storm) is large. This is the strategy the deferred-ledger entry hints at.

### F.3 Strategy 2: Hard cutover (REJECTED)

Configure third-party JWKS, immediately remove the shared secret on Supabase side. All in-flight HS256 tokens get 401 from PostgREST; mobile clients must refresh via `/auth/supabase-token`.

Pros: simpler, no overlap window.
Cons: every mobile client in active chat at the moment of deploy sees a one-shot 401 and has to refresh. Even if the mobile client's interceptor handles 401 gracefully (it does — it retries `/auth/supabase-token`), this generates a thundering-herd refresh storm and an avoidable UX blip.

### F.4 Rollback contingency

If post-deploy smoke (§K) shows ES256 tokens being rejected by Supabase for an unforeseen reason:

1. Set `SUPABASE_JWT_PRIVATE_KEY_PATH=""` (or unset both private-key env vars) in the API's env.
2. Restart the API. `NewSupabaseJWTService` returns an error → `supabaseJWT = nil` → login soft-fails (empty supabase_token).
3. Set `SUPABASE_JWT_SECRET` back to the known-good HS256 secret.
4. After verifying the env, restart again. Service returns to HS256-only minting.

This rollback works because Strategy 1 (§F.2) leaves the Supabase HS256 trust path intact during the overlap. The Go binary itself supports both code paths during the overlap window via a single env-var flip (see §G.1).

### F.5 Runbook (chronological)

```
T-0  (pre-deploy):
       - Generate key: scripts/gen-supabase-jwt-key.sh
       - Add SUPABASE_JWT_PRIVATE_KEY_PATH, SUPABASE_JWT_KID_PATH, SUPABASE_JWKS_ISSUER
         to prod env (Render / fly.io / whatever — pattern matches Firebase)
       - Confirm GET /.well-known/jwks.json on a staging URL returns the expected JSON

T-0+5m (Supabase config):
       - Dashboard step §E.1: add third-party JWKS issuer
       - Smoke: mint a token from the existing HS256-minting API, decode it (still HS256),
         confirm it still verifies against PostgREST (HS256 path is still wired up)

T-0+15m (deploy):
       - Push the Go binary with ES256 minting enabled
       - Restart API
       - Smoke: mint a fresh token, decode (ES256, kid set), POST PostgREST → 200

T-0+1h (HS256 tokens drain):
       - All pre-deploy tokens have expired. Refresh trace shows new tokens are all ES256.

T-0+2h (cleanup):
       - Remove SUPABASE_JWT_SECRET from .env / prod env
       - Optionally rotate Supabase's shared secret (Dashboard → Settings → Auth → JWT Secret)
         to a random discarded value. This invalidates any leaked-but-unused HS256 secret.
       - Mark the deferred-ledger entry as Shipped.
```

### F.6 What if mobile holds the JWT in long-term storage?

Spot-check the mobile contract: the supabase_token is short-lived (1h) and refreshed via `/auth/supabase-token` on demand. There is no persistent storage of supabase_token on mobile beyond the active session. So the overlap window (§F.2) really does cap at 1h.

---

## G. Code structure

### G.1 New / modified files

| File | Change | Notes |
|---|---|---|
| `internal/auth/supabase_jwt.go` | **Modified** — struct fields, NewSupabaseJWTService body, MintToken signing alg, new `PublicJWKs()` method, new `JWK` type, new `LoadECPrivateKey`/`jwkEncodeCoord` helpers | One file, ~140 LOC delta |
| `internal/auth/jwks_handler.go` | **New** — `JWKSHandler` + `Register(rg)` + `jwks(c)` | ~50 LOC |
| `internal/auth/supabase_jwt_test.go` | **Modified** — flip alg assertion (HS256 → ES256), add JWKS round-trip test, add LoadECPrivateKey tests, keep the 5 existing test names so the surface is recognizable | The 5 tests preserve their `TestSupabaseJWTService_*` names; assertions update. Two new tests: `TestSupabaseJWTService_PublicJWKs_RoundTrip` and `TestLoadECPrivateKey_PKCS8AndSEC1` |
| `internal/auth/jwks_handler_test.go` | **New** — verifies JSON shape, Cache-Control, soft-fail empty-keys case | ~80 LOC |
| `internal/config/config.go` | **Modified** — new `Supabase.JWTPrivateKeyPath` (default `secrets/supabase-jwt-private.pem`), `JWTPrivateKeyPEM` (no default — inline override), `JWTKid` (no default), `JWTKidPath` (default `secrets/supabase-jwt-kid`), `JWKSIssuer` (no default — required if private-key configured). `JWTSecret` STAYS for the migration window; remove in a follow-up. | ~25 LOC |
| `internal/server/server.go` | **Modified** — new method `RegisterPublicWellKnown(fn func(rg *gin.RouterGroup))` mirroring `RegisterV1Routes` | ~10 LOC |
| `cmd/api/main.go` | **Modified** — call `srv.RegisterPublicWellKnown` to mount the JWKS route; construct `jwksH := auth.NewJWKSHandler(supabaseJWT)` and call `jwksH.Register(rg)` inside the callback | ~5 LOC |
| `.env.example` | **Modified** — add `SUPABASE_JWT_PRIVATE_KEY_PATH`, `SUPABASE_JWT_KID_PATH`, `SUPABASE_JWKS_ISSUER` with inline doc comments; comment-out `SUPABASE_JWT_SECRET` with a migration-window note | ~15 LOC |
| `scripts/gen-supabase-jwt-key.sh` | **New** — bash script wrapping the §B.3 OpenSSL incantation; idempotent (warns if `secrets/supabase-jwt-private.pem` already exists; aborts unless `-f` is passed) | ~40 LOC |
| `Makefile` | **Modified** — new target `gen-supabase-jwt-key: ; @bash scripts/gen-supabase-jwt-key.sh "$(F)"` (F=-f for force) | ~3 LOC |
| `.gitignore` | **Verify** that `secrets/` and `secrets/supabase-jwt-*` are ignored. Likely already covered by `secrets/` — confirm in spec. | 0–1 LOC |
| `docs/phase5-supabase-chat-design.md` | **Annotated, not rewritten** — add a single-line callout under §D pointing here | ~2 LOC |
| `docs/supabase-chat-deferred-features.md` | **Modified at the end** — once B4.5 ships, move the entry to the "Shipped" section with date + commit SHA | ~6 LOC |

### G.2 What the new struct field list looks like

```go
// internal/config/config.go (Supabase block additions, illustrative)
Supabase struct {
    URL            string
    ServiceRoleKey string
    AnonKey        string

    // --- HS256 path (legacy, kept for the migration window — see B4.5 §F) ---
    JWTSecret      string

    // --- ES256 path (B4.5+) ---
    JWTPrivateKeyPath string // SUPABASE_JWT_PRIVATE_KEY_PATH; default secrets/supabase-jwt-private.pem
    JWTPrivateKeyPEM  string // SUPABASE_JWT_PRIVATE_KEY_PEM;  inline override (CI / secret manager)
    JWTKidPath        string // SUPABASE_JWT_KID_PATH;         default secrets/supabase-jwt-kid
    JWTKid            string // SUPABASE_JWT_KID;              inline override
    JWKSIssuer        string // SUPABASE_JWKS_ISSUER;          required for ES256 to load

    JWTTokenTTL    time.Duration
    WebhookSecret  string
    WebhookURL     string
    DBUrl          string
}
```

### G.3 Wiring in `cmd/api/main.go`

```go
// existing
supabaseJWT, err := auth.NewSupabaseJWTService(cfg)
if err != nil {
    slogger.Warn("supabase jwt minting disabled (soft-fail)", "error", err)
    supabaseJWT = nil
}

// new (B4.5)
jwksH := auth.NewJWKSHandler(supabaseJWT) // nil-safe; empty-keys when soft-failed

// near where srv.RegisterV1Routes is called
srv.RegisterPublicWellKnown(func(rg *gin.RouterGroup) {
    jwksH.Register(rg)
})
```

That's it. Two new lines plus the handler construction.

---

## H. Sequence diagrams

### H.1 Cold start

```mermaid
sequenceDiagram
    autonumber
    participant OS as OS / env vars
    participant Main as cmd/api/main.go
    participant Cfg as config.Load
    participant Svc as auth.NewSupabaseJWTService
    participant FS as secrets/*.pem,*.kid
    participant Srv as server.Server

    Main->>Cfg: Load()
    Cfg-->>Main: cfg (JWTPrivateKeyPath, JWTKidPath, JWKSIssuer, ...)
    Main->>Svc: NewSupabaseJWTService(cfg)
    alt inline PEM env set
        Svc->>OS: SUPABASE_JWT_PRIVATE_KEY_PEM
        OS-->>Svc: PEM bytes
    else file path
        Svc->>FS: read JWTPrivateKeyPath
        FS-->>Svc: PEM bytes
    end
    Svc->>Svc: LoadECPrivateKey(PEM)
    Svc->>FS: read JWTKidPath (or env)
    FS-->>Svc: kid (uuid)
    Svc->>Svc: validate issuer URL
    Svc-->>Main: *SupabaseJWTService{privateKey, kid, issuer, ttl}
    Main->>Srv: RegisterPublicWellKnown(... jwksH.Register ...)
    Note over Main: server starts; ready to mint ES256 + serve JWKS
```

### H.2 Login → ES256 mint → mobile

```mermaid
sequenceDiagram
    autonumber
    participant M as Mobile
    participant API as Go API
    participant Svc as SupabaseJWTService
    participant DB as App PG

    M->>API: POST /api/v1/auth/login {email, password}
    API->>DB: verify credentials
    DB-->>API: user
    API->>Svc: MintToken(user.ID)
    Svc->>Svc: build claims (sub, aud, role, iss=URL, iat, exp)
    Svc->>Svc: jwt.NewWithClaims(ES256, claims); Header["kid"]=kid
    Svc->>Svc: SignedString(privateKey)
    Svc-->>API: jwt, 3600
    API-->>M: AuthResponse{ access_token, refresh_token,<br/>supabase_token: <ES256 JWT>, supabase_token_expires_in: 3600 }
    Note over M: mobile stores supabase_token in session memory only
```

### H.3 First mobile → Supabase request (JWKS fetch)

```mermaid
sequenceDiagram
    autonumber
    participant M as Mobile
    participant SB as Supabase PostgREST
    participant JWKS as Go /.well-known/jwks.json
    participant PG as Supabase PG (RLS)

    M->>SB: GET /rest/v1/messages?conversation_id=eq.X<br/>Authorization: Bearer <ES256 JWT>
    SB->>SB: decode header → alg=ES256, kid=<uuid>
    SB->>SB: look up trusted issuer by iss claim
    alt JWKS cache miss
        SB->>JWKS: GET /.well-known/jwks.json
        JWKS-->>SB: {keys: [{kty,alg,crv,kid,use,x,y}]}
        SB->>SB: cache keyed by (issuer, kid); TTL≈Cache-Control
    end
    SB->>SB: find JWK by kid → reconstruct ECDSA pubkey<br/>→ verify(jwt, pubkey, ES256)
    SB->>PG: query with auth.uid()=jwt.sub
    PG->>PG: RLS: chat_is_participant(conversation_id, auth.uid())
    PG-->>SB: rows
    SB-->>M: 200 [...rows]
```

### H.4 Soft-fail (private key missing on startup)

```mermaid
sequenceDiagram
    autonumber
    participant Main as cmd/api/main.go
    participant Svc as auth.NewSupabaseJWTService
    participant FS as secrets/
    participant API as Go API
    participant Mobile as Mobile
    participant JWKS as JWKSHandler

    Main->>Svc: NewSupabaseJWTService(cfg)
    Svc->>FS: read secrets/supabase-jwt-private.pem
    FS-->>Svc: ENOENT
    Svc-->>Main: nil, error("private key not configured")
    Main->>Main: log.Warn("supabase jwt minting disabled (soft-fail)")
    Note over Main: supabaseJWT = nil

    Mobile->>API: POST /api/v1/auth/login
    API->>API: issueTokens → supabaseJWT == nil → empty supabase_token
    API-->>Mobile: AuthResponse{ ..., supabase_token: "", supabase_token_expires_in: 0 }
    Note over Mobile: chat unavailable; non-chat UX unaffected

    Mobile->>JWKS: GET /.well-known/jwks.json   (e.g. health-check or Supabase)
    JWKS->>JWKS: svc == nil → empty keys
    JWKS-->>Mobile: 200 { "keys": [] }
    Note over JWKS: Supabase sees empty keys → cannot verify any ES256 JWT<br/>(consistent with no Supabase access at all)
```

### H.5 Key rotation (DEFERRED to v1.x — sketch only)

```mermaid
sequenceDiagram
    autonumber
    participant Op as Operator
    participant FS as secrets/
    participant API as Go API
    participant SB as Supabase

    Note over Op: New key generated alongside the old one:<br/>secrets/supabase-jwt-private-v2.pem, supabase-jwt-kid-v2
    Op->>FS: write v2 key + v2 kid
    Op->>API: env: ALL keys listed (v1 + v2);<br/>SUPABASE_JWT_ACTIVE_KID=<v2>
    Op->>API: reload / restart

    Note over API: PublicJWKs() returns [v1, v2] entries
    Note over API: MintToken signs with v2 only (the "active" key)

    SB->>API: GET /.well-known/jwks.json (cache miss)
    API-->>SB: {keys: [v1, v2]}
    SB->>SB: cache both
    Note over SB: in-flight v1 tokens still verify (kid match v1)<br/>new tokens verify with v2

    Note over Op: After T = max(TTL) + buffer (default 2h),<br/>v1 entry removed from JWKS array;<br/>SUPABASE_JWT_ACTIVE_KID stays v2
    Op->>API: env: only v2 listed; restart
    Op->>FS: delete secrets/supabase-jwt-private-v1.pem
```

The sketch validates that:

- `PublicJWKs() []JWK` returning a slice (not a single key) generalizes.
- The active-signing-kid is a separate config knob from the published-JWKS-kids set.
- File layout (`secrets/supabase-jwt-private.pem`, `supabase-jwt-private-v2.pem`, ...) can extend without renaming the v1 layout.

Building this now would expand scope. Defer.

---

## I. Failure modes / open questions

### I.1 JWKS endpoint goes down

**Mode:** transient HTTP error on Go's `/.well-known/jwks.json` (server restart, deploy, transient infra issue).
**Impact:** Supabase has the previous JWKS cached for up to its internal TTL (typically several minutes to a few hours, vendor-controlled, hinted by our `Cache-Control: max-age=3600`). Existing in-flight tokens continue to verify. New cache misses during the outage cause Supabase-side verification failures.
**Mitigation:** Cache-Control hint, soft-fail returns 200 (not 503) so caches don't treat the endpoint as dead. Tracked by §I open question 2.

### I.2 Sustained outage

**Mode:** Go API is down for longer than Supabase's JWKS cache TTL.
**Impact:** Mobile cannot mint new supabase_tokens (Go API is the minter); also, new chat verifications fail. Existing chat sessions with cached JWKS + still-live JWTs continue to work until JWT expiry (1h).
**Mitigation:** Same recovery as any API outage — restore the Go service. No special handling needed.

### I.3 Private key compromised

**Mode:** `secrets/supabase-jwt-private.pem` is leaked / suspected compromised.
**Impact:** Until rotation, an attacker holding the key can mint valid ES256 tokens.
**Mitigation:** Key rotation runbook (§H.5, deferred). For v1, the recovery is the same as today's HS256 secret leak: generate new key, deploy, remove old kid from JWKS, wait one TTL for caches to clear, revoke trust.

### I.4 Supabase Dashboard's Third-Party JWT feature unavailable on our project tier? — RESOLVED (2026-05-27)

**Resolution:** Confirmed available on Free tier. The `Authentication → Sign In / Providers → Third-Party Auth` panel is present and lists 5 named providers (Firebase, Clerk, WorkOS, Auth0, Cognito) in the dropdown. The Management API at `POST /v1/projects/{ref}/config/auth/third-party-auth` accepts the generic `{jwks_url, oidc_issuer_url}` schema directly — verified by probe with `example.com` placeholder (422 fetch-failure, not field-validation). Plan A is unblocked. See §E.3 for the API automation path.

### I.5 HTTPS requirement

**Mode:** Supabase refuses to fetch JWKS over HTTP. Local dev's plain `http://localhost:8080` won't work.
**Impact:** Local-dev smoke against the hosted Supabase project requires the JWKS to be reachable via HTTPS.
**Mitigation:** Use the existing cloudflared tunnel pattern (same as B3's webhook URL). Document in §B.7 and §K. Mention explicitly that the issuer URL and the JWKS URL must share the same scheme and host (so the issuer claim matches what Supabase derived from the JWKS URL's origin).

### I.6 `kid` collision with another third-party issuer

**Mode:** Supabase trusts multiple third-party issuers, two share the same `kid`.
**Impact:** Verification is scoped per-issuer in Supabase's design (a JWT's `iss` selects the issuer, then `kid` selects the key within that issuer's JWKS), so this should not break. Worth confirming, but not a real concern for our single-issuer setup.
**Mitigation:** None needed v1.

### I.7 Open questions for Quill / pre-spec verification

1. **Supabase Management API v3 — third-party JWT support?** Re-check the API reference. If supported, fold automation into `cmd/supabase-setup`. (See §E.3.)
2. **Supabase's effective JWKS cache TTL.** Documented or empirical? Affects rotation runbook timing.
3. **Free vs Pro tier gating** of third-party JWT (§I.4). Must verify before forge.
4. **HTTPS strict vs HTTP allowed?** Verify in Supabase docs (§I.5). If HTTPS-strict, local-dev workflow requires cloudflared (already the case for B3).
5. **Should `NewSupabaseJWTService` auto-fall-back to HS256 if `JWTSecret` is set and the private key isn't?** Decided NO (§D.2). Restate this as an open question only because the temptation is to "just" support both modes. Locked: hard cutover; overlap is Supabase-side, not Go-side.

---

## J. Phase breakdown

B4.5 is one PR. No sub-phases.

Reasoning: the change is ~250 LOC Go + 5 LOC env + 40 LOC bash + ~25 LOC tests. There is no natural midway state worth staging — without the JWKS endpoint, ES256 tokens are useless; without ES256 minting, the JWKS endpoint is dead code. They ship together.

The only deploy-time staging is the runbook in §F.5 (Supabase Dashboard config 5 minutes before Go deploy). That is operational, not a sub-phase boundary.

---

## K. Smoke plan

### K.1 Key generation (local, one-time)

```bash
$ make gen-supabase-jwt-key
generating ECDSA P-256 keypair...
wrote secrets/supabase-jwt-private.pem
wrote secrets/supabase-jwt-kid: 018f5e6c-0001-7000-8000-0000000000aa

$ openssl pkey -in secrets/supabase-jwt-private.pem -noout -text
Private-Key: (256 bit)
ASN1 OID: prime256v1
NIST CURVE: P-256
# ↑ confirm P-256

$ openssl ec -in secrets/supabase-jwt-private.pem -pubout
read EC key
-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE...
-----END PUBLIC KEY-----
# ↑ public key extraction works (used for human inspection or out-of-band sharing)
```

### K.2 JWKS endpoint serves correct format

```bash
$ make run  # API starts; loads private key + kid

$ curl -s http://localhost:8080/.well-known/jwks.json | jq
{
  "keys": [
    {
      "kty": "EC",
      "alg": "ES256",
      "crv": "P-256",
      "use": "sig",
      "kid": "018f5e6c-0001-7000-8000-0000000000aa",
      "x": "<43-char base64url>",
      "y": "<43-char base64url>"
    }
  ]
}

$ curl -sI http://localhost:8080/.well-known/jwks.json | grep -E '^(HTTP|Cache-Control|Content-Type)'
HTTP/1.1 200 OK
Cache-Control: public, max-age=3600
Content-Type: application/json; charset=utf-8
```

Validate that the `x` and `y` values are exactly 43 characters (32 bytes base64url, no padding).

### K.3 Mint a token; decode header

```bash
# Sign up a smoke user; capture supabase_token
$ TOKEN=$(curl -s -X POST http://localhost:8080/api/v1/auth/signup \
    -H 'Content-Type: application/json' \
    -d '{"email":"smoke-b45@pairly.test","password":"smokesmoke","display_name":"smoke"}' \
    | jq -r .data.supabase_token)

$ echo "$TOKEN" | cut -d. -f1 | base64 -d 2>/dev/null | jq
{
  "alg": "ES256",
  "typ": "JWT",
  "kid": "018f5e6c-0001-7000-8000-0000000000aa"
}

$ echo "$TOKEN" | cut -d. -f2 | base64 -d 2>/dev/null | jq
{
  "sub": "<user-uuid>",
  "aud": ["authenticated"],
  "role": "authenticated",
  "iss": "https://<tunnel>.trycloudflare.com",
  "iat": 1717000000,
  "exp": 1717003600
}
```

Header assertions: `alg=ES256`, `kid=<the uuid in secrets/supabase-jwt-kid>`.

### K.4 Configure Supabase Dashboard

Follow §E.1 click-path. Screenshot-worthy moments:

- The "Third Party Auth" panel in Authentication settings (presence of which validates §I.4).
- The form post-save, with a green check next to the JWKS URL (Supabase has successfully fetched our JWKS).

### K.5 RLS denial test (B4 retry)

This is the B4 verification, re-run against the new ES256 tokens — proves the trust chain end-to-end:

```bash
# Alice and Carol are smoke users from B4 setup.
# Alice is a participant in conversation X; Carol is not.
# An attachment exists at chat-attachments/chat/<X>/<msg>.jpg

$ ALICE_TOKEN=$(get-supabase-token-for alice)  # ES256
$ CAROL_TOKEN=$(get-supabase-token-for carol)  # ES256

$ curl -sI -H "Authorization: Bearer $ALICE_TOKEN" -H "apikey: $ANON_KEY" \
    "$SUPABASE_URL/storage/v1/object/chat-attachments/chat/$CONV/$MSG.jpg"
HTTP/1.1 200 OK     # ← participant, RLS allows

$ curl -sI -H "Authorization: Bearer $CAROL_TOKEN" -H "apikey: $ANON_KEY" \
    "$SUPABASE_URL/storage/v1/object/chat-attachments/chat/$CONV/$MSG.jpg"
HTTP/1.1 404 Not Found    # ← non-participant, RLS denies (Supabase masks as 404)
```

If both calls succeed (200/404), the trust chain (Go signs ES256 → Supabase fetches JWKS → verifies → RLS evaluates) is working.

### K.6 Cleanup

```bash
# Optional, after the overlap window per §F.5
$ unset SUPABASE_JWT_SECRET             # remove from .env
# Optionally rotate Supabase's HS256 shared secret via Dashboard → Settings → Auth.

# Smoke user cleanup (same pattern as previous phases)
$ curl -X DELETE -H "Authorization: Bearer $ALICE_APP_TOKEN" \
    http://localhost:8080/api/v1/users/me  # soft-delete
```

---

## End of design

When Quill drafts the implementation spec, the explicit open questions in §I.7 must be resolved (or marked as "must be checked before forge runs"). Everything else in this doc is locked.

Updates to other docs as part of this sub-phase:

- `docs/phase5-supabase-chat-design.md` — add one line under §D linking to this doc.
- `docs/supabase-chat-deferred-features.md` — once B4.5 ships, move the asymmetric-JWT entry to the "Shipped" section with date + commit SHA + brief result note.
- `memory/phase5_supabase_chat_resume.md` — add a B4.5 row to the status board.
