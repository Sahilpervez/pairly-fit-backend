package chatadmin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

// ErrForbidden is returned when the caller is not a participant in the conversation.
var ErrForbidden = errors.New("not a participant in this conversation")

// ErrInvalidContentType is returned when the content_type is not in the allowed set.
// NOTE: this sentinel is only reachable if the handler's binding+validator is bypassed
// (e.g. direct service calls from tests). The handler's oneof tag catches it first.
var ErrInvalidContentType = errors.New("unsupported content type")

// contentTypeExtensions maps allowed MIME types to file extensions.
// Only these four types may be uploaded to chat-attachments (matches bucket policy).
var contentTypeExtensions = map[string]string{
	"image/jpeg": "jpg",
	"image/png":  "png",
	"image/webp": "webp",
	"image/gif":  "gif",
}

const (
	chatAttachmentsBucket = "chat-attachments"
	presignTTL            = time.Hour // 1h per brief §10 egress mitigations
	presignTTLSeconds     = 3600
)

// Service handles presign-upload authorization and URL generation.
type Service struct {
	supabase SupabaseClient
	log      *slog.Logger
}

// NewService creates a chatadmin Service.
func NewService(supabase SupabaseClient, log *slog.Logger) *Service {
	return &Service{supabase: supabase, log: log}
}

// PresignAttachmentUpload authorizes the caller and returns a presigned upload URL
// for the chat-attachments bucket.
//
// Steps:
//  1. Validate contentType is in the allowed set.
//  2. Fetch conversation participants from Supabase (single PK GET).
//  3. Verify userID is among the participants → ErrForbidden if not.
//  4. Generate a new messageID (uuid.New()).
//  5. Derive the file extension from contentType.
//  6. Compute the storage key: chat/<convID>/<msgID>.<ext>.
//  7. Call supabase.CreatePresignedUploadURL to get the signed upload URL.
//  8. Return PresignAttachmentUploadResponse.
func (s *Service) PresignAttachmentUpload(
	ctx context.Context,
	userID uuid.UUID,
	conversationID uuid.UUID,
	contentType string,
) (*PresignAttachmentUploadResponse, error) {
	// Step 1 — content type guard (belt-and-suspenders; handler validates first).
	ext, ok := contentTypeExtensions[contentType]
	if !ok {
		return nil, ErrInvalidContentType
	}

	// Step 2 — fetch participants (Supabase round-trip, design risk §I.10 note 3).
	participants, err := s.supabase.GetConversationParticipants(ctx, conversationID)
	if err != nil {
		return nil, fmt.Errorf("chatadmin: get participants: %w", err)
	}

	// Step 3 — authorization.
	if !isParticipant(participants, userID) {
		s.log.WarnContext(ctx, "chatadmin: presign forbidden",
			"user_id", userID,
			"conversation_id", conversationID,
		)
		return nil, ErrForbidden
	}

	// Step 4 — pre-generate message ID.
	messageID := uuid.New()

	// Step 5+6 — storage key.
	key := fmt.Sprintf("chat/%s/%s.%s", conversationID, messageID, ext)

	// Step 7 — presign.
	uploadURL, _, err := s.supabase.CreatePresignedUploadURL(ctx, chatAttachmentsBucket, key, presignTTL)
	if err != nil {
		return nil, fmt.Errorf("chatadmin: create presigned url: %w", err)
	}

	s.log.InfoContext(ctx, "chatadmin: presign issued",
		"user_id", userID,
		"conversation_id", conversationID,
		"message_id", messageID,
		"key", key,
	)

	return &PresignAttachmentUploadResponse{
		UploadURL:     uploadURL,
		AttachmentKey: key,
		MessageID:     messageID.String(),
		ExpiresIn:     presignTTLSeconds,
	}, nil
}
