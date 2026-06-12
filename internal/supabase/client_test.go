package supabase

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/outbox"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// capturedRequest snapshots the parts of an inbound request a test asserts on.
// We can't keep *http.Request long after the handler returns because Body is
// a one-shot reader.
type capturedRequest struct {
	method string
	path   string
	query  string
	header http.Header
	body   []byte
}

// newMockSupabase spins up an httptest.NewServer whose handler records the
// inbound request and returns the supplied status code with an optional body.
// Returns the server (for URL) and a pointer the test reads after the call.
func newMockSupabase(t *testing.T, status int, respBody string) (*httptest.Server, *capturedRequest, *sync.Mutex) {
	t.Helper()
	captured := &capturedRequest{}
	mu := &sync.Mutex{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		captured.method = r.Method
		captured.path = r.URL.Path
		captured.query = r.URL.RawQuery
		captured.header = r.Header.Clone()
		captured.body = body

		if respBody != "" {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(status)
		if respBody != "" {
			_, _ = w.Write([]byte(respBody))
		}
	}))
	t.Cleanup(server.Close)
	return server, captured, mu
}

// --- UpsertChatUser ----------------------------------------------------------

// TestClient_UpsertChatUser_PostsToCorrectURL verifies the request shape:
// POST /rest/v1/chat_users?on_conflict=id with the required headers and a
// JSON body containing the payload fields.
func TestClient_UpsertChatUser_PostsToCorrectURL(t *testing.T) {
	server, captured, mu := newMockSupabase(t, http.StatusCreated, "")
	const key = "service-role-key-XYZ"
	c := New(server.URL, key)

	avatar := "https://example.com/a.jpg"
	payload := outbox.UserUpsertPayload{
		UserID:         uuid.New(),
		DisplayName:    "alice",
		AvatarURL:      &avatar,
		VerifiedGender: "verified",
		IsBanned:       false,
	}
	err := c.UpsertChatUser(context.Background(), payload)
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()

	assert.Equal(t, http.MethodPost, captured.method, "must POST")
	assert.Equal(t, "/rest/v1/chat_users", captured.path, "path must be /rest/v1/chat_users")
	assert.Equal(t, "on_conflict=id", captured.query, "query must include on_conflict=id")

	// Required headers.
	assert.Equal(t, key, captured.header.Get("apikey"), "apikey header must equal service-role key")
	assert.Equal(t, "Bearer "+key, captured.header.Get("Authorization"),
		"Authorization header must be Bearer <service-role-key>")
	assert.Equal(t, "application/json", captured.header.Get("Content-Type"))
	prefer := captured.header.Get("Prefer")
	assert.Contains(t, prefer, "resolution=merge-duplicates",
		"Prefer header must include resolution=merge-duplicates")

	// Body shape — JSON containing the documented keys.
	var body map[string]any
	require.NoError(t, json.Unmarshal(captured.body, &body))
	assert.Equal(t, payload.UserID.String(), body["id"])
	assert.Equal(t, payload.DisplayName, body["display_name"])
	assert.Equal(t, avatar, body["avatar_url"])
	assert.Equal(t, payload.VerifiedGender, body["verified_gender"])
	assert.Equal(t, false, body["is_banned"])
	assert.Contains(t, body, "updated_at", "body must include updated_at")
}

// TestClient_UpsertChatUser_2xxOK verifies that 201/200/204 responses
// return nil. Per the spec, all 2xx codes are success.
func TestClient_UpsertChatUser_2xxOK(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusCreated, http.StatusNoContent} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server, _, _ := newMockSupabase(t, status, "")
			c := New(server.URL, "key")
			err := c.UpsertChatUser(context.Background(), outbox.UserUpsertPayload{
				UserID: uuid.New(),
			})
			assert.NoError(t, err, "status %d must be success", status)
		})
	}
}

// TestClient_UpsertChatUser_409Conflict verifies the idempotent path:
// 409 + merge-duplicates is treated as success.
func TestClient_UpsertChatUser_409Conflict(t *testing.T) {
	server, _, _ := newMockSupabase(t, http.StatusConflict, `{"code":"23505"}`)
	c := New(server.URL, "key")

	err := c.UpsertChatUser(context.Background(), outbox.UserUpsertPayload{UserID: uuid.New()})
	assert.NoError(t, err, "409 must be treated as success (idempotent upsert)")
}

// TestClient_UpsertChatUser_4xxError verifies that 4xx responses other
// than 409 return an error containing the status code.
func TestClient_UpsertChatUser_4xxError(t *testing.T) {
	server, _, _ := newMockSupabase(t, http.StatusBadRequest, `{"error":"bad request"}`)
	c := New(server.URL, "key")

	err := c.UpsertChatUser(context.Background(), outbox.UserUpsertPayload{UserID: uuid.New()})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "400", "error must include 400 status code")
}

// TestClient_UpsertChatUser_5xxError verifies that 5xx responses return
// an error containing the status code.
func TestClient_UpsertChatUser_5xxError(t *testing.T) {
	server, _, _ := newMockSupabase(t, http.StatusInternalServerError, "")
	c := New(server.URL, "key")

	err := c.UpsertChatUser(context.Background(), outbox.UserUpsertPayload{UserID: uuid.New()})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "500", "error must include 500 status code")
}

// TestClient_UpsertChatUser_ForwardsContext verifies that the client uses
// the supplied context — a context cancelled before the call aborts the
// request before any HTTP I/O. We use a buffered chan signal so the read
// is race-safe.
func TestClient_UpsertChatUser_ForwardsContext(t *testing.T) {
	handlerCalled := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case handlerCalled <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	c := New(server.URL, "key")
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	err := c.UpsertChatUser(ctx, outbox.UserUpsertPayload{UserID: uuid.New()})
	require.Error(t, err, "cancelled context must cause an error")

	select {
	case <-handlerCalled:
		t.Fatal("handler must not be invoked when ctx is pre-cancelled")
	default:
	}
}

// --- SoftDeleteChatUser ------------------------------------------------------

// TestClient_SoftDeleteChatUser_PatchesCorrectURL verifies the PATCH
// request shape: PATCH /rest/v1/chat_users?id=eq.<uuid> with deleted_at
// in the body.
func TestClient_SoftDeleteChatUser_PatchesCorrectURL(t *testing.T) {
	server, captured, mu := newMockSupabase(t, http.StatusNoContent, "")
	const key = "service-role-key"
	c := New(server.URL, key)

	userID := uuid.New()
	err := c.SoftDeleteChatUser(context.Background(), userID)
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()

	assert.Equal(t, http.MethodPatch, captured.method, "must PATCH")
	assert.Equal(t, "/rest/v1/chat_users", captured.path)
	assert.Contains(t, captured.query, "id=eq."+userID.String(),
		"query must select row by id; got %q", captured.query)

	// Headers.
	assert.Equal(t, key, captured.header.Get("apikey"))
	assert.Equal(t, "Bearer "+key, captured.header.Get("Authorization"))
	assert.Equal(t, "application/json", captured.header.Get("Content-Type"))

	// Body includes deleted_at.
	bodyStr := string(captured.body)
	assert.True(t, strings.Contains(bodyStr, "deleted_at"),
		"body must include deleted_at; got %q", bodyStr)
}

// TestClient_SoftDeleteChatUser_2xxOK verifies success for 200/204.
func TestClient_SoftDeleteChatUser_2xxOK(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusNoContent} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server, _, _ := newMockSupabase(t, status, "")
			c := New(server.URL, "key")
			err := c.SoftDeleteChatUser(context.Background(), uuid.New())
			assert.NoError(t, err, "status %d must be success", status)
		})
	}
}

// TestClient_SoftDeleteChatUser_4xxError verifies that 4xx returns an
// error containing the status code.
func TestClient_SoftDeleteChatUser_4xxError(t *testing.T) {
	server, _, _ := newMockSupabase(t, http.StatusUnauthorized, "")
	c := New(server.URL, "key")

	err := c.SoftDeleteChatUser(context.Background(), uuid.New())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401", "error must include 401 status code")
}

// TestClient_SoftDeleteChatUser_5xxError verifies 5xx returns an error.
func TestClient_SoftDeleteChatUser_5xxError(t *testing.T) {
	server, _, _ := newMockSupabase(t, http.StatusBadGateway, "")
	c := New(server.URL, "key")

	err := c.SoftDeleteChatUser(context.Background(), uuid.New())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "502", "error must include 502 status code")
}

// --- IsPresent ---------------------------------------------------------------

// TestIsPresent_True verifies that a non-empty array response returns true.
func TestIsPresent_True(t *testing.T) {
	server, _, _ := newMockSupabase(t, http.StatusOK, `[{"joined_at":"2026-05-26T12:00:00Z"}]`)
	c := New(server.URL, "service-role-key")

	present, err := c.IsPresent(context.Background(), uuid.New(), uuid.New())
	require.NoError(t, err)
	assert.True(t, present, "non-empty array must return true")
}

// TestIsPresent_False verifies that an empty array response returns false.
func TestIsPresent_False(t *testing.T) {
	server, _, _ := newMockSupabase(t, http.StatusOK, `[]`)
	c := New(server.URL, "service-role-key")

	present, err := c.IsPresent(context.Background(), uuid.New(), uuid.New())
	require.NoError(t, err)
	assert.False(t, present, "empty array must return false")
}

// TestIsPresent_ServerError verifies that a 500 response returns an error.
func TestIsPresent_ServerError(t *testing.T) {
	server, _, _ := newMockSupabase(t, http.StatusInternalServerError, "")
	c := New(server.URL, "service-role-key")

	present, err := c.IsPresent(context.Background(), uuid.New(), uuid.New())
	require.Error(t, err)
	assert.False(t, present)
	assert.Contains(t, err.Error(), "500")
}

// TestIsPresent_Headers verifies that the required auth headers are sent.
func TestIsPresent_Headers(t *testing.T) {
	server, captured, mu := newMockSupabase(t, http.StatusOK, `[]`)
	const key = "service-role-key-XYZ"
	c := New(server.URL, key)

	_, err := c.IsPresent(context.Background(), uuid.New(), uuid.New())
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()

	assert.Equal(t, key, captured.header.Get("apikey"), "apikey header must equal service-role key")
	assert.Equal(t, "Bearer "+key, captured.header.Get("Authorization"))
	assert.Equal(t, "application/json", captured.header.Get("Accept"))
}

// TestIsPresent_URLParams verifies that the URL contains the required query params.
func TestIsPresent_URLParams(t *testing.T) {
	server, captured, mu := newMockSupabase(t, http.StatusOK, `[]`)
	c := New(server.URL, "key")

	convID := uuid.New()
	userID := uuid.New()
	_, err := c.IsPresent(context.Background(), convID, userID)
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()

	assert.Contains(t, captured.query, "user_id=eq."+userID.String(), "query must include user_id=eq.<uid>")
	assert.Contains(t, captured.query, "conversation_id=eq."+convID.String(), "query must include conversation_id=eq.<cid>")
	assert.Contains(t, captured.query, "joined_at=gte.", "query must include joined_at=gte.")
}

// --- GetConversationParticipants ---------------------------------------------

// TestGetConversationParticipants_TwoRows verifies two rows are returned correctly.
func TestGetConversationParticipants_TwoRows(t *testing.T) {
	idA := uuid.New()
	idB := uuid.New()
	respBody, err := json.Marshal([]map[string]string{
		{"user_id": idA.String()},
		{"user_id": idB.String()},
	})
	require.NoError(t, err)

	server, _, _ := newMockSupabase(t, http.StatusOK, string(respBody))
	c := New(server.URL, "key")

	participants, err := c.GetConversationParticipants(context.Background(), uuid.New())
	require.NoError(t, err)
	require.Len(t, participants, 2)
	assert.Contains(t, participants, idA)
	assert.Contains(t, participants, idB)
}

// TestGetConversationParticipants_Empty verifies an empty response returns zero-length slice.
func TestGetConversationParticipants_Empty(t *testing.T) {
	server, _, _ := newMockSupabase(t, http.StatusOK, `[]`)
	c := New(server.URL, "key")

	participants, err := c.GetConversationParticipants(context.Background(), uuid.New())
	require.NoError(t, err)
	assert.Len(t, participants, 0, "empty response must return zero-length slice")
	assert.NotNil(t, participants, "must not be nil")
}

// --- CreatePresignedUploadURL ------------------------------------------------

// TestCreatePresignedUploadURL_HappyPath verifies the full request shape and
// response unmarshal: POST method, correct URL path, expiresIn query param,
// service-role headers, and full URL construction.
func TestCreatePresignedUploadURL_HappyPath(t *testing.T) {
	const key = "service-role-key-XYZ"
	const bucket = "chat-attachments"
	const objectKey = "chat/018f5e6c/018f5e6c.jpg"
	// Supabase returns a relative URL; the client must prepend baseURL.
	relativeURL := "/storage/v1/object/upload/sign/" + bucket + "/" + objectKey + "?token=abc"
	respBody := `{"url":"` + relativeURL + `","token":"abc"}`

	server, captured, mu := newMockSupabase(t, http.StatusOK, respBody)
	c := New(server.URL, key)

	uploadURL, token, err := c.CreatePresignedUploadURL(context.Background(), bucket, objectKey, time.Hour)
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()

	// Verify request shape.
	assert.Equal(t, http.MethodPost, captured.method, "must POST (not GET)")
	assert.Contains(t, captured.path, "/storage/v1/object/upload/sign/"+bucket+"/",
		"path must contain storage presign prefix")
	assert.Contains(t, captured.query, "expiresIn=3600",
		"query must contain expiresIn=3600 for 1h TTL")

	// Service-role headers.
	assert.Equal(t, key, captured.header.Get("apikey"), "apikey header must equal service-role key")
	assert.Equal(t, "Bearer "+key, captured.header.Get("Authorization"))
	assert.Equal(t, "application/json", captured.header.Get("Content-Type"))

	// Returned values.
	assert.Equal(t, server.URL+relativeURL, uploadURL, "uploadURL must be absolute (baseURL + relative)")
	assert.Equal(t, "abc", token, "token must match response token field")
}

// TestCreatePresignedUploadURL_ServerError verifies that a 500 from Supabase
// returns an error and does not panic.
func TestCreatePresignedUploadURL_ServerError(t *testing.T) {
	server, _, _ := newMockSupabase(t, http.StatusInternalServerError, `{"error":"internal"}`)
	c := New(server.URL, "key")

	uploadURL, token, err := c.CreatePresignedUploadURL(context.Background(), "chat-attachments", "chat/x.jpg", time.Hour)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "500", "error must include 500 status code")
	assert.Empty(t, uploadURL)
	assert.Empty(t, token)
}

// TestCreatePresignedUploadURL_InvalidJSON verifies that a 200 response with
// non-JSON body returns a JSON decode error.
func TestCreatePresignedUploadURL_InvalidJSON(t *testing.T) {
	server, _, _ := newMockSupabase(t, http.StatusOK, "not json")
	c := New(server.URL, "key")

	uploadURL, token, err := c.CreatePresignedUploadURL(context.Background(), "chat-attachments", "chat/x.jpg", time.Hour)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "decode", "error must mention decode failure")
	assert.Empty(t, uploadURL)
	assert.Empty(t, token)
}

// --- CreateConversationDM ----------------------------------------------------

// TestCreateConversationDM_Success verifies the request shape: POST to
// /rest/v1/rpc/provision_dm_conversation with correct headers and body keys,
// server returns 204 → nil error.
func TestCreateConversationDM_Success(t *testing.T) {
	server, captured, mu := newMockSupabase(t, http.StatusNoContent, "")
	const key = "service-role-key-XYZ"
	c := New(server.URL, key)

	payload := outbox.ConversationCreateDMPayload{
		ConversationID: uuid.New(),
		MatchID:        uuid.New(),
		UserAID:        uuid.New(),
		UserBID:        uuid.New(),
	}
	err := c.CreateConversationDM(context.Background(), payload)
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()

	assert.Equal(t, http.MethodPost, captured.method, "must POST")
	assert.Equal(t, "/rest/v1/rpc/provision_dm_conversation", captured.path,
		"path must be /rest/v1/rpc/provision_dm_conversation")

	assert.Equal(t, key, captured.header.Get("apikey"), "apikey header must equal service-role key")
	assert.Equal(t, "Bearer "+key, captured.header.Get("Authorization"))
	assert.Equal(t, "application/json", captured.header.Get("Content-Type"))

	var body map[string]any
	require.NoError(t, json.Unmarshal(captured.body, &body))
	assert.Equal(t, payload.ConversationID.String(), body["p_conv_id"])
	assert.Equal(t, payload.MatchID.String(), body["p_match_id"])
	assert.Equal(t, payload.UserAID.String(), body["p_user_a"])
	assert.Equal(t, payload.UserBID.String(), body["p_user_b"])
}

// TestCreateConversationDM_ServerError verifies that a 500 from Supabase
// returns an error.
func TestCreateConversationDM_ServerError(t *testing.T) {
	server, _, _ := newMockSupabase(t, http.StatusInternalServerError, "")
	c := New(server.URL, "key")

	err := c.CreateConversationDM(context.Background(), outbox.ConversationCreateDMPayload{
		ConversationID: uuid.New(),
		MatchID:        uuid.New(),
		UserAID:        uuid.New(),
		UserBID:        uuid.New(),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "500", "error must include 500 status code")
}

// TestCreateConversationDM_FKViolation4xx verifies invariant #4 (self-healing
// FK-ordering retry): when the provision RPC fails because a participant's
// chat_users mirror row isn't present yet, PostgREST surfaces the FK violation
// as a 4xx. The client MUST return an error so the outbox marks the row for
// retry — backoff re-attempts after the pending user.upsert drains. Swallowing
// this 4xx would silently drop the conversation. PostgREST reports an FK
// violation (SQLSTATE 23503) as HTTP 400.
func TestCreateConversationDM_FKViolation4xx(t *testing.T) {
	const fkErrBody = `{"code":"23503","message":"insert or update on table \"chat_participants\" violates foreign key constraint \"chat_participants_user_id_fkey\""}`
	server, _, _ := newMockSupabase(t, http.StatusBadRequest, fkErrBody)
	c := New(server.URL, "key")

	err := c.CreateConversationDM(context.Background(), outbox.ConversationCreateDMPayload{
		ConversationID: uuid.New(),
		MatchID:        uuid.New(),
		UserAID:        uuid.New(),
		UserBID:        uuid.New(),
	})
	require.Error(t, err, "FK violation 4xx must surface as an error (drives outbox retry)")
	assert.Contains(t, err.Error(), "400", "error must include the 400 status code")
}

// --- ArchiveConversation -----------------------------------------------------

// TestArchiveConversation_Success verifies the request shape: PATCH to
// /rest/v1/conversations?id=eq.<uuid> with deleted_at in body, returns 204 → nil.
func TestArchiveConversation_Success(t *testing.T) {
	server, captured, mu := newMockSupabase(t, http.StatusNoContent, "")
	const key = "service-role-key-XYZ"
	c := New(server.URL, key)

	convID := uuid.New()
	err := c.ArchiveConversation(context.Background(), convID)
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()

	assert.Equal(t, http.MethodPatch, captured.method, "must PATCH")
	assert.Equal(t, "/rest/v1/conversations", captured.path,
		"path must be /rest/v1/conversations")
	assert.Contains(t, captured.query, "id=eq."+convID.String(),
		"query must filter by conversation id; got %q", captured.query)

	assert.Equal(t, key, captured.header.Get("apikey"))
	assert.Equal(t, "Bearer "+key, captured.header.Get("Authorization"))
	assert.Equal(t, "application/json", captured.header.Get("Content-Type"))

	bodyStr := string(captured.body)
	assert.True(t, strings.Contains(bodyStr, "deleted_at"),
		"body must include deleted_at; got %q", bodyStr)
}

// TestArchiveConversation_ServerError verifies that a 500 from Supabase
// returns an error.
func TestArchiveConversation_ServerError(t *testing.T) {
	server, _, _ := newMockSupabase(t, http.StatusInternalServerError, "")
	c := New(server.URL, "key")

	err := c.ArchiveConversation(context.Background(), uuid.New())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "500", "error must include 500 status code")
}

// TestArchiveConversation_ZeroRowsIsSuccess verifies the idempotent-replay
// invariant (#3): a PATCH that matches zero rows (already-archived row, or a
// replayed archive event) still returns 204 from PostgREST with return=minimal,
// and the client treats it as success — replaying conversation.archive must not
// error. A 204 with no body is the no-op success case.
func TestArchiveConversation_ZeroRowsIsSuccess(t *testing.T) {
	server, _, _ := newMockSupabase(t, http.StatusNoContent, "")
	c := New(server.URL, "key")

	err := c.ArchiveConversation(context.Background(), uuid.New())
	assert.NoError(t, err, "204 zero-rows PATCH must be treated as idempotent success")
}

// --- CreateConversationCoachDM -----------------------------------------------

// TestCreateConversationCoachDM_Success verifies the request shape: POST to
// /rest/v1/rpc/provision_coach_dm_conversation with the required headers and
// correct JSON body keys, returns 204 → nil.
func TestCreateConversationCoachDM_Success(t *testing.T) {
	server, captured, mu := newMockSupabase(t, http.StatusNoContent, "")
	const key = "service-role-key-XYZ"
	c := New(server.URL, key)

	convID := uuid.New()
	bookingID := uuid.New()
	clientID := uuid.New()
	providerID := uuid.New()

	err := c.CreateConversationCoachDM(context.Background(), outbox.ConversationCreateCoachDMPayload{
		ConversationID: convID,
		BookingID:      bookingID,
		ClientID:       clientID,
		ProviderID:     providerID,
	})
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()

	assert.Equal(t, http.MethodPost, captured.method, "must POST")
	assert.Equal(t, "/rest/v1/rpc/provision_coach_dm_conversation", captured.path,
		"path must be /rest/v1/rpc/provision_coach_dm_conversation")

	assert.Equal(t, key, captured.header.Get("apikey"))
	assert.Equal(t, "Bearer "+key, captured.header.Get("Authorization"))
	assert.Equal(t, "application/json", captured.header.Get("Content-Type"))

	var body map[string]any
	require.NoError(t, json.Unmarshal(captured.body, &body))
	assert.Equal(t, convID.String(), body["p_conv_id"])
	assert.Equal(t, bookingID.String(), body["p_booking_id"])
	assert.Equal(t, clientID.String(), body["p_client"])
	assert.Equal(t, providerID.String(), body["p_provider"])
}

// TestCreateConversationCoachDM_ServerError verifies that a 500 from Supabase
// returns an error (drives outbox retry).
func TestCreateConversationCoachDM_ServerError(t *testing.T) {
	server, _, _ := newMockSupabase(t, http.StatusInternalServerError, "")
	c := New(server.URL, "key")

	err := c.CreateConversationCoachDM(context.Background(), outbox.ConversationCreateCoachDMPayload{
		ConversationID: uuid.New(),
		BookingID:      uuid.New(),
		ClientID:       uuid.New(),
		ProviderID:     uuid.New(),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "500", "error must include 500 status code")
}

// TestCreateConversationCoachDM_ClientError verifies that a 4xx (e.g. 422 from
// PostgREST on a bad argument) returns an error so the outbox retries.
func TestCreateConversationCoachDM_ClientError(t *testing.T) {
	server, _, _ := newMockSupabase(t, http.StatusUnprocessableEntity, `{"message":"bad uuid"}`)
	c := New(server.URL, "key")

	err := c.CreateConversationCoachDM(context.Background(), outbox.ConversationCreateCoachDMPayload{
		ConversationID: uuid.New(),
		BookingID:      uuid.New(),
		ClientID:       uuid.New(),
		ProviderID:     uuid.New(),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "422", "error must include 422 status code")
}
