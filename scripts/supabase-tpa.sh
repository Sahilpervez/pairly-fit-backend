#!/usr/bin/env bash
# scripts/supabase-tpa.sh
#
# Manage Supabase Third-Party Auth (TPA) issuers via the Management API.
#
# Our Go API mints its own asymmetric (ES256) Supabase JWTs and exposes a JWKS at
# <issuer>/.well-known/jwks.json. For Supabase to TRUST those tokens (PostgREST,
# Realtime, Storage), the issuer must be registered as a custom TPA integration.
# This script lists / adds / deletes / syncs those registrations.
#
# WHEN YOU MOVE INFRASTRUCTURE (the public URL changes — e.g. new ngrok/tunnel,
# staging, prod), the issuer in the minted JWTs changes too. Use `sync`:
#
#   ./scripts/supabase-tpa.sh sync https://your-new-host.example.com
#
# `sync` registers the new issuer AND removes every other (stale) issuer, leaving
# exactly one. It does NOT touch your .env or restart the API — see the checklist
# at the bottom of this header for the full move.
#
# Usage:
#   ./scripts/supabase-tpa.sh list
#   ./scripts/supabase-tpa.sh add     <issuer-url> [jwks-url]
#   ./scripts/supabase-tpa.sh delete  <integration-id>
#   ./scripts/supabase-tpa.sh delete-issuer <issuer-url>
#   ./scripts/supabase-tpa.sh sync    <issuer-url> [jwks-url]
#
# jwks-url defaults to "<issuer-url>/.well-known/jwks.json" when omitted.
#
# Credentials (read from the environment, falling back to ./.env):
#   SUPABASE_ACCESS_TOKEN   Supabase personal access token (sbp_...). NEVER printed.
#   SUPABASE_PROJECT_REF    Project ref, e.g. zhuqlquisogwhnlpnrwx
#
# Requires: curl, jq
#
# ---------------------------------------------------------------------------
# FULL "move infrastructure" checklist (issuer URL changed):
#   1. Update .env:   SUPABASE_JWKS_ISSUER=https://NEW-HOST
#                     SUPABASE_JWKS_URL=https://NEW-HOST/.well-known/jwks.json
#   2. Restart API:   docker compose up -d --force-recreate --no-deps api
#                     (so newly minted tokens carry the new `iss`)
#   3. Make sure NEW-HOST/.well-known/jwks.json is publicly reachable over HTTPS.
#   4. Register + prune:  ./scripts/supabase-tpa.sh sync https://NEW-HOST
#   5. Verify:        mint a token, call <project>.supabase.co/rest/v1/... -> expect 200.
#   (Also update SUPABASE_WEBHOOK_URL for push notifications if that host moved.)
# ---------------------------------------------------------------------------

set -euo pipefail

# --- locate repo root (script lives in <root>/scripts) ---
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(dirname "$SCRIPT_DIR")"
ENV_FILE="${ENV_FILE:-$ROOT_DIR/.env}"
API_BASE="https://api.supabase.com"

# --- helpers ---------------------------------------------------------------
die() { echo "ERROR: $*" >&2; exit 1; }

require_cmd() {
  for c in "$@"; do
    command -v "$c" &>/dev/null || die "required command not found: $c"
  done
}

# Resolve a var from the environment, else from .env (never echoes the value).
load_var() {
  local name="$1" val=""
  eval "val=\${$name:-}"            # env first (name is a controlled identifier)
  if [[ -z "$val" && -f "$ENV_FILE" ]]; then
    val="$(grep -E "^${name}=" "$ENV_FILE" | head -1 | cut -d= -f2- || true)"
  fi
  printf '%s' "$val"
}

# Normalize: strip a single trailing slash.
strip_slash() { printf '%s' "${1%/}"; }

# Default jwks url from an issuer url.
default_jwks() { printf '%s/.well-known/jwks.json' "$(strip_slash "$1")"; }

# curl wrapper that injects auth + captures HTTP status. Sets HTTP_BODY/HTTP_CODE.
api() {
  local method="$1" path="$2" body="${3:-}"
  local args=(-sS -X "$method" "${API_BASE}${path}"
              -H "Authorization: Bearer ${ACCESS_TOKEN}"
              -w $'\n%{http_code}')
  if [[ -n "$body" ]]; then
    args+=(-H "Content-Type: application/json" -d "$body")
  fi
  local out; out="$(curl "${args[@]}")"
  HTTP_CODE="${out##*$'\n'}"
  HTTP_BODY="${out%$'\n'*}"
}

tpa_path() { printf '/v1/projects/%s/config/auth/third-party-auth' "$PROJECT_REF"; }

# --- subcommands -----------------------------------------------------------
cmd_list() {
  api GET "$(tpa_path)"
  [[ "$HTTP_CODE" == 2* ]] || die "list failed (HTTP $HTTP_CODE): $HTTP_BODY"
  echo "$HTTP_BODY" | jq '[.[] | {id, oidc_issuer_url, jwks_url, type}]'
}

cmd_add() {
  local issuer; issuer="$(strip_slash "${1:?usage: add <issuer-url> [jwks-url]}")"
  local jwks="${2:-$(default_jwks "$issuer")}"

  # idempotent: skip if already present
  api GET "$(tpa_path)"
  [[ "$HTTP_CODE" == 2* ]] || die "pre-check list failed (HTTP $HTTP_CODE): $HTTP_BODY"
  if echo "$HTTP_BODY" | jq -e --arg i "$issuer" 'any(.[]; .oidc_issuer_url == $i)' >/dev/null; then
    echo "already registered: $issuer (no-op)"; return 0
  fi

  local payload; payload="$(jq -nc --arg i "$issuer" --arg j "$jwks" \
    '{oidc_issuer_url:$i, jwks_url:$j}')"
  api POST "$(tpa_path)" "$payload"
  if [[ "$HTTP_CODE" == 422 ]]; then
    die "Supabase could not fetch the JWKS at $jwks — is it publicly reachable over HTTPS? Response: $HTTP_BODY"
  fi
  [[ "$HTTP_CODE" == 2* ]] || die "add failed (HTTP $HTTP_CODE): $HTTP_BODY"
  echo "registered: $issuer"
}

cmd_delete() {
  local id="${1:?usage: delete <integration-id>}"
  api DELETE "$(tpa_path)/$id"
  [[ "$HTTP_CODE" == 2* ]] || die "delete failed (HTTP $HTTP_CODE): $HTTP_BODY"
  echo "deleted: $id"
}

cmd_delete_issuer() {
  local issuer; issuer="$(strip_slash "${1:?usage: delete-issuer <issuer-url>}")"
  api GET "$(tpa_path)"
  [[ "$HTTP_CODE" == 2* ]] || die "list failed (HTTP $HTTP_CODE): $HTTP_BODY"
  local ids; ids="$(echo "$HTTP_BODY" | jq -r --arg i "$issuer" '.[] | select(.oidc_issuer_url == $i) | .id')"
  [[ -n "$ids" ]] || { echo "no integration found for issuer: $issuer (no-op)"; return 0; }
  while IFS= read -r id; do [[ -n "$id" ]] && cmd_delete "$id"; done <<< "$ids"
}

# Ensure EXACTLY the given issuer is registered: add if missing, delete all others.
cmd_sync() {
  local issuer; issuer="$(strip_slash "${1:?usage: sync <issuer-url> [jwks-url]}")"
  local jwks="${2:-$(default_jwks "$issuer")}"

  api GET "$(tpa_path)"
  [[ "$HTTP_CODE" == 2* ]] || die "list failed (HTTP $HTTP_CODE): $HTTP_BODY"

  # delete every issuer that is not the target
  local stale; stale="$(echo "$HTTP_BODY" | jq -r --arg i "$issuer" '.[] | select(.oidc_issuer_url != $i) | .id')"
  if [[ -n "$stale" ]]; then
    while IFS= read -r id; do
      [[ -z "$id" ]] && continue
      echo "removing stale issuer (id=$id)"
      cmd_delete "$id"
    done <<< "$stale"
  fi

  # add the target if missing
  if echo "$HTTP_BODY" | jq -e --arg i "$issuer" 'any(.[]; .oidc_issuer_url == $i)' >/dev/null; then
    echo "target already registered: $issuer"
  else
    cmd_add "$issuer" "$jwks"
  fi

  echo "--- final state ---"
  cmd_list
}

usage() {
  sed -n '2,40p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
  exit "${1:-0}"
}

# --- main ------------------------------------------------------------------
main() {
  require_cmd curl jq

  local sub="${1:-}"; shift || true
  [[ -z "$sub" || "$sub" == "-h" || "$sub" == "--help" || "$sub" == "help" ]] && usage 0

  ACCESS_TOKEN="$(load_var SUPABASE_ACCESS_TOKEN)"
  PROJECT_REF="$(load_var SUPABASE_PROJECT_REF)"
  [[ -n "$ACCESS_TOKEN" ]] || die "SUPABASE_ACCESS_TOKEN not set (env or $ENV_FILE)"
  [[ -n "$PROJECT_REF"  ]] || die "SUPABASE_PROJECT_REF not set (env or $ENV_FILE)"

  case "$sub" in
    list)          cmd_list ;;
    add)           cmd_add "$@" ;;
    delete)        cmd_delete "$@" ;;
    delete-issuer) cmd_delete_issuer "$@" ;;
    sync)          cmd_sync "$@" ;;
    *)             echo "unknown subcommand: $sub" >&2; usage 1 ;;
  esac
}

main "$@"
