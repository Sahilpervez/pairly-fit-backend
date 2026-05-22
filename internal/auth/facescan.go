package auth

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/pairly/fit-backend/internal/domain"
)

// Verifier is the interface for face scan verification providers.
type Verifier interface {
	Verify(ctx context.Context, proof string) (FaceScanResult, error)
}

// FaceScanResult holds the output of a face scan verification.
type FaceScanResult struct {
	Gender    domain.Gender
	Confidence float64
}

// ErrLowConfidence is returned when the face scan confidence is below threshold.
var ErrLowConfidence = errors.New("low confidence in face scan result")

// StubVerifier is a development-only face scan verifier.
type StubVerifier struct{}

// Verify implements the Verifier interface for development.
// It parses a JSON proof payload like: {"user_id": "...", "gender": "male|female", "confidence": 0.95}
func (s *StubVerifier) Verify(ctx context.Context, proof string) (FaceScanResult, error) {
	if os.Getenv("APP_ENV") != "development" {
		return FaceScanResult{}, errors.New("face scan stub is only available in development")
	}

	var p struct {
		UserID     string  `json:"user_id"`
		Gender     string  `json:"gender"`
		Confidence float64 `json:"confidence"`
	}
	if err := json.Unmarshal([]byte(proof), &p); err != nil {
		return FaceScanResult{}, errors.New("invalid proof JSON")
	}

	if p.Confidence < 0.8 {
		return FaceScanResult{}, ErrLowConfidence
	}

	gender := strings.ToLower(p.Gender)
	switch gender {
	case "male":
		return FaceScanResult{Gender: domain.GenderMale, Confidence: p.Confidence}, nil
	case "female":
		return FaceScanResult{Gender: domain.GenderFemale, Confidence: p.Confidence}, nil
	default:
		return FaceScanResult{}, errors.New("invalid gender in proof")
	}
}
