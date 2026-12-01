package maxapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestSendMessageDoesNotRetryServerError(t *testing.T) {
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
	assert.EqualValues(t, 1, atomic.LoadInt32(&requests),
		"POST /messages не повторяем на 5xx: возможен дубль сообщения")
	assert.NotContains(t, err.Error(), "test-token")
}

func TestDeleteMessageRetriesServerError(t *testing.T) {
	var requests int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodDelete, r.Method)
		if atomic.AddInt32(&requests, 1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})

	require.NoError(t, client.DeleteMessage(context.Background(), "mid-1"))
	assert.EqualValues(t, 2, atomic.LoadInt32(&requests), "DELETE идемпотентен и повторяется на 5xx")
}

func TestEditMessageRetriesServerError(t *testing.T) {
	var requests int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPut, r.Method)
		if atomic.AddInt32(&requests, 1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})

	require.NoError(t, client.EditMessage(context.Background(), "mid-1", map[string]any{"text": "edited"}))
	assert.EqualValues(t, 2, atomic.LoadInt32(&requests), "PUT идемпотентен и повторяется на 5xx")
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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestUploadRejectsUntrustedHost(t *testing.T) {
	var requests, foreign int32
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&requests, 1)
		if r.URL.Host != "platform-api2.max.ru" {
			atomic.AddInt32(&foreign, 1)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"url":"https://evil.example/upload"}`)),
			Request:    r,
		}, nil
	})

	client := NewWithOptions("test-token",
		WithBaseURL("https://platform-api2.max.ru"),
		WithRetryDelay(0),
		WithHTTPClient(&http.Client{Transport: transport}),
	)
	_, err := client.Upload(context.Background(), strings.NewReader("payload"), "file.txt", "text/plain")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "untrusted host")
	assert.Zero(t, atomic.LoadInt32(&foreign), "токен не должен уходить на чужой хост")
	assert.EqualValues(t, 1, atomic.LoadInt32(&requests), "запрос на отклонённый адрес не выполняется")
	assert.NotContains(t, err.Error(), "test-token")
}

func TestUploadAllowsSameHost(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/uploads":
			assert.Equal(t, "test-token", r.Header.Get("Authorization"))
			require.NoError(t, json.NewEncoder(w).Encode(map[string]string{
				"url": server.URL + "/upload-target",
			}))
		case "/upload-target":
			assert.Equal(t, "test-token", r.Header.Get("Authorization"))
			_, _ = w.Write([]byte(`{"token":"attachment-token"}`))
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)

	client := NewWithOptions("test-token", WithBaseURL(server.URL), WithRetryDelay(0))
	token, err := client.Upload(context.Background(), strings.NewReader("payload"), "file.txt", "text/plain")

	require.NoError(t, err)
	assert.Equal(t, "attachment-token", token)
}

func TestUploadURLAllowed(t *testing.T) {
	client := NewWithOptions("token", WithBaseURL("https://platform-api2.max.ru"))
	tests := []struct {
		name string
		url  string
		want bool
	}{
		{name: "same host", url: "https://platform-api2.max.ru/upload", want: true},
		{name: "same host http", url: "http://platform-api2.max.ru/upload", want: false},
		{name: "max.ru", url: "https://max.ru/upload", want: true},
		{name: "subdomain", url: "https://cdn.max.ru/upload", want: true},
		{name: "http subdomain", url: "http://cdn.max.ru/upload", want: false},
		{name: "suffix without dot", url: "https://evilmax.ru/upload", want: false},
		{name: "lookalike", url: "https://max.ru.evil.example/upload", want: false},
		{name: "userinfo in max.ru", url: "https://max.ru@evil.example/upload", want: false},
		{name: "foreign host", url: "https://evil.example/upload", want: false},
		{name: "relative url", url: "/upload", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, client.uploadURLAllowed(tc.url))
		})
	}
}

func TestUploadURLAllowedConfigurableHosts(t *testing.T) {
	tests := []struct {
		name  string
		hosts []string
		url   string
		want  bool
	}{
		{name: "default max.ru", url: "https://max.ru/upload", want: true},
		{name: "default subdomain", url: "https://cdn.max.ru/upload", want: true},
		{name: "default foreign", url: "https://cdn.example/upload", want: false},
		{name: "custom exact host", hosts: []string{"files.example"}, url: "https://files.example/upload", want: true},
		{name: "custom subdomain mask", hosts: []string{"*.example"}, url: "https://cdn.example/upload", want: true},
		{name: "mask does not cover apex", hosts: []string{"*.example"}, url: "https://example/upload", want: false},
		{name: "mask keeps max.ru disabled", hosts: []string{"*.example"}, url: "https://cdn.max.ru/upload", want: false},
		{name: "custom host rejects http", hosts: []string{"files.example"}, url: "http://files.example/upload", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			opts := []Option{WithBaseURL("https://platform-api2.max.ru")}
			if len(tc.hosts) > 0 {
				opts = append(opts, WithUploadAllowedHosts(tc.hosts...))
			}
			client := NewWithOptions("token", opts...)
			assert.Equal(t, tc.want, client.uploadURLAllowed(tc.url))
		})
	}
}

func TestUploadAuthAllowed(t *testing.T) {
	const base = "https://platform-api2.max.ru"
	tests := []struct {
		name   string
		hosts  []string
		target string
		want   bool
	}{
		{name: "same host", target: "https://platform-api2.max.ru/upload", want: true},
		{name: "same host http", target: "http://platform-api2.max.ru/upload", want: false},
		{name: "same host different port", target: "https://platform-api2.max.ru:8443/upload", want: false},
		{name: "max.ru host without opt-in", target: "https://cdn.max.ru/upload", want: false},
		{name: "userinfo", target: "https://max.ru@evil.example/upload", want: false},
		{name: "foreign host with opt-in", hosts: []string{"cdn.max.ru"}, target: "https://evil.example/upload", want: false},
		{name: "opt-in host", hosts: []string{"cdn.max.ru"}, target: "https://cdn.max.ru/upload", want: true},
		{name: "opt-in host over http", hosts: []string{"cdn.max.ru"}, target: "http://cdn.max.ru/upload", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := NewWithOptions("token", WithBaseURL(base), WithUploadAuthHosts(tc.hosts...))
			assert.Equal(t, tc.want, client.uploadAuthAllowed(tc.target))
		})
	}
}

// TestUploadSchemesFollowBaseURL фиксирует: http допустим только при
// http-base (httptest), иначе тот же хост по http отклоняется.
func TestUploadSchemesFollowBaseURL(t *testing.T) {
	httpBase := NewWithOptions("token", WithBaseURL("http://127.0.0.1:3000"))
	httpsBase := NewWithOptions("token", WithBaseURL("https://platform-api2.max.ru"))
	tests := []struct {
		name        string
		client      *Client
		target      string
		urlAllowed  bool
		authAllowed bool
	}{
		{name: "http base and http target", client: httpBase, target: "http://127.0.0.1:3000/upload", urlAllowed: true, authAllowed: true},
		{name: "http base and https target", client: httpBase, target: "https://127.0.0.1:3000/upload", urlAllowed: false, authAllowed: false},
		{name: "https base and http target", client: httpsBase, target: "http://platform-api2.max.ru/upload", urlAllowed: false, authAllowed: false},
		{name: "https base and https target", client: httpsBase, target: "https://platform-api2.max.ru/upload", urlAllowed: true, authAllowed: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.urlAllowed, tc.client.uploadURLAllowed(tc.target))
			assert.Equal(t, tc.authAllowed, tc.client.uploadAuthAllowed(tc.target))
		})
	}
}

func TestUploadRejectsHTTPDowngradeOnSameHost(t *testing.T) {
	var requests, downgraded int32
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&requests, 1)
		if r.URL.Scheme == "http" {
			atomic.AddInt32(&downgraded, 1)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"url":"http://platform-api2.max.ru/upload"}`)),
			Request:    r,
		}, nil
	})

	client := NewWithOptions("test-token",
		WithBaseURL("https://platform-api2.max.ru"),
		WithRetryDelay(0),
		WithHTTPClient(&http.Client{Transport: transport}),
	)
	_, err := client.Upload(context.Background(), strings.NewReader("payload"), "file.txt", "text/plain")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "untrusted host")
	assert.Zero(t, atomic.LoadInt32(&downgraded), "токен не должен уходить по http")
	assert.EqualValues(t, 1, atomic.LoadInt32(&requests), "запрос на http-адрес не выполняется")
}

// TestUploadOmitsTokenOnForeignPort проверяет (б): адрес загрузки может быть
// разрешён по хосту, но токен уходит только на точный host:port базового URL.
func TestUploadOmitsTokenOnForeignPort(t *testing.T) {
	var uploadAuth string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uploadAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"token":"attachment-token"}`))
	}))
	t.Cleanup(target.Close)

	base := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/uploads", r.URL.Path)
		require.NoError(t, json.NewEncoder(w).Encode(map[string]string{
			"url": target.URL + "/upload-target",
		}))
	}))
	t.Cleanup(base.Close)

	client := NewWithOptions("test-token", WithBaseURL(base.URL), WithRetryDelay(0))
	token, err := client.Upload(context.Background(), strings.NewReader("payload"), "file.txt", "text/plain")

	require.NoError(t, err)
	assert.Equal(t, "attachment-token", token)
	assert.Empty(t, uploadAuth, "на чужой host:port токен бота не отправляется")
}
