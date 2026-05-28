package chatadmin

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeSupabaseClient is a hand-written fake implementing SupabaseClient.
// Fields are functions so each test can inject its own behaviour.
type fakeSupabaseClient struct {
	participantsFunc func(ctx context.Context, convID uuid.UUID) ([]uuid.UUID, error)
	presignFunc      func(ctx context.Context, bucket, key string, ttl time.Duration) (string, string, error)
}

func (f *fakeSupabaseClient) GetConversationParticipants(ctx context.Context, conversationID uuid.UUID) ([]uuid.UUID, error) {
	return f.participantsFunc(ctx, conversationID)
}

func (f *fakeSupabaseClient) CreatePresignedUploadURL(ctx context.Context, bucket, key string, ttl time.Duration) (string, string, error) {
	return f.presignFunc(ctx, bucket, key, ttl)
}

// newTestService builds a Service backed by a fakeSupabaseClient using the
// provided function fields. Any nil field will panic if invoked — intentional
// to make tests explicit about which methods they exercise.
func newTestService(participants func(context.Context, uuid.UUID) ([]uuid.UUID, error), presign func(context.Context, string, string, time.Duration) (string, string, error)) *Service {
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	fake := &fakeSupabaseClient{
		participantsFunc: participants,
		presignFunc:      presign,
	}
	return NewService(fake, log)
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

func TestPresignAttachmentUpload_HappyPath(t *testing.T) {
	userID := uuid.New()
	convID := uuid.New()
	wantURL := "https://supabase.example.com/storage/v1/object/upload/sign/chat-attachments/chat/x.jpg?token=abc"

	svc := newTestService(
		func(_ context.Context, _ uuid.UUID) ([]uuid.UUID, error) {
			return []uuid.UUID{userID, uuid.New()}, nil
		},
		func(_ context.Context, _, _ string, _ time.Duration) (string, string, error) {
			return wantURL, "abc", nil
		},
	)

	resp, err := svc.PresignAttachmentUpload(context.Background(), userID, convID, "image/jpeg")
	require.NoError(t, err)
	require.NotNil(t, resp)

	assert.True(t, strings.HasPrefix(resp.AttachmentKey, "chat/"), "attachment_key must start with 'chat/'")
	assert.True(t, strings.HasSuffix(resp.AttachmentKey, ".jpg"), "attachment_key must end with '.jpg'")

	_, parseErr := uuid.Parse(resp.MessageID)
	assert.NoError(t, parseErr, "message_id must be a valid UUID")

	assert.Equal(t, wantURL, resp.UploadURL)
	assert.Equal(t, 3600, resp.ExpiresIn)
}

func TestPresignAttachmentUpload_NotParticipant(t *testing.T) {
	userID := uuid.New()
	convID := uuid.New()

	svc := newTestService(
		func(_ context.Context, _ uuid.UUID) ([]uuid.UUID, error) {
			// Return two UUIDs that are NOT the calling userID.
			return []uuid.UUID{uuid.New(), uuid.New()}, nil
		},
		nil, // presignFunc must not be called
	)

	resp, err := svc.PresignAttachmentUpload(context.Background(), userID, convID, "image/jpeg")
	assert.Nil(t, resp)
	assert.True(t, errors.Is(err, ErrForbidden), "expected ErrForbidden, got: %v", err)
}

func TestPresignAttachmentUpload_InvalidContentType(t *testing.T) {
	svc := newTestService(nil, nil) // neither func should be invoked

	resp, err := svc.PresignAttachmentUpload(context.Background(), uuid.New(), uuid.New(), "application/x-malicious")
	assert.Nil(t, resp)
	assert.True(t, errors.Is(err, ErrInvalidContentType), "expected ErrInvalidContentType, got: %v", err)
}

func TestPresignAttachmentUpload_ParticipantFetchError(t *testing.T) {
	userID := uuid.New()
	fetchErr := errors.New("network timeout")

	svc := newTestService(
		func(_ context.Context, _ uuid.UUID) ([]uuid.UUID, error) {
			return nil, fetchErr
		},
		nil, // presignFunc must not be called
	)

	resp, err := svc.PresignAttachmentUpload(context.Background(), userID, uuid.New(), "image/jpeg")
	assert.Nil(t, resp)
	require.Error(t, err)
	assert.False(t, errors.Is(err, ErrForbidden), "wrapped network error must not be ErrForbidden")
}

func TestPresignAttachmentUpload_PresignClientError(t *testing.T) {
	userID := uuid.New()
	presignErr := errors.New("storage unreachable")

	svc := newTestService(
		func(_ context.Context, _ uuid.UUID) ([]uuid.UUID, error) {
			return []uuid.UUID{userID}, nil
		},
		func(_ context.Context, _, _ string, _ time.Duration) (string, string, error) {
			return "", "", presignErr
		},
	)

	resp, err := svc.PresignAttachmentUpload(context.Background(), userID, uuid.New(), "image/jpeg")
	assert.Nil(t, resp)
	require.Error(t, err)
	assert.False(t, errors.Is(err, ErrForbidden), "presign error must not be ErrForbidden")
}

func TestPresignAttachmentUpload_KeyFormat(t *testing.T) {
	userID := uuid.New()
	convID := uuid.New()

	var capturedKey string
	svc := newTestService(
		func(_ context.Context, _ uuid.UUID) ([]uuid.UUID, error) {
			return []uuid.UUID{userID}, nil
		},
		func(_ context.Context, _, key string, _ time.Duration) (string, string, error) {
			capturedKey = key
			return "https://example.com/signed", "tok", nil
		},
	)

	resp, err := svc.PresignAttachmentUpload(context.Background(), userID, convID, "image/png")
	require.NoError(t, err)
	require.NotNil(t, resp)

	// Parse the message_id from the response and reconstruct the expected key.
	msgID, parseErr := uuid.Parse(resp.MessageID)
	require.NoError(t, parseErr)

	expectedKey := "chat/" + convID.String() + "/" + msgID.String() + ".png"
	assert.Equal(t, expectedKey, resp.AttachmentKey, "attachment_key must follow chat/<convID>/<msgID>.<ext> format")
	assert.Equal(t, expectedKey, capturedKey, "key passed to presignFunc must match attachment_key")
}
