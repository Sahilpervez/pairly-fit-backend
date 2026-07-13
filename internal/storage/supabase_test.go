package storage

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type capturedStorageRequest struct {
	method string
	path   string
	query  string
	header http.Header
	body   []byte
}

func newMockStorageServer(
	t *testing.T,
	status int,
	respBody string,
) (*httptest.Server, *capturedStorageRequest, *sync.Mutex) {
	t.Helper()

	captured := &capturedStorageRequest{}
	mu := &sync.Mutex{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		mu.Lock()
		captured.method = r.Method
		captured.path = r.URL.Path
		captured.query = r.URL.RawQuery
		captured.header = r.Header.Clone()
		captured.body = body
		mu.Unlock()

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

func TestSupabaseStore_PresignedUpload_HappyPath(t *testing.T) {
	const serviceRoleKey = "service-role-key-XYZ"
	const objectKey = "profile-photos/018f5e6c-0001-7000-8000-000000000001/018f5e6c-0001-7000-8000-000000000099.jpg"
	relativeURL := "/object/upload/sign/" + objectKey + "?token=t"
	respBody := `{"url":"` + relativeURL + `","token":"t"}`

	server, captured, mu := newMockStorageServer(t, http.StatusOK, respBody)
	store := NewSupabaseStore(server.URL, serviceRoleKey)

	got, err := store.PresignedUpload(context.Background(), objectKey, "image/jpeg", time.Hour)
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()

	assert.Equal(t, http.MethodPost, captured.method)
	assert.Equal(t, "/storage/v1/object/upload/sign/"+objectKey, captured.path)
	assert.Equal(t, "expiresIn=3600", captured.query)
	assert.Equal(t, serviceRoleKey, captured.header.Get("apikey"))
	assert.Equal(t, "Bearer "+serviceRoleKey, captured.header.Get("Authorization"))
	assert.Equal(t, "application/json", captured.header.Get("Content-Type"))
	assert.JSONEq(t, `{}`, string(captured.body))

	assert.Equal(t, server.URL+"/storage/v1"+relativeURL, got.URL)
	assert.Equal(t, objectKey, got.Key)
	assert.Empty(t, got.Fields)
}

func TestSupabaseStore_PresignedUpload_Non200(t *testing.T) {
	server, _, _ := newMockStorageServer(t, http.StatusInternalServerError, `{"error":"internal"}`)
	store := NewSupabaseStore(server.URL, "key")

	got, err := store.PresignedUpload(context.Background(), "profile-photos/user/file.jpg", "image/jpeg", time.Hour)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "500")
	assert.Empty(t, got.URL)
	assert.Empty(t, got.Key)
}
