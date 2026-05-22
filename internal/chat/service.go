package chat

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/pairly/fit-backend/internal/match"
	"github.com/pairly/fit-backend/internal/storage"
)

// ErrInvalidContentType is returned when a non-image content-type is used for upload.
var ErrInvalidContentType = errors.New("unsupported content type")

// ChatNotifier is satisfied structurally by *notification.Service.
// Defined here (consumer package) so chat does not import notification.
type ChatNotifier interface {
	Notify(ctx context.Context, userID uuid.UUID, kind string, payload any) error
}

// Service handles chat business logic.
type Service struct {
	repo     ChatRepository
	notifier ChatNotifier
	blob     storage.BlobStore
	log      *slog.Logger
}

// NewService creates a new chat Service.
func NewService(repo ChatRepository, notifier ChatNotifier, blob storage.BlobStore, log *slog.Logger) *Service {
	return &Service{repo: repo, notifier: notifier, blob: blob, log: log}
}

// authorize loads the conversation and its match, verifies the caller is a participant,
// and checks that the match has not been dissolved.
//
// Returns: (conversation, otherParticipantID, error).
//   - Non-participant → ErrConversationNotFound (404 hides existence).
//   - Dissolved match → ErrForbidden (403 — caller legitimately knew this thread).
func (s *Service) authorize(ctx context.Context, conversationID, userID uuid.UUID) (*match.Conversation, uuid.UUID, error) {
	conv, err := s.repo.GetConversationByID(ctx, conversationID)
	if err != nil {
		return nil, uuid.Nil, err // ErrConversationNotFound bubbles
	}

	m, err := s.repo.GetMatchByID(ctx, conv.MatchID)
	if err != nil {
		return nil, uuid.Nil, err // dangling match → ErrConversationNotFound
	}

	if m.UnmatchedAt != nil {
		return nil, uuid.Nil, ErrForbidden // thread frozen
	}

	if userID != m.UserAID && userID != m.UserBID {
		return nil, uuid.Nil, ErrConversationNotFound // hide existence from non-participants
	}

	other := m.UserBID
	if userID == m.UserBID {
		other = m.UserAID
	}

	return conv, other, nil
}

// ListConversations returns all non-unmatched conversations for the caller, newest first.
// Returns an empty slice (never nil) when no conversations exist.
func (s *Service) ListConversations(ctx context.Context, userID uuid.UUID) ([]ConversationResponse, error) {
	rows, err := s.repo.ListConversations(ctx, userID)
	if err != nil {
		return nil, err
	}

	out := make([]ConversationResponse, 0, len(rows))
	for _, p := range rows {
		resp := ConversationResponse{
			ID:            p.ConversationID,
			MatchID:       p.MatchID,
			LastMessageAt: p.LastMessageAt,
			OtherUserID:   p.OtherUserID,
		}
		if p.LastMessage != nil {
			mr := p.LastMessage.ToResponse()
			resp.LastMessage = &mr
		}
		out = append(out, resp)
	}
	return out, nil
}

// GetMessages returns paginated messages for a conversation, newest first.
// Clamps limit to [1,100] (default 30) and offset to ≥0.
func (s *Service) GetMessages(ctx context.Context, userID, convID uuid.UUID, limit, offset int) ([]MessageResponse, int64, error) {
	if _, _, err := s.authorize(ctx, convID, userID); err != nil {
		return nil, 0, err
	}

	if limit <= 0 {
		limit = 30
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}

	rows, total, err := s.repo.GetMessages(ctx, convID, limit, offset)
	if err != nil {
		return nil, 0, err
	}

	out := make([]MessageResponse, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.ToResponse())
	}
	return out, total, nil
}

// SendMessage inserts a message (and bumps last_message_at in one txn), returns
// the MessageResponse immediately, then fires a non-blocking push to the other participant.
func (s *Service) SendMessage(ctx context.Context, userID, convID uuid.UUID, req SendMessageRequest) (MessageResponse, error) {
	conv, other, err := s.authorize(ctx, convID, userID)
	if err != nil {
		return MessageResponse{}, err
	}
	_ = conv // authorisation confirmed; conv not used further

	msg := &Message{
		ID:             uuid.New(),
		ConversationID: convID,
		SenderID:       userID,
		Kind:           req.Kind,
		Body:           req.Body,
		CreatedAt:      time.Now(),
	}

	if err := s.repo.SendMessage(ctx, msg); err != nil {
		return MessageResponse{}, fmt.Errorf("sending message: %w", err)
	}

	resp := msg.ToResponse()

	// Fire non-blocking push after the DB write succeeds.
	// Uses a detached context.Background() with its own timeout so the push
	// outlives the HTTP request and is never cancelled by it.
	go func() {
		defer func() {
			if r := recover(); r != nil {
				s.log.Error("chat push goroutine panic", "recover", r, "conversation_id", convID)
			}
		}()
		nctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.notifier.Notify(nctx, other, "chat_message", map[string]any{
			"conversation_id": convID,
			"message_id":      msg.ID,
			"sender_id":       userID,
		}); err != nil {
			s.log.Error("chat unread notify failed", "conversation_id", convID, "recipient", other, "error", err)
		}
	}()

	return resp, nil
}

// MarkRead idempotently marks messages up to upToMessageID as read for userID.
func (s *Service) MarkRead(ctx context.Context, userID, convID, upToMessageID uuid.UUID) error {
	if _, _, err := s.authorize(ctx, convID, userID); err != nil {
		return err
	}
	return s.repo.MarkRead(ctx, convID, userID, upToMessageID)
}

// contentTypeToExt maps allowed image content-types to file extensions.
var contentTypeToExt = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/webp": ".webp",
	"image/gif":  ".gif",
}

// PresignUpload returns a presigned upload URL for an image in this conversation.
// Non-image content-types yield ErrInvalidContentType (translated to 400 at the handler).
func (s *Service) PresignUpload(ctx context.Context, userID, convID uuid.UUID, contentType string) (UploadURLResponse, error) {
	if _, _, err := s.authorize(ctx, convID, userID); err != nil {
		return UploadURLResponse{}, err
	}

	ext, ok := contentTypeToExt[contentType]
	if !ok {
		return UploadURLResponse{}, ErrInvalidContentType
	}

	key := fmt.Sprintf("chat/%s/%s%s", convID, uuid.New(), ext)

	res, err := s.blob.PresignedUpload(ctx, key, contentType, 10*time.Minute)
	if err != nil {
		return UploadURLResponse{}, fmt.Errorf("presigning upload: %w", err)
	}

	return UploadURLResponse{
		URL:  res.URL,
		Key:  res.Key,
		Host: s.blob.PublicURL(key),
	}, nil
}
