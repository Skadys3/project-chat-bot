package maxapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testClient(t *testing.T, handler http.HandlerFunc, opts ...Option) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	base := []Option{WithBaseURL(server.URL), WithRetryDelay(time.Millisecond)}
	return NewWithOptions("test-token", append(base, opts...)...)
}

func TestSendMessageSuccess(t *testing.T) {
	var requests int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/messages", r.URL.Path)
		assert.Equal(t, "chat-42", r.URL.Query().Get("chat_id"))
		assert.Equal(t, "test-token", r.Header.Get("Authorization"))

		var payload map[string]any
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
		assert.Equal(t, "hello", payload["text"])

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message":{"body":{"mid":"mid-42"}}}`))
	})

	mid, err := client.SendMessage(context.Background(), "chat-42", map[string]any{"text": "hello"})
	require.NoError(t, err)
	assert.Equal(t, "mid-42", mid)
	assert.EqualValues(t, 1, atomic.LoadInt32(&requests))
}

func TestSendMessageRetriesAfter429(t *testing.T) {
	var requests int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&requests, 1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":"rate_limited"}`))
			return
		}
		_, _ = w.Write([]byte(`{"message":{"body":{"mid":"mid-after-retry"}}}`))
	})

	mid, err := client.SendMessage(context.Background(), "chat-1", map[string]any{"text": "hello"})
	require.NoError(t, err)
	assert.Equal(t, "mid-after-retry", mid)
	assert.EqualValues(t, 2, atomic.LoadInt32(&requests))
}

func TestSendMessageReturnsAPIErrorAfterRetries(t *testing.T) {
	var requests int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("temporary failure"))
	})

	_, err := client.SendMessage(context.Background(), "chat-1", map[string]any{"text": "hello"})
	require.Error(t, err)

	var apiErr *APIError
	require.True(t, errors.As(err, &apiErr))
	assert.Equal(t, http.StatusInternalServerError, apiErr.StatusCode)
	assert.Contains(t, apiErr.Body, "temporary failure")
	assert.EqualValues(t, maxAttempts, atomic.LoadInt32(&requests))
	assert.NotContains(t, err.Error(), "test-token")
}

func TestSendMessageDoesNotRetryClientErrors(t *testing.T) {
	var requests int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("bad request"))
	})

	_, err := client.SendMessage(context.Background(), "chat-1", map[string]any{"text": "hello"})
	require.Error(t, err)
	assert.EqualValues(t, 1, atomic.LoadInt32(&requests))
}

func TestSendMessageTimeout(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(2 * time.Second):
			_, _ = w.Write([]byte(`{"message":{"body":{"mid":"late"}}}`))
		}
	}, WithHTTPClient(&http.Client{Timeout: 25 * time.Millisecond}))

	started := time.Now()
	_, err := client.SendMessage(context.Background(), "chat-1", map[string]any{"text": "hello"})
	require.Error(t, err)
	assert.Less(t, time.Since(started), 2*time.Second)
}

func TestSendMessageHonorsCanceledContext(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"message":{"body":{"mid":"unused"}}}`))
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := client.SendMessage(ctx, "chat-1", map[string]any{"text": "hello"})
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestParseRetryAfter(t *testing.T) {
	tests := []struct {
		value string
		want  time.Duration
	}{
		{value: "", want: 0},
		{value: "5", want: 5 * time.Second},
		{value: "0", want: 0},
		{value: "not-a-date", want: 0},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.want, parseRetryAfter(tc.value), tc.value)
	}
}

func TestFileTypeFromMime(t *testing.T) {
	assert.Equal(t, "image", FileTypeFromMime("image/png"))
	assert.Equal(t, "video", FileTypeFromMime("video/mp4"))
	assert.Equal(t, "audio", FileTypeFromMime("audio/ogg"))
	assert.Equal(t, "file", FileTypeFromMime("application/pdf"))
	assert.Equal(t, "file", FileTypeFromMime(""))
}
