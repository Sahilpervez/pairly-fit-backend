package qr

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// QR token format: "<nonce-hex>.<mac-hex>", where
//
//	mac = HMAC-SHA256(secret, eventID:attendeeID:expiresAtUnix:nonce)
//
// Before this consolidation the token was a bare HMAC over
// eventID:attendeeID:expiresAt with no nonce, and the verify path only looked
// the string up in the meetups table — the MAC was never recomputed, so the
// secret protected nothing (GAPS #10, "security theater"). Two consequences
// beyond the theater: the derivation was deterministic, so re-issuing a meetup
// with the same expiry produced a byte-identical token and collided with the
// unique index on qr_token; and a write to meetups.qr_token could repoint a
// token at a different meetup undetected.
//
// The nonce makes every issued token unique, and verifyQRToken re-derives the
// MAC from the stored row before a scan is accepted, which is what makes
// QR_HMAC_SECRET load-bearing: the token is now cryptographically bound to the
// (event, attendee, expiry) triple it was issued for.
const qrNonceBytes = 16

// generateQRToken mints a fresh, unique token bound to the given meetup facts.
func generateQRToken(secret string, eventID, attendeeID uuid.UUID, expiresAt time.Time) (string, error) {
	nonce := make([]byte, qrNonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("reading random bytes for qr nonce: %w", err)
	}
	nonceHex := hex.EncodeToString(nonce)
	return nonceHex + "." + qrMAC(secret, eventID, attendeeID, expiresAt, nonceHex), nil
}

// verifyQRToken reports whether token is a well-formed token that this secret
// issued for exactly this (event, attendee, expiry) triple.
func verifyQRToken(secret, token string, eventID, attendeeID uuid.UUID, expiresAt time.Time) bool {
	nonceHex, mac, found := strings.Cut(token, ".")
	if !found || nonceHex == "" || mac == "" {
		return false
	}
	want := qrMAC(secret, eventID, attendeeID, expiresAt, nonceHex)
	return subtle.ConstantTimeCompare([]byte(mac), []byte(want)) == 1
}

func qrMAC(secret string, eventID, attendeeID uuid.UUID, expiresAt time.Time, nonceHex string) string {
	h := hmac.New(sha256.New, []byte(secret))
	// hash.Hash writes never fail.
	_, _ = fmt.Fprintf(h, "%s:%s:%d:%s", eventID, attendeeID, expiresAt.Unix(), nonceHex)
	return hex.EncodeToString(h.Sum(nil))
}
