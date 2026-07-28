package notification

import (
	"context"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/push"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// somePayload is a placeholder PushPayload for tests that don't care about
// the exact title/body content, only about the reap side effect.
func somePayload() push.PushPayload {
	return push.PushPayload{Title: "t", Body: "b"}
}

// buildNotifySvc mirrors buildWebhookSvc (webhook_test.go) — struct-literal
// construction to avoid needing every NewService dependency.
func buildNotifySvc(t *testing.T, repo *fakeRepo, pusher *fakePusher) *Service {
	t.Helper()
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	return &Service{
		repo:   repo,
		pusher: pusher,
		log:    log,
	}
}

func TestNotify_UsesRenderedPayload(t *testing.T) {
	repo := &fakeRepo{tokensForUser: []string{"tok1"}}
	pusher := &fakePusher{}
	svc := buildNotifySvc(t, repo, pusher)

	bookingID := uuid.New()
	require.NoError(t, svc.Notify(context.Background(), uuid.New(), string(domain.NotifBookingNew), map[string]any{
		"booking_id":   bookingID,
		"booking_kind": "coach_online",
		"display_name": "Sam",
	}))

	// Allow the detached goroutine in SendToTokens to finish.
	time.Sleep(50 * time.Millisecond)

	pusher.mu.Lock()
	defer pusher.mu.Unlock()
	assert.Equal(t, "New booking request", pusher.lastPayload.Title)
	assert.Equal(t, "Sam requested a session", pusher.lastPayload.Body)
	assert.Equal(t, "booking_new", pusher.lastPayload.Data["kind"])
	assert.Equal(t, bookingID.String(), pusher.lastPayload.Data["booking_id"])
}

func TestSendToTokens_ReapsInvalidTokens(t *testing.T) {
	repo := &fakeRepo{}
	pusher := &fakePusher{invalidToRet: []string{"dead1", "dead2"}}
	svc := buildNotifySvc(t, repo, pusher)

	require.NoError(t, svc.SendToTokens(context.Background(), []string{"dead1", "dead2", "live1"}, somePayload()))

	// Allow the detached goroutine to settle.
	time.Sleep(50 * time.Millisecond)

	repo.mu.Lock()
	defer repo.mu.Unlock()
	assert.ElementsMatch(t, []string{"dead1", "dead2"}, repo.deletedByValue)
}

func TestSendToTokens_NoReapWhenNoInvalidTokens(t *testing.T) {
	repo := &fakeRepo{}
	pusher := &fakePusher{invalidToRet: nil}
	svc := buildNotifySvc(t, repo, pusher)

	require.NoError(t, svc.SendToTokens(context.Background(), []string{"live1"}, somePayload()))

	// Allow the detached goroutine to settle.
	time.Sleep(50 * time.Millisecond)

	repo.mu.Lock()
	defer repo.mu.Unlock()
	assert.Empty(t, repo.deletedByValue, "DeleteTokensByValue must not be called when invalid is empty")
}
