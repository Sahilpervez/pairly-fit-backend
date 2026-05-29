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
