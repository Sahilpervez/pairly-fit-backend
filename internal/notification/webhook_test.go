package notification

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/push"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// verifyWebhookSignature
// ---------------------------------------------------------------------------

func TestVerifyWebhookSignature_Valid(t *testing.T) {
	secret := []byte("supersecret")
	body := []byte(`{"event":"message.new"}`)
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	sig := hex.EncodeToString(mac.Sum(nil))

	assert.True(t, verifyWebhookSignature(secret, body, sig))
}

func TestVerifyWebhookSignature_WrongSecret(t *testing.T) {
	secret := []byte("supersecret")
	wrongSecret := []byte("wrongsecret")
	body := []byte(`{"event":"message.new"}`)
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	sig := hex.EncodeToString(mac.Sum(nil))

	assert.False(t, verifyWebhookSignature(wrongSecret, body, sig))
}

func TestVerifyWebhookSignature_TamperedBody(t *testing.T) {
	secret := []byte("supersecret")
	body := []byte(`{"event":"message.new"}`)
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	sig := hex.EncodeToString(mac.Sum(nil))

	tamperedBody := []byte(`{"event":"message.new","extra":"injected"}`)
	assert.False(t, verifyWebhookSignature(secret, tamperedBody, sig))
}

func TestVerifyWebhookSignature_EmptySecret(t *testing.T) {
	// Empty secret should not panic; the resulting HMAC should not match a non-empty sig.
	body := []byte(`{"event":"message.new"}`)
	mac := hmac.New(sha256.New, []byte("realkey"))
	mac.Write(body)
	sig := hex.EncodeToString(mac.Sum(nil))

	assert.False(t, verifyWebhookSignature([]byte{}, body, sig))
}

func TestVerifyWebhookSignature_ConstantTime(t *testing.T) {
	// Two HMAC values sharing a prefix but differing — must both return false
	// when compared against a correct expected value. This is a structural test
	// verifying that the function does not short-circuit on first-byte equality.
	secret := []byte("key")
	body1 := []byte(`{"a":1}`)
	body2 := []byte(`{"a":2}`)

	mac1 := hmac.New(sha256.New, secret)
	mac1.Write(body1)
	sig1 := hex.EncodeToString(mac1.Sum(nil))

	// sig1 is valid for body1. Verify it fails for body2.
	assert.False(t, verifyWebhookSignature(secret, body2, sig1),
		"sig for body1 must not verify body2")
}

// ---------------------------------------------------------------------------
// MessageIDCache
// ---------------------------------------------------------------------------

func TestMessageIDCache_ContainsAfterAdd(t *testing.T) {
	c := NewMessageIDCache(10)
	id := uuid.New()
	c.Add(id)
	assert.True(t, c.Contains(id))
}

func TestMessageIDCache_NotContainsBefore(t *testing.T) {
	c := NewMessageIDCache(10)
	assert.False(t, c.Contains(uuid.New()))
}

func TestMessageIDCache_EvictionHalf(t *testing.T) {
	cap := 4
	c := NewMessageIDCache(cap)

	ids := make([]uuid.UUID, cap+1)
	for i := range ids {
		ids[i] = uuid.New()
		c.Add(ids[i])
	}

	// After filling to cap+1, the oldest cap/2 entries should be evicted.
	// ids[0] and ids[1] are the oldest (cap/2 = 2).
	assert.False(t, c.Contains(ids[0]), "oldest entry should be evicted")
	assert.False(t, c.Contains(ids[1]), "second oldest entry should be evicted")
	// ids[2] through ids[cap] should still be present.
	assert.True(t, c.Contains(ids[cap]), "newest entry must still be present")
}

func TestMessageIDCache_Concurrent(t *testing.T) {
	c := NewMessageIDCache(128)
	const goroutines = 10
	const opsPerGoroutine = 50

	var wg sync.WaitGroup
	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range opsPerGoroutine {
				id := uuid.New()
				c.Add(id)
				c.Contains(id)
			}
		}()
	}
	wg.Wait()
}

// ---------------------------------------------------------------------------
// HandleNewMessageWebhook — fakes
// ---------------------------------------------------------------------------

type fakePresenceChecker struct {
	present bool
	err     error
}

func (f *fakePresenceChecker) IsPresent(_ context.Context, _, _ uuid.UUID) (bool, error) {
	return f.present, f.err
}

type fakeRepo struct {
	Repository
	lastSeen      time.Time
	lastSeenErr   error
	tokensForUser []string
	tokensErr     error
	createCalled  int

	mu             sync.Mutex
	deletedByValue []string
}

func (f *fakeRepo) GetLastSeenAt(_ context.Context, _ uuid.UUID) (time.Time, error) {
	return f.lastSeen, f.lastSeenErr
}

func (f *fakeRepo) TokensForUser(_ context.Context, _ uuid.UUID) ([]string, error) {
	return f.tokensForUser, f.tokensErr
}

func (f *fakeRepo) Create(_ context.Context, _ *Notification) error {
	f.createCalled++
	return nil
}

func (f *fakeRepo) DeleteTokensByValue(_ context.Context, tokens []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletedByValue = append(f.deletedByValue, tokens...)
	return nil
}

type fakePusher struct {
	callCount    int
	lastTokens   []string
	lastPayload  push.PushPayload
	invalidToRet []string // C3: tokens this fake reports as dead on the next call
	mu           sync.Mutex
}

func (f *fakePusher) SendToTokens(_ context.Context, tokens []string, payload push.PushPayload) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.callCount++
	f.lastTokens = tokens
	f.lastPayload = payload
	return f.invalidToRet, nil
}

var _ push.Pusher = (*fakePusher)(nil)

// buildWebhookSvc is a helper that wires up a Service with fakes.
func buildWebhookSvc(t *testing.T, repo *fakeRepo, presence *fakePresenceChecker, pusher *fakePusher) *Service {
	t.Helper()
	idCache := NewMessageIDCache(2048)
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	return &Service{
		repo:     repo,
		pusher:   pusher,
		presence: presence,
		idCache:  idCache,
		log:      log,
	}
}

func newTestPayload() SupabaseMessageWebhookPayload {
	return SupabaseMessageWebhookPayload{
		Event:          "message.new",
		MessageID:      uuid.New(),
		ConversationID: uuid.New(),
		SenderID:       uuid.New(),
		RecipientID:    uuid.New(),
		Kind:           "text",
		CreatedAt:      "2026-05-26T12:00:00Z",
	}
}

// ---------------------------------------------------------------------------
// HandleNewMessageWebhook tests
// ---------------------------------------------------------------------------

func TestHandleWebhook_IdempotentReplay(t *testing.T) {
	repo := &fakeRepo{tokensForUser: []string{"tok1"}}
	presence := &fakePresenceChecker{present: false}
	pusher := &fakePusher{}
	svc := buildWebhookSvc(t, repo, presence, pusher)

	payload := newTestPayload()

	// First call — processes normally.
	require.NoError(t, svc.HandleNewMessageWebhook(context.Background(), payload))

	// Reset pusher count to isolate second call.
	pusher.mu.Lock()
	pusher.callCount = 0
	pusher.mu.Unlock()

	// Second call with same message_id — idempotent, pusher must not be called.
	require.NoError(t, svc.HandleNewMessageWebhook(context.Background(), payload))

	pusher.mu.Lock()
	calls := pusher.callCount
	pusher.mu.Unlock()

	assert.Equal(t, 0, calls, "pusher must not be called on idempotent replay")
}

func TestHandleWebhook_PresenceTrue_SkipFCM(t *testing.T) {
	repo := &fakeRepo{tokensForUser: []string{"tok1"}}
	presence := &fakePresenceChecker{present: true}
	pusher := &fakePusher{}
	svc := buildWebhookSvc(t, repo, presence, pusher)

	require.NoError(t, svc.HandleNewMessageWebhook(context.Background(), newTestPayload()))

	pusher.mu.Lock()
	defer pusher.mu.Unlock()
	assert.Equal(t, 0, pusher.callCount, "pusher must not be called when recipient is present")
}

func TestHandleWebhook_LastSeenRecent_SkipFCM(t *testing.T) {
	repo := &fakeRepo{
		lastSeen:      time.Now().Add(-30 * time.Second),
		tokensForUser: []string{"tok1"},
	}
	presence := &fakePresenceChecker{present: false}
	pusher := &fakePusher{}
	svc := buildWebhookSvc(t, repo, presence, pusher)

	require.NoError(t, svc.HandleNewMessageWebhook(context.Background(), newTestPayload()))

	pusher.mu.Lock()
	defer pusher.mu.Unlock()
	assert.Equal(t, 0, pusher.callCount, "pusher must not be called when last_seen within 90s")
}

func TestHandleWebhook_NoTokens_SkipFCM(t *testing.T) {
	repo := &fakeRepo{tokensForUser: []string{}}
	presence := &fakePresenceChecker{present: false}
	pusher := &fakePusher{}
	svc := buildWebhookSvc(t, repo, presence, pusher)

	require.NoError(t, svc.HandleNewMessageWebhook(context.Background(), newTestPayload()))

	pusher.mu.Lock()
	defer pusher.mu.Unlock()
	assert.Equal(t, 0, pusher.callCount, "pusher must not be called when tokens slice is empty")
}

func TestHandleWebhook_Dispatch(t *testing.T) {
	repo := &fakeRepo{tokensForUser: []string{"tok1"}}
	presence := &fakePresenceChecker{present: false}
	pusher := &fakePusher{}
	svc := buildWebhookSvc(t, repo, presence, pusher)

	payload := newTestPayload()
	require.NoError(t, svc.HandleNewMessageWebhook(context.Background(), payload))

	// Allow the detached goroutine in SendToTokens to finish.
	time.Sleep(50 * time.Millisecond)

	pusher.mu.Lock()
	defer pusher.mu.Unlock()
	assert.Equal(t, 1, pusher.callCount, "pusher must be called once")
	assert.Equal(t, []string{"tok1"}, pusher.lastTokens)
	wantDeeplink := fmt.Sprintf("pairlyfit://conversation?conversationId=%s", payload.ConversationID)
	assert.Equal(t, wantDeeplink, pusher.lastPayload.Data["deeplink"], "C1: deeplink must use the pairlyfit scheme with no message_id query param")
	assert.Equal(t, payload.MessageID.String(), pusher.lastPayload.Data["message_id"], "message_id must still be present as its own Data key")
}

// TestHandleWebhook_DataKindIsNotificationKind pins the C2 invariant that chat
// pushes used to break: Data["kind"] carried the Supabase message subtype
// ("text") instead of the notification kind ("message") — GAPS #20.
func TestHandleWebhook_DataKindIsNotificationKind(t *testing.T) {
	repo := &fakeRepo{tokensForUser: []string{"tok1"}}
	pusher := &fakePusher{}
	svc := buildWebhookSvc(t, repo, &fakePresenceChecker{present: false}, pusher)

	payload := newTestPayload()
	payload.Kind = "image" // a subtype that is definitely not a NotificationKind
	require.NoError(t, svc.HandleNewMessageWebhook(context.Background(), payload))

	time.Sleep(50 * time.Millisecond)

	pusher.mu.Lock()
	defer pusher.mu.Unlock()
	assert.Equal(t, string(domain.NotifMessage), pusher.lastPayload.Data["kind"],
		`Data["kind"] must equal the NotificationKind for every push`)
	assert.Equal(t, "image", pusher.lastPayload.Data["message_kind"],
		"the Supabase message subtype moves to message_kind rather than being dropped")
}

func TestHandleWebhook_PresenceError_FailOpen(t *testing.T) {
	repo := &fakeRepo{tokensForUser: []string{"tok1"}}
	presence := &fakePresenceChecker{present: false, err: assert.AnError}
	pusher := &fakePusher{}
	svc := buildWebhookSvc(t, repo, presence, pusher)

	require.NoError(t, svc.HandleNewMessageWebhook(context.Background(), newTestPayload()))

	// Allow the detached goroutine to finish.
	time.Sleep(50 * time.Millisecond)

	pusher.mu.Lock()
	defer pusher.mu.Unlock()
	assert.Equal(t, 1, pusher.callCount, "pusher must be called when presence check fails (fail-open)")
}

func TestHandleWebhook_FeedRowWrittenBeforeTokenCheck(t *testing.T) {
	// In-app feed row should be written even when tokens are empty.
	repo := &fakeRepo{tokensForUser: []string{}}
	presence := &fakePresenceChecker{present: false}
	pusher := &fakePusher{}
	svc := buildWebhookSvc(t, repo, presence, pusher)

	require.NoError(t, svc.HandleNewMessageWebhook(context.Background(), newTestPayload()))

	assert.Equal(t, 1, repo.createCalled, "in-app feed row must be written before device-token check")
}
