package match

import (
	"context"
	"errors"

	"github.com/google/uuid"
)

var (
	ErrMatchNotFound = errors.New("match not found")
	ErrNotAuthorized = errors.New("not authorized to unmatch this conversation")
)

// Service handles match business logic.
type Service struct {
	repo MatchRepository
}

// NewService creates a new match Service.
func NewService(repo MatchRepository) *Service {
	return &Service{repo: repo}
}

// ListMatches returns all matches for a user.
func (s *Service) ListMatches(ctx context.Context, userID uuid.UUID) ([]MatchListItem, error) {
	matches, err := s.repo.GetMatches(ctx, userID)
	if err != nil {
		return nil, err
	}

	var items []MatchListItem
	for _, m := range matches {
		items = append(items, MatchListItem{
			ID:      m.ID,
			UserAID: m.UserAID,
			UserBID: m.UserBID,
			CreatedAt: m.CreatedAt,
			OtherUser: &OtherUserInfo{
				ID:           m.OtherUserID,
				Name:         m.OtherUserName,
				Photos:       []string{m.OtherUserPhoto},
				FitnessLevel: m.OtherUserFit,
			},
		})
	}
	return items, nil
}

// Unmatch removes a match and marks the conversation as inactive.
func (s *Service) Unmatch(ctx context.Context, matchID, userID uuid.UUID) error {
	m, err := s.repo.GetMatch(ctx, matchID)
	if err != nil {
		return err
	}
	if m == nil {
		return ErrMatchNotFound
	}
	if m.UserAID != userID && m.UserBID != userID {
		return ErrNotAuthorized
	}
	return s.repo.Unmatch(ctx, matchID, userID)
}

// GetMatch returns a single match by ID.
func (s *Service) GetMatch(ctx context.Context, matchID uuid.UUID) (*Match, error) {
	return s.repo.GetMatch(ctx, matchID)
}