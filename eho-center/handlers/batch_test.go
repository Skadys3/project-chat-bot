//go:build cgo

package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"eho-center/auth"
	database "eho-center/database_module"
	"eho-center/internal/maxapi"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// authRequestCounter делает логин и токен сессии уникальными: тесты и
// подтесты используют одну и ту же базу.
var authRequestCounter int64

// newAuthorizedRequest создаёт запрос с действующей сессией, чтобы тесты
// проходили через auth.RequireAuth так же, как реальный API.
func newAuthorizedRequest(t *testing.T, method, target string, body []byte) *http.Request {
	t.Helper()

	suffix := atomic.AddInt64(&authRequestCounter, 1)
	username := fmt.Sprintf("batch-tester-%d", suffix)
	require.NoError(t, auth.CreateUser(username, "batch-password"))
	user, err := auth.UserByUsername(username)
	require.NoError(t, err)

	token := fmt.Sprintf("batch-session-token-%d", suffix)
	_, err = database.GetDB().Exec(
		`INSERT INTO sessions(token, user_id, expires_at) VALUES(?, ?, ?)`,
		token, user.ID, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	require.NoError(t, err)

	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
	return req
}

func configureTestMaxAPI(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	ConfigureRuntime(maxapi.NewWithOptions(
		"test-token",
		maxapi.WithBaseURL(server.URL),
		maxapi.WithRetryDelay(0),
	), 250)
	t.Cleanup(func() { ConfigureRuntime(nil, 0) })
}

func decodeBody(t *testing.T, rr *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &payload))
	return payload
}

func TestScheduleMessagesAcceptsRFC3339AndLegacyFormat(t *testing.T) {
	initHandlersDB(t)

	utc := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	rfcBody, err := json.Marshal(map[string]any{
		"text":         "hello",
		"chatid":       []string{"chat-a"},
		"scheduled_at": utc.Format(time.RFC3339),
	})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	auth.RequireAuth(ScheduleMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/schedule-message", rfcBody))
	require.Equal(t, http.StatusOK, rr.Code)

	payload := decodeBody(t, rr)
	assert.Equal(t, true, payload["success"])
	assert.Equal(t, utc.Format(time.RFC3339), payload["scheduled_at"], "RFC3339 должен сохраняться как есть в UTC")

	legacyLocal := time.Now().Add(3 * time.Hour).Truncate(time.Minute)
	legacyBody, err := json.Marshal(map[string]any{
		"text":         "hello",
		"chatid":       []string{"chat-a"},
		"scheduled_at": legacyLocal.Format("2006-01-02T15:04"),
	})
	require.NoError(t, err)

	rr = httptest.NewRecorder()
	auth.RequireAuth(ScheduleMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/schedule-message", legacyBody))
	require.Equal(t, http.StatusOK, rr.Code, "старый фронтенд шлёт время без пояса")

	payload = decodeBody(t, rr)
	assert.Equal(t, true, payload["success"])
	assert.Equal(t, legacyLocal.UTC().Format(time.RFC3339), payload["scheduled_at"],
		"локальное время без пояса трактуется как time.Local")
}

func TestScheduleMessagesRejectsInvalidTime(t *testing.T) {
	initHandlersDB(t)

	cases := []struct {
		name    string
		value   string
		message string
	}{
		{"past", time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), "прошло"},
		{"horizon", time.Now().Add(400 * 24 * time.Hour).UTC().Format(time.RFC3339), "365 дней"},
		{"broken", "not-a-date", "Неверный формат"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{
				"text":         "hello",
				"chatid":       []string{"chat-a"},
				"scheduled_at": tc.value,
			})
			require.NoError(t, err)

			rr := httptest.NewRecorder()
			auth.RequireAuth(ScheduleMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/schedule-message", body))
			require.Equal(t, http.StatusBadRequest, rr.Code)

			payload := decodeBody(t, rr)
			assert.Equal(t, false, payload["success"])
			assert.Contains(t, payload["error"], tc.message)
		})
	}
}

func TestDeleteMessagesTreatsNotFoundAsDeleted(t *testing.T) {
	initHandlersDB(t)
	configureTestMaxAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("message_id") == "mid-gone" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	unicID, err := database.AddNewMessagesInf([]string{"mid-gone", "mid-live"}, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	body, err := json.Marshal(map[string]any{"unic_id": unicID})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	auth.RequireAuth(DeleteMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/delete-messages", body))
	require.Equal(t, http.StatusOK, rr.Code)

	payload := decodeBody(t, rr)
	assert.Equal(t, true, payload["success"], "404 от MAX должен считаться успешным удалением")

	mids, err := database.GetMidFromAllMessages(unicID)
	require.NoError(t, err)
	assert.Empty(t, mids, "история должна быть очищена")
}

func TestDeleteMessagesProcessesAllMidsAfterClientCancel(t *testing.T) {
	initHandlersDB(t)

	var requests int32
	configureTestMaxAPI(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.WriteHeader(http.StatusOK)
	})

	unicID, err := database.AddNewMessagesInf([]string{"mid-1", "mid-2"}, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	body, err := json.Marshal(map[string]any{"unic_id": unicID})
	require.NoError(t, err)

	req := newAuthorizedRequest(t, http.MethodPost, "/api/delete-messages", body)
	// Имитируем обрыв соединения клиента: контекст уже отменён.
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	req = req.WithContext(ctx)

	rr := httptest.NewRecorder()
	auth.RequireAuth(DeleteMessages)(rr, req)
	require.Equal(t, http.StatusOK, rr.Code)

	payload := decodeBody(t, rr)
	assert.Equal(t, true, payload["success"])
	assert.EqualValues(t, 2, atomic.LoadInt32(&requests),
		"обрыв соединения клиента не должен прерывать начатую операцию")
}

func TestEditMessagesKeepsHistoryWhenMaxFails(t *testing.T) {
	initHandlersDB(t)
	configureTestMaxAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("message_id") == "mid-bad" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	unicID, err := database.AddNewMessagesInf([]string{"mid-ok", "mid-bad"}, "old text", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	body, err := json.Marshal(map[string]any{"text": "new text", "unic_id": unicID})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	auth.RequireAuth(EditMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/edit-messages", body))
	require.Equal(t, http.StatusOK, rr.Code)

	payload := decodeBody(t, rr)
	assert.Equal(t, false, payload["success"])
	assert.Contains(t, payload["error"], "не отредактированы")

	messages, _, err := database.GetMessagesPage(10, 0, "", "")
	require.NoError(t, err)
	require.Len(t, messages, 1)
	assert.Equal(t, "old text", messages[0].Text,
		"история не должна обновляться, если обработаны не все mid")
}
