package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- fakes -------------------------------------------------------------------

// fakeWarnLogger captures calls to Warn so tests can assert that the
// Registry logged a warning for unknown event types. Implements the
// interface{ Warn(msg string, args ...any) } that NewRegistry expects.
type fakeWarnLogger struct {
	mu    sync.Mutex
	calls []warnCall
}

type warnCall struct {
	msg  string
	args []any
}

func (l *fakeWarnLogger) Warn(msg string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, warnCall{msg: msg, args: args})
}

func (l *fakeWarnLogger) callCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.calls)
}

// fakeSupabaseClient is a hand-written SupabaseRestClient fake that records
// each call. It satisfies the consumer-local SupabaseRestClient interface
// declared in dispatchers.go (all five methods).
type fakeSupabaseClient struct {
	mu sync.Mutex

	upsertCalls []UserUpsertPayload
	upsertErr   error

	softDeleteCalls []uuid.UUID
	softDeleteErr   error

	createConvDMCalls []ConversationCreateDMPayload
	createConvDMErr   error

	archiveConvCalls []uuid.UUID
	archiveConvErr   error

	createConvCoachDMCalls []ConversationCreateCoachDMPayload
	createConvCoachDMErr   error
}

func (c *fakeSupabaseClient) UpsertChatUser(_ context.Context, payload UserUpsertPayload) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.upsertCalls = append(c.upsertCalls, payload)
	return c.upsertErr
}

func (c *fakeSupabaseClient) SoftDeleteChatUser(_ context.Context, userID uuid.UUID) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.softDeleteCalls = append(c.softDeleteCalls, userID)
	return c.softDeleteErr
}

func (c *fakeSupabaseClient) CreateConversationDM(_ context.Context, payload ConversationCreateDMPayload) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.createConvDMCalls = append(c.createConvDMCalls, payload)
	return c.createConvDMErr
}

func (c *fakeSupabaseClient) ArchiveConversation(_ context.Context, conversationID uuid.UUID) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.archiveConvCalls = append(c.archiveConvCalls, conversationID)
	return c.archiveConvErr
}

func (c *fakeSupabaseClient) CreateConversationCoachDM(_ context.Context, payload ConversationCreateCoachDMPayload) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.createConvCoachDMCalls = append(c.createConvCoachDMCalls, payload)
	return c.createConvCoachDMErr
}

// --- Registry ----------------------------------------------------------------

// TestRegistry_DispatchKnownEvent_CallsHandler verifies that a registered
// handler is invoked exactly once for its event_type and that the dispatch
// returns nil when the handler does.
func TestRegistry_DispatchKnownEvent_CallsHandler(t *testing.T) {
	logger := &fakeWarnLogger{}
	reg := NewRegistry(logger)

	var (
		calls   int
		gotEvt  Outbox
	)
	reg.Register("user.upsert", func(_ context.Context, e Outbox) error {
		calls++
		gotEvt = e
		return nil
	})

	evt := Outbox{
		ID:          uuid.New(),
		EventType:   "user.upsert",
		AggregateID: uuid.New(),
		Payload:     []byte(`{"user_id":"00000000-0000-0000-0000-000000000000"}`),
	}
	err := reg.Dispatch(context.Background(), evt)

	require.NoError(t, err)
	assert.Equal(t, 1, calls, "handler must be called exactly once")
	assert.Equal(t, evt.ID, gotEvt.ID, "handler must receive the dispatched event")
	assert.Zero(t, logger.callCount(), "no warning logged for known event type")
}

// TestRegistry_DispatchUnknownEvent_SkipsWithWarn verifies the design's
// "skip unknown events" rule: Dispatch returns nil (NOT an error — must
// not dead-letter) and emits a warn log with the event_type.
func TestRegistry_DispatchUnknownEvent_SkipsWithWarn(t *testing.T) {
	logger := &fakeWarnLogger{}
	reg := NewRegistry(logger)
	// No handler registered.

	err := reg.Dispatch(context.Background(), Outbox{
		EventType:   "future.unknown.event",
		AggregateID: uuid.New(),
	})

	assert.NoError(t, err, "unknown events must NOT return an error (no dead-letter spam)")
	require.Equal(t, 1, logger.callCount(), "exactly one warn log emitted")
	logged := logger.calls[0]
	// Confirm the warn payload includes event_type as a kv attribute.
	// args is [key, value, key, value, ...] slog-style.
	found := false
	for i := 0; i+1 < len(logged.args); i += 2 {
		if k, ok := logged.args[i].(string); ok && k == "event_type" {
			if v, ok := logged.args[i+1].(string); ok && v == "future.unknown.event" {
				found = true
				break
			}
		}
	}
	assert.True(t, found, "warn log must include event_type=future.unknown.event in args; got %v", logged.args)
}

// TestRegistry_DispatchHandlerError_Propagates verifies that an error from
// the handler is returned by Dispatch unchanged.
func TestRegistry_DispatchHandlerError_Propagates(t *testing.T) {
	logger := &fakeWarnLogger{}
	reg := NewRegistry(logger)

	wantErr := errors.New("handler exploded")
	reg.Register("user.upsert", func(_ context.Context, _ Outbox) error {
		return wantErr
	})

	err := reg.Dispatch(context.Background(), Outbox{EventType: "user.upsert"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, wantErr) || err.Error() == wantErr.Error(),
		"Dispatch must propagate handler error; got: %v", err)
}

// --- user.upsert handler -----------------------------------------------------

// TestNewUserUpsertHandler_CallsClient verifies that the handler decodes
// the payload and forwards it to client.UpsertChatUser intact.
func TestNewUserUpsertHandler_CallsClient(t *testing.T) {
	client := &fakeSupabaseClient{}
	handler := NewUserUpsertHandler(client)

	want := UserUpsertPayload{
		UserID:         uuid.New(),
		DisplayName:    "alice",
		VerifiedGender: "verified",
		IsBanned:       false,
	}
	payloadBytes, err := json.Marshal(want)
	require.NoError(t, err)

	err = handler(context.Background(), Outbox{
		EventType: "user.upsert",
		Payload:   payloadBytes,
	})
	require.NoError(t, err)

	require.Len(t, client.upsertCalls, 1, "client.UpsertChatUser must be called once")
	assert.Equal(t, want, client.upsertCalls[0], "client must receive the deserialized payload intact")
	assert.Empty(t, client.softDeleteCalls, "SoftDeleteChatUser must not be called")
}

// TestNewUserUpsertHandler_UnmarshalError verifies that malformed JSON in
// the payload returns an error tagged with "user.upsert unmarshal" and
// does NOT call the client.
func TestNewUserUpsertHandler_UnmarshalError(t *testing.T) {
	client := &fakeSupabaseClient{}
	handler := NewUserUpsertHandler(client)

	err := handler(context.Background(), Outbox{
		EventType: "user.upsert",
		Payload:   []byte("this-is-not-json"),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "user.upsert unmarshal",
		"error must be tagged with handler name")
	assert.Empty(t, client.upsertCalls, "client must not be called when unmarshal fails")
}

// TestNewUserUpsertHandler_ClientErrorPropagates verifies that an error
// from the Supabase client propagates to the caller (which leads to
// MarkRetry / MarkDead in drainOnce).
func TestNewUserUpsertHandler_ClientErrorPropagates(t *testing.T) {
	clientErr := errors.New("supabase 503")
	client := &fakeSupabaseClient{upsertErr: clientErr}
	handler := NewUserUpsertHandler(client)

	payload, _ := json.Marshal(UserUpsertPayload{UserID: uuid.New()})
	err := handler(context.Background(), Outbox{Payload: payload})
	require.Error(t, err)
	assert.True(t, errors.Is(err, clientErr) || err.Error() == clientErr.Error(),
		"client error must propagate; got: %v", err)
}

// --- user.delete handler -----------------------------------------------------

// TestNewUserDeleteHandler_CallsClient verifies that the handler decodes
// the payload and forwards only payload.UserID to SoftDeleteChatUser.
func TestNewUserDeleteHandler_CallsClient(t *testing.T) {
	client := &fakeSupabaseClient{}
	handler := NewUserDeleteHandler(client)

	userID := uuid.New()
	payloadBytes, err := json.Marshal(UserDeletePayload{UserID: userID})
	require.NoError(t, err)

	err = handler(context.Background(), Outbox{
		EventType: "user.delete",
		Payload:   payloadBytes,
	})
	require.NoError(t, err)

	require.Len(t, client.softDeleteCalls, 1, "SoftDeleteChatUser must be called once")
	assert.Equal(t, userID, client.softDeleteCalls[0],
		"SoftDeleteChatUser must receive payload.UserID")
	assert.Empty(t, client.upsertCalls, "UpsertChatUser must not be called")
}

// TestNewUserDeleteHandler_UnmarshalError verifies the error tagging path
// for user.delete (mirrors user.upsert unmarshal).
func TestNewUserDeleteHandler_UnmarshalError(t *testing.T) {
	client := &fakeSupabaseClient{}
	handler := NewUserDeleteHandler(client)

	err := handler(context.Background(), Outbox{
		EventType: "user.delete",
		Payload:   []byte("definitely-not-json"),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "user.delete unmarshal",
		"error must be tagged with handler name")
	assert.Empty(t, client.softDeleteCalls, "client must not be called when unmarshal fails")
}

// TestNewUserDeleteHandler_ClientErrorPropagates verifies that a client
// error from SoftDeleteChatUser propagates to the caller.
func TestNewUserDeleteHandler_ClientErrorPropagates(t *testing.T) {
	clientErr := errors.New("supabase patch 404")
	client := &fakeSupabaseClient{softDeleteErr: clientErr}
	handler := NewUserDeleteHandler(client)

	payload, _ := json.Marshal(UserDeletePayload{UserID: uuid.New()})
	err := handler(context.Background(), Outbox{Payload: payload})
	require.Error(t, err)
	assert.True(t, errors.Is(err, clientErr) || err.Error() == clientErr.Error(),
		"client error must propagate; got: %v", err)
}

// --- conversation.create.dm handler ------------------------------------------

// TestConversationCreateDMHandler_HappyPath verifies the handler decodes the
// payload and forwards it to client.CreateConversationDM intact.
func TestConversationCreateDMHandler_HappyPath(t *testing.T) {
	client := &fakeSupabaseClient{}
	handler := NewConversationCreateDMHandler(client)

	want := ConversationCreateDMPayload{
		ConversationID: uuid.New(),
		MatchID:        uuid.New(),
		UserAID:        uuid.New(),
		UserBID:        uuid.New(),
	}
	payloadBytes, err := json.Marshal(want)
	require.NoError(t, err)

	err = handler(context.Background(), Outbox{
		EventType: "conversation.create.dm",
		Payload:   payloadBytes,
	})
	require.NoError(t, err)

	require.Len(t, client.createConvDMCalls, 1, "CreateConversationDM must be called once")
	got := client.createConvDMCalls[0]
	assert.Equal(t, want.ConversationID, got.ConversationID)
	assert.Equal(t, want.MatchID, got.MatchID)
	assert.Equal(t, want.UserAID, got.UserAID)
	assert.Equal(t, want.UserBID, got.UserBID)
	assert.Empty(t, client.archiveConvCalls, "ArchiveConversation must not be called")
}

// TestConversationCreateDMHandler_MalformedJSON verifies that malformed JSON
// returns an error tagged with "conversation.create.dm unmarshal" and does not
// call the client.
func TestConversationCreateDMHandler_MalformedJSON(t *testing.T) {
	client := &fakeSupabaseClient{}
	handler := NewConversationCreateDMHandler(client)

	err := handler(context.Background(), Outbox{
		EventType: "conversation.create.dm",
		Payload:   []byte("not json"),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "conversation.create.dm unmarshal",
		"error must be tagged with handler name")
	assert.Empty(t, client.createConvDMCalls, "client must not be called when unmarshal fails")
}

// TestConversationCreateDMHandler_ClientError verifies that a client error is
// returned so the outbox marks the row for retry.
func TestConversationCreateDMHandler_ClientError(t *testing.T) {
	clientErr := errors.New("supabase rpc 503")
	client := &fakeSupabaseClient{createConvDMErr: clientErr}
	handler := NewConversationCreateDMHandler(client)

	payload, _ := json.Marshal(ConversationCreateDMPayload{
		ConversationID: uuid.New(),
		MatchID:        uuid.New(),
		UserAID:        uuid.New(),
		UserBID:        uuid.New(),
	})
	err := handler(context.Background(), Outbox{Payload: payload})
	require.Error(t, err)
	assert.True(t, errors.Is(err, clientErr) || err.Error() == clientErr.Error(),
		"client error must propagate; got: %v", err)
}

// --- conversation.archive handler --------------------------------------------

// TestConversationArchiveHandler_HappyPath verifies the handler decodes the
// payload and forwards only the conversation_id to ArchiveConversation.
func TestConversationArchiveHandler_HappyPath(t *testing.T) {
	client := &fakeSupabaseClient{}
	handler := NewConversationArchiveHandler(client)

	convID := uuid.New()
	payloadBytes, err := json.Marshal(ConversationArchivePayload{
		ConversationID: convID,
		Reason:         "unmatched",
	})
	require.NoError(t, err)

	err = handler(context.Background(), Outbox{
		EventType: "conversation.archive",
		Payload:   payloadBytes,
	})
	require.NoError(t, err)

	require.Len(t, client.archiveConvCalls, 1, "ArchiveConversation must be called once")
	assert.Equal(t, convID, client.archiveConvCalls[0],
		"ArchiveConversation must receive the decoded conversation_id")
	assert.Empty(t, client.createConvDMCalls, "CreateConversationDM must not be called")
}

// TestConversationArchiveHandler_MalformedJSON verifies the error tagging path
// for conversation.archive.
func TestConversationArchiveHandler_MalformedJSON(t *testing.T) {
	client := &fakeSupabaseClient{}
	handler := NewConversationArchiveHandler(client)

	err := handler(context.Background(), Outbox{
		EventType: "conversation.archive",
		Payload:   []byte("{broken"),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "conversation.archive unmarshal",
		"error must be tagged with handler name")
	assert.Empty(t, client.archiveConvCalls, "client must not be called when unmarshal fails")
}

// --- conversation.create.coach_dm handler ------------------------------------

// TestConversationCreateCoachDMHandler_HappyPath verifies the handler decodes
// the payload and forwards it to client.CreateConversationCoachDM intact.
func TestConversationCreateCoachDMHandler_HappyPath(t *testing.T) {
	client := &fakeSupabaseClient{}
	handler := NewConversationCreateCoachDMHandler(client)

	want := ConversationCreateCoachDMPayload{
		ConversationID: uuid.New(),
		BookingID:      uuid.New(),
		ClientID:       uuid.New(),
		ProviderID:     uuid.New(),
	}
	payloadBytes, err := json.Marshal(want)
	require.NoError(t, err)

	err = handler(context.Background(), Outbox{
		EventType: "conversation.create.coach_dm",
		Payload:   payloadBytes,
	})
	require.NoError(t, err)

	require.Len(t, client.createConvCoachDMCalls, 1, "CreateConversationCoachDM must be called once")
	got := client.createConvCoachDMCalls[0]
	assert.Equal(t, want.ConversationID, got.ConversationID)
	assert.Equal(t, want.BookingID, got.BookingID)
	assert.Equal(t, want.ClientID, got.ClientID)
	assert.Equal(t, want.ProviderID, got.ProviderID)
	assert.Empty(t, client.archiveConvCalls, "ArchiveConversation must not be called")
	assert.Empty(t, client.createConvDMCalls, "CreateConversationDM must not be called")
}

// TestConversationCreateCoachDMHandler_MalformedJSON verifies that malformed JSON
// returns an error tagged with "conversation.create.coach_dm unmarshal".
func TestConversationCreateCoachDMHandler_MalformedJSON(t *testing.T) {
	client := &fakeSupabaseClient{}
	handler := NewConversationCreateCoachDMHandler(client)

	err := handler(context.Background(), Outbox{
		EventType: "conversation.create.coach_dm",
		Payload:   []byte("not json"),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "conversation.create.coach_dm unmarshal",
		"error must be tagged with handler name")
	assert.Empty(t, client.createConvCoachDMCalls, "client must not be called when unmarshal fails")
}

// TestConversationCreateCoachDMHandler_ClientError verifies that a client error
// is returned so the outbox marks the row for retry (FK violation included).
func TestConversationCreateCoachDMHandler_ClientError(t *testing.T) {
	clientErr := errors.New("supabase timeout")
	client := &fakeSupabaseClient{createConvCoachDMErr: clientErr}
	handler := NewConversationCreateCoachDMHandler(client)

	payload, _ := json.Marshal(ConversationCreateCoachDMPayload{
		ConversationID: uuid.New(),
		BookingID:      uuid.New(),
		ClientID:       uuid.New(),
		ProviderID:     uuid.New(),
	})
	err := handler(context.Background(), Outbox{Payload: payload})
	require.Error(t, err)
	assert.True(t, errors.Is(err, clientErr) || err.Error() == clientErr.Error(),
		"client error must propagate; got: %v", err)
}
