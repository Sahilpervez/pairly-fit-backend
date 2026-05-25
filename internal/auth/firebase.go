package auth

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	firebase "firebase.google.com/go/v4"
	fbauth "firebase.google.com/go/v4/auth"
	"google.golang.org/api/option"
)

// FirebaseClaims holds the parsed claims from a Firebase ID token.
type FirebaseClaims struct {
	UID   string
	Phone string // E.164 phone number from the "phone_number" claim
}

// FirebaseVerifier is the interface for verifying Firebase ID tokens.
type FirebaseVerifier interface {
	Verify(ctx context.Context, idToken string) (*FirebaseClaims, error)
}

// FirebaseAuthVerifier verifies Firebase ID tokens using the Firebase Admin SDK.
type FirebaseAuthVerifier struct {
	client *fbauth.Client
}

// NewFirebaseAuthVerifier initialises a FirebaseAuthVerifier from a service-account
// credentials file. Returns an error if the file is missing or malformed.
func NewFirebaseAuthVerifier(credentialsPath string) (*FirebaseAuthVerifier, error) {
	app, err := firebase.NewApp(context.Background(), nil, option.WithCredentialsFile(credentialsPath))
	if err != nil {
		return nil, err
	}
	client, err := app.Auth(context.Background())
	if err != nil {
		return nil, err
	}
	return &FirebaseAuthVerifier{client: client}, nil
}

// Verify calls Firebase's VerifyIDToken (no revocation check per spec decision 4).
func (v *FirebaseAuthVerifier) Verify(ctx context.Context, idToken string) (*FirebaseClaims, error) {
	tok, err := v.client.VerifyIDToken(ctx, idToken)
	if err != nil {
		return nil, err
	}
	phone, _ := tok.Claims["phone_number"].(string)
	return &FirebaseClaims{UID: tok.UID, Phone: phone}, nil
}

// StubFirebaseVerifier is a development-only Firebase verifier.
// It accepts a JSON payload instead of a real ID token:
//
//	{"uid":"<uid>","phone_number":"+1..."}
//
// Gated on APP_ENV=="development", mirroring StubVerifier in facescan.go.
type StubFirebaseVerifier struct{}

// Verify parses the stub JSON. Only works when APP_ENV is "development".
func (v *StubFirebaseVerifier) Verify(ctx context.Context, idToken string) (*FirebaseClaims, error) {
	if os.Getenv("APP_ENV") != "development" {
		return nil, errors.New("firebase stub is only available in development")
	}
	var p struct {
		UID   string `json:"uid"`
		Phone string `json:"phone_number"`
	}
	if err := json.Unmarshal([]byte(idToken), &p); err != nil {
		return nil, errors.New("invalid stub proof JSON")
	}
	return &FirebaseClaims{UID: p.UID, Phone: p.Phone}, nil
}

var _ FirebaseVerifier = (*FirebaseAuthVerifier)(nil)
var _ FirebaseVerifier = (*StubFirebaseVerifier)(nil)

// NewFirebaseVerifier returns a StubFirebaseVerifier when credentialsPath is empty,
// otherwise a FirebaseAuthVerifier. Mirrors push.New.
func NewFirebaseVerifier(credentialsPath string) (FirebaseVerifier, error) {
	if credentialsPath == "" {
		return &StubFirebaseVerifier{}, nil
	}
	return NewFirebaseAuthVerifier(credentialsPath)
}
