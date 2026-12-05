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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"eho-center/auth"
	database "eho-center/database_module"
	"eho-center/internal/maxapi"
	"eho-center/internal/queue"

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
		auth.HashToken(token), user.ID, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	require.NoError(t, err)

	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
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

func TestScheduleMessagesAcceptsRFC3339AndRejectsLocalFormat(t *testing.T) {
	initHandlersDB(t)
	require.NoError(t, database.AddChat("chat-a", "Address", "Street", "1", "UK"))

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

	localBody, err := json.Marshal(map[string]any{
		"text":         "hello",
		"chatid":       []string{"chat-a"},
		"scheduled_at": time.Now().Add(3 * time.Hour).Truncate(time.Minute).Format("2006-01-02T15:04"),
	})
	require.NoError(t, err)

	rr = httptest.NewRecorder()
	auth.RequireAuth(ScheduleMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/schedule-message", localBody))
	require.Equal(t, http.StatusBadRequest, rr.Code, "время без пояса должно отклоняться")

	payload = decodeBody(t, rr)
	assert.Equal(t, false, payload["success"])
	assert.Contains(t, payload["error"], "Неверный формат")
}

func TestScheduleMessagesStoresHashUploadsInOrder(t *testing.T) {
	initHandlersDB(t)
	require.NoError(t, database.AddChat("chat-a", "Address", "Street", "1", "UK"))
	require.NoError(t, database.AddTempStorage("first.pdf", 11, "token-first", "file", "hash-first"))
	require.NoError(t, database.AddTempStorage("second.png", 22, "token-second", "image", "hash-second"))

	body, err := json.Marshal(map[string]any{
		"text": "hello", "chatid": []string{"chat-a"},
		"hashes":       []string{"hash-second", "hash-first", "hash-second"},
		"scheduled_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"names":        []string{"spoofed"}, "sizes": []int64{1}, "types": []string{"audio"},
	})
	require.NoError(t, err)
	rr := httptest.NewRecorder()
	auth.RequireAuth(ScheduleMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/schedule-message", body))
	require.Equal(t, http.StatusOK, rr.Code)

	var raw string
	require.NoError(t, database.GetDB().QueryRow(`SELECT payload FROM scheduled_messages`).Scan(&raw))
	var payload struct {
		Uploads []database.NewAttachment `json:"uploads"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &payload))
	require.Len(t, payload.Uploads, 2)
	assert.Equal(t, "token-second", payload.Uploads[0].Token)
	assert.Equal(t, "second.png", payload.Uploads[0].Name)
	assert.Equal(t, "image", payload.Uploads[0].Type)
	assert.Equal(t, "token-first", payload.Uploads[1].Token)
}

func TestGetSearchUsesOnlyGETAndQuery(t *testing.T) {
	initHandlersDB(t)
	require.NoError(t, database.AddChat("chat-1", "Address 1", "Street 1", "1", "UK-1"))
	require.NoError(t, database.AddChat("chat-2", "Address 2", "Street 2", "2", "UK-2"))

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/db/get_search?chatid=chat-1", nil)
	GetSearch(rr, req)
	require.Equal(t, http.StatusOK, rr.Code)

	payload := decodeBody(t, rr)
	chats, ok := payload["chats"].([]any)
	require.True(t, ok)
	require.Len(t, chats, 1)
	assert.Equal(t, "chat-1", chats[0].(map[string]any)["id"])
	assert.EqualValues(t, maxRecipients, payload["max_recipients"])
	assert.EqualValues(t, maxRPS, payload["max_rps"])

	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/db/get_search", strings.NewReader(`{"chatid":"chat-2"}`))
	GetSearch(rr, req)
	assert.Equal(t, http.StatusMethodNotAllowed, rr.Code, "POST-фильтры больше не поддерживаются")
	assert.Equal(t, http.MethodGet, rr.Header().Get("Allow"))
}

func TestCheckUploadsSeparatesExpiredOrMissingHashes(t *testing.T) {
	initHandlersDB(t)
	require.NoError(t, database.AddTempStorage("valid.pdf", 4, "token", "file", "valid-hash"))
	rr := httptest.NewRecorder()
	CheckUploads(rr, httptest.NewRequest(http.MethodPost, "/api/uploads/check", strings.NewReader(`{"hashes":["valid-hash","missing-hash"]}`)))
	require.Equal(t, http.StatusOK, rr.Code)
	var body struct {
		Success bool     `json:"success"`
		Valid   []string `json:"valid_hashes"`
		Missing []string `json:"missing_hashes"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
	assert.True(t, body.Success)
	assert.Equal(t, []string{"valid-hash"}, body.Valid)
	assert.Equal(t, []string{"missing-hash"}, body.Missing)
}

func TestScheduleMessagesRejectsInvalidTime(t *testing.T) {
	initHandlersDB(t)

	cases := []struct {
		name    string
		value   string
		message string
	}{
		{"past", time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), "прошло"},
		{"horizon", time.Now().Add(7 * 24 * time.Hour).UTC().Format(time.RFC3339), "6 дней"},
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
	configureTestMessageOperations(t)

	unicID, err := database.AddNewMessagesInf([]string{"mid-gone", "mid-live"}, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	body, err := json.Marshal(map[string]any{"unic_id": unicID})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	auth.RequireAuth(DeleteMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/delete-messages", body))
	require.Equal(t, http.StatusAccepted, rr.Code)

	id := int64(decodeBody(t, rr)["id"].(float64))
	waitForOperationStatus(t, id, "completed")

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
	configureTestMessageOperations(t)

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
	require.Equal(t, http.StatusAccepted, rr.Code)

	id := int64(decodeBody(t, rr)["id"].(float64))
	waitForOperationStatus(t, id, "completed")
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
	configureTestMessageOperations(t)

	unicID, err := database.AddNewMessagesInf([]string{"mid-ok", "mid-bad"}, "old text", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	body, err := json.Marshal(map[string]any{"text": "new text", "unic_id": unicID})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	auth.RequireAuth(EditMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/edit-messages", body))
	require.Equal(t, http.StatusAccepted, rr.Code)

	id := int64(decodeBody(t, rr)["id"].(float64))
	waitForOperationStatus(t, id, "partial")

	messages, _, err := database.GetMessagesPage(10, 0, "", "")
	require.NoError(t, err)
	require.Len(t, messages, 1)
	assert.Equal(t, "old text", messages[0].Text,
		"история не должна обновляться, если обработаны не все mid")
}

func TestMessageOperationHidesMAXResponseBody(t *testing.T) {
	initHandlersDB(t)
	configureTestMaxAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":"bad_request","message":"secret max detail"}`))
	})
	configureTestMessageOperations(t)

	unicID, err := database.AddNewMessagesInf([]string{"mid-secret"}, "old", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	body, err := json.Marshal(map[string]any{"text": "new", "unic_id": unicID})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	auth.RequireAuth(EditMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/edit-messages", body))
	require.Equal(t, http.StatusAccepted, rr.Code)

	id := int64(decodeBody(t, rr)["id"].(float64))
	waitForOperationStatus(t, id, "failed")

	_, targets, err := database.GetMessageOperationInternal(id)
	require.NoError(t, err)
	require.Len(t, targets, 1)
	assert.Equal(t, "Ошибка MAX API (код 400)", targets[0].Error)
	assert.NotContains(t, rr.Body.String(), "secret max detail")
}

func configureTestQueue(t *testing.T) {
	t.Helper()
	// Контекст уже отменён: Create сохранит рассылку, но воркеры не начнут
	// отправку и не полезут в сеть.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	manager := queue.New(ctx, maxapi.NewWithOptions("test-token"), 1)
	ConfigureQueue(manager)
	t.Cleanup(func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		_ = manager.Shutdown(shutdownCtx)
		ConfigureQueue(nil)
	})
}

func TestNormalizeRecipients(t *testing.T) {
	recipients, err := normalizeRecipients([]string{" chat-a ", "chat-b", "chat-a", "", "   "})
	require.NoError(t, err)
	assert.Equal(t, []string{"chat-a", "chat-b"}, recipients)

	_, err = normalizeRecipients([]string{"bad id"})
	require.Error(t, err)

	tooMany := make([]string, maxRecipients+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("chat-%d", i)
	}
	_, err = normalizeRecipients(tooMany)
	require.ErrorContains(t, err, "5000")
}

func TestSendMessagesRejectsUnknownChatIDs(t *testing.T) {
	initHandlersDB(t)

	body, err := json.Marshal(map[string]any{
		"text":   "hello",
		"chatid": []string{"chat-a", "chat-b"},
	})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	auth.RequireAuth(SendMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/send-message", body))
	require.Equal(t, http.StatusBadRequest, rr.Code)

	payload := decodeBody(t, rr)
	assert.Equal(t, false, payload["success"])
	assert.Equal(t, "Неизвестные chatID", payload["error"])
	assert.ElementsMatch(t, []any{"chat-a", "chat-b"}, payload["unknown_chatids"])
}

func TestSendMessagesRejectsTooManyRecipients(t *testing.T) {
	initHandlersDB(t)

	chatIDs := make([]string, maxRecipients+1)
	for i := range chatIDs {
		chatIDs[i] = fmt.Sprintf("chat-%d", i)
	}
	body, err := json.Marshal(map[string]any{"text": "hello", "chatid": chatIDs})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	auth.RequireAuth(SendMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/send-message", body))
	require.Equal(t, http.StatusBadRequest, rr.Code)

	payload := decodeBody(t, rr)
	assert.Equal(t, false, payload["success"])
	assert.Contains(t, payload["error"], "5000")
}

func TestSendMessagesRejectsTooLongText(t *testing.T) {
	initHandlersDB(t)

	body, err := json.Marshal(map[string]any{
		"text":   strings.Repeat("я", maxMessageTextRunes+1),
		"chatid": []string{"chat-a"},
	})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	auth.RequireAuth(SendMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/send-message", body))
	require.Equal(t, http.StatusBadRequest, rr.Code)

	payload := decodeBody(t, rr)
	assert.Equal(t, false, payload["success"])
	assert.Contains(t, payload["error"], "4000")
}

func TestSendMessagesCountsTextInRunesNotBytes(t *testing.T) {
	initHandlersDB(t)
	require.NoError(t, database.AddChat("chat-a", "Address", "Street", "1", "UK"))
	configureTestQueue(t)

	// 4000 кириллических символов — это 8000 байт UTF-8, но ровно 4000 рун.
	body, err := json.Marshal(map[string]any{
		"text":   strings.Repeat("я", maxMessageTextRunes),
		"chatid": []string{"chat-a"},
	})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	auth.RequireAuth(SendMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/send-message", body))
	require.Equal(t, http.StatusOK, rr.Code)

	payload := decodeBody(t, rr)
	assert.Equal(t, true, payload["success"], "лимит должен считаться в рунах, а не в байтах")
}

func TestConfigureLimitsChangesPackageLimits(t *testing.T) {
	originalRecipients, originalRunes, originalRPS := maxRecipients, maxMessageTextRunes, maxRPS
	t.Cleanup(func() {
		maxRecipients, maxMessageTextRunes, maxRPS = originalRecipients, originalRunes, originalRPS
	})

	ConfigureLimits(7, 11, 12.5)
	assert.Equal(t, 7, maxRecipients)
	assert.Equal(t, 11, maxMessageTextRunes)
	assert.Equal(t, 12.5, maxRPS)

	// Некорректные значения не должны отключать проверки.
	ConfigureLimits(0, -1, 0)
	assert.Equal(t, 7, maxRecipients)
	assert.Equal(t, 11, maxMessageTextRunes)
	assert.Equal(t, 12.5, maxRPS)
}

func TestSendMessagesSuccess(t *testing.T) {
	initHandlersDB(t)
	require.NoError(t, database.AddChat("chat-a", "Address", "Street", "1", "UK"))
	configureTestQueue(t)

	body, err := json.Marshal(map[string]any{"text": "hello", "chatid": []string{"chat-a"}})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	auth.RequireAuth(SendMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/send-message", body))
	require.Equal(t, http.StatusOK, rr.Code)

	payload := decodeBody(t, rr)
	assert.Equal(t, true, payload["success"])
	assert.EqualValues(t, 1, payload["count"])
	assert.NotZero(t, payload["id"])

	var broadcasts int
	require.NoError(t, database.GetDB().QueryRow(`SELECT COUNT(*) FROM broadcasts`).Scan(&broadcasts))
	assert.Equal(t, 1, broadcasts)
}

func TestSendMessagesResolvesDeduplicatedHashesInOrder(t *testing.T) {
	initHandlersDB(t)
	require.NoError(t, database.AddChat("chat-a", "Address", "Street", "1", "UK"))
	require.NoError(t, database.AddTempStorage("first.pdf", 11, "token-first", "file", "hash-first"))
	require.NoError(t, database.AddTempStorage("second.png", 22, "token-second", "image", "hash-second"))
	configureTestQueue(t)

	body, err := json.Marshal(map[string]any{
		"text": "hello", "chatid": []string{"chat-a"},
		"hashes": []string{"hash-second", "hash-first", "hash-second"},
		"names":  []string{"spoofed"}, "types": []string{"audio"},
	})
	require.NoError(t, err)
	rr := httptest.NewRecorder()
	auth.RequireAuth(SendMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/send-message", body))
	require.Equal(t, http.StatusOK, rr.Code)

	var raw string
	require.NoError(t, database.GetDB().QueryRow(`SELECT payload FROM broadcasts`).Scan(&raw))
	var message queue.Message
	require.NoError(t, json.Unmarshal([]byte(raw), &message))
	require.Len(t, message.Attachments, 2)
	assert.Equal(t, []string{"token-second", "token-first"}, []string{message.Attachments[0].Token, message.Attachments[1].Token})
	assert.Equal(t, []string{"image", "file"}, message.Types)
	assert.Equal(t, []string{"second.png", "first.pdf"}, message.Names)
}

func TestSendMessagesDeduplicatesRecipients(t *testing.T) {
	initHandlersDB(t)
	require.NoError(t, database.AddChat("chat-a", "Address", "Street", "1", "UK"))
	configureTestQueue(t)

	body, err := json.Marshal(map[string]any{
		"text":   "hello",
		"chatid": []string{"chat-a", " chat-a ", "chat-a"},
	})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	auth.RequireAuth(SendMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/send-message", body))
	require.Equal(t, http.StatusOK, rr.Code)

	payload := decodeBody(t, rr)
	assert.Equal(t, true, payload["success"])
	assert.EqualValues(t, 1, payload["count"], "дубли chatid должны схлопываться")
}

func TestEditMessagesSuccessUpdatesHistory(t *testing.T) {
	initHandlersDB(t)
	configureTestMaxAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	configureTestMessageOperations(t)

	unicID, err := database.AddNewMessagesInf([]string{"mid-a", "mid-b"}, "old", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	body, err := json.Marshal(map[string]any{"text": "new", "unic_id": unicID})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	auth.RequireAuth(EditMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/edit-messages", body))
	require.Equal(t, http.StatusAccepted, rr.Code)

	id := int64(decodeBody(t, rr)["id"].(float64))
	waitForOperationStatus(t, id, "completed")

	messages, _, err := database.GetMessagesPage(10, 0, "", "")
	require.NoError(t, err)
	require.Len(t, messages, 1)
	assert.Equal(t, "new", messages[0].Text, "история должна обновиться после успешного редактирования")
}

func TestEditMessagesResolvesNewAttachmentsByHash(t *testing.T) {
	initHandlersDB(t)

	var received map[string]any
	configureTestMaxAPI(t, func(w http.ResponseWriter, r *http.Request) {
		received = map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&received)
		w.WriteHeader(http.StatusOK)
	})
	configureTestMessageOperations(t)

	require.NoError(t, database.AddTempStorage("new.pdf", 12, "hash-token", "file", "hash-1"))
	unicID, err := database.AddNewMessagesInf([]string{"mid-hash"}, "old", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	body, err := json.Marshal(map[string]any{
		"text": "new", "unic_id": unicID, "hashes": []string{"hash-1"},
	})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	auth.RequireAuth(EditMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/edit-messages", body))
	require.Equal(t, http.StatusAccepted, rr.Code)

	id := int64(decodeBody(t, rr)["id"].(float64))
	waitForOperationStatus(t, id, "completed")

	require.NotNil(t, received)
	rawAttachments, ok := received["attachments"].([]any)
	require.True(t, ok)
	require.Len(t, rawAttachments, 1)
	attachment, ok := rawAttachments[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "file", attachment["type"], "тип должен браться из temp_storage, а не из запроса")
	payload, ok := attachment["payload"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "hash-token", payload["token"])

	messages, _, err := database.GetMessagesPage(10, 0, "", "")
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Len(t, messages[0].Attachments, 1)
	assert.Equal(t, "new.pdf", messages[0].Attachments[0].Name)
	assert.Equal(t, "hash-token", messages[0].Attachments[0].Token)
}

func TestEditMessagesKeepsSelectedAttachmentByRowID(t *testing.T) {
	initHandlersDB(t)
	var received map[string]any
	configureTestMaxAPI(t, func(w http.ResponseWriter, r *http.Request) {
		received = map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&received)
		w.WriteHeader(http.StatusOK)
	})
	configureTestMessageOperations(t)
	require.NoError(t, database.AddTempStorage("old.pdf", 8, "old-token", "file", "old-hash"))
	unicID, err := database.AddNewMessagesInf(
		[]string{"mid-keep"}, "old", []string{"old.pdf"}, []int64{8}, []string{"old-token"}, []string{"file"}, 1,
	)
	require.NoError(t, err)
	messages, _, err := database.GetMessagesPage(1, 0, "", "")
	require.NoError(t, err)
	require.Len(t, messages[0].Attachments, 1)
	keepID := messages[0].Attachments[0].ID
	require.NoError(t, database.AddTempStorage("new.png", 9, "new-token", "image", "new-hash"))

	body, err := json.Marshal(map[string]any{
		"text": "edited", "unic_id": unicID,
		"keep_attachment_ids": []int64{keepID}, "hashes": []string{"new-hash"},
		"names": []string{"spoofed"}, "sizes": []int64{1}, "types": []string{"audio"}, "file_unic_id": []int64{0},
	})
	require.NoError(t, err)
	rr := httptest.NewRecorder()
	auth.RequireAuth(EditMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/edit-message", body))
	require.Equal(t, http.StatusAccepted, rr.Code)

	id := int64(decodeBody(t, rr)["id"].(float64))
	waitForOperationStatus(t, id, "completed")

	rawAttachments, ok := received["attachments"].([]any)
	require.True(t, ok)
	require.Len(t, rawAttachments, 2)
	assert.Equal(t, "old-token", rawAttachments[0].(map[string]any)["payload"].(map[string]any)["token"])
	assert.Equal(t, "new-token", rawAttachments[1].(map[string]any)["payload"].(map[string]any)["token"])

	messages, _, err = database.GetMessagesPage(1, 0, "", "")
	require.NoError(t, err)
	require.Len(t, messages[0].Attachments, 2)
	assert.Equal(t, keepID, messages[0].Attachments[0].ID)
	assert.Equal(t, "new-token", messages[0].Attachments[1].Token)
}

func configureTestMessageOperations(t *testing.T) *queue.OperationManager {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	manager := queue.NewOperationManager(ctx, maxAPI, 2)
	ConfigureMessageOperations(manager)
	manager.Start()
	t.Cleanup(func() {
		shutdownCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = manager.Shutdown(shutdownCtx)
		cancel()
		ConfigureMessageOperations(nil)
	})
	return manager
}

func waitForOperationStatus(t *testing.T, id int64, status string) *database.MessageOperation {
	t.Helper()
	var operation *database.MessageOperation
	require.Eventually(t, func() bool {
		op, _, err := database.GetMessageOperationInternal(id)
		if err != nil {
			return false
		}
		operation = op
		return op.Status == status
	}, 10*time.Second, 20*time.Millisecond, "операция %d не достигла статуса %q", id, status)
	return operation
}

func TestQueuedEditUpdatesHistoryAfterAllMAXMessages(t *testing.T) {
	initHandlersDB(t)
	received := make(chan map[string]any, 1)
	configureTestMaxAPI(t, func(w http.ResponseWriter, r *http.Request) {
		body := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		received <- body
		w.WriteHeader(http.StatusOK)
	})
	unicID, err := database.AddNewMessagesInf([]string{"queued-edit-mid"}, "before", []string{"kept.pdf"}, []int64{4}, []string{"kept-token"}, []string{"file"}, 1)
	require.NoError(t, err)
	messages, _, err := database.GetMessagesPage(1, 0, "", "")
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.NoError(t, database.AddTempStorage("new.png", 7, "new-token", "image", "queued-edit-hash"))
	configureTestMessageOperations(t)
	body := mustJSON(t, map[string]any{"unic_id": unicID, "text": "after", "keep_attachment_ids": []int64{messages[0].Attachments[0].ID}, "hashes": []string{"queued-edit-hash"}})
	rr := httptest.NewRecorder()
	req := newAuthorizedRequest(t, http.MethodPost, "/api/edit-message", body)
	auth.RequireAuth(EditMessages)(rr, req)
	require.Equal(t, http.StatusAccepted, rr.Code)
	id := int64(decodeBody(t, rr)["id"].(float64))
	var userID int64
	require.NoError(t, database.GetDB().QueryRow(`SELECT user_id FROM message_ops WHERE id=?`, id).Scan(&userID))
	require.Eventually(t, func() bool {
		op, _, e := database.GetMessageOperation(id, userID)
		return e == nil && op.Status == "completed"
	}, 5*time.Second, 20*time.Millisecond)
	updated, _, err := database.GetMessagesPage(1, 0, "", "")
	require.NoError(t, err)
	require.Len(t, updated, 1)
	assert.Equal(t, "after", updated[0].Text)
	require.Len(t, updated[0].Attachments, 2)
	assert.Equal(t, "kept-token", updated[0].Attachments[0].Token)
	assert.Equal(t, "new-token", updated[0].Attachments[1].Token)
	remoteBody := <-received
	remoteAttachments, ok := remoteBody["attachments"].([]any)
	require.True(t, ok)
	require.Len(t, remoteAttachments, 2)
}

func TestMessageOperationAPI404AndAsyncDelete(t *testing.T) {
	initHandlersDB(t)
	var requests int32
	configureTestMaxAPI(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.WriteHeader(http.StatusOK)
	})
	configureTestMessageOperations(t)
	missing := httptest.NewRecorder()
	auth.RequireAuth(DeleteMessages)(missing, newAuthorizedRequest(t, http.MethodPost, "/api/delete-message", []byte(`{"unic_id":99999}`)))
	require.Equal(t, http.StatusNotFound, missing.Code)
	missingEdit := httptest.NewRecorder()
	auth.RequireAuth(EditMessages)(missingEdit, newAuthorizedRequest(t, http.MethodPost, "/api/edit-message", []byte(`{"unic_id":99999,"text":"missing"}`)))
	require.Equal(t, http.StatusNotFound, missingEdit.Code)
	unicID, err := database.AddNewMessagesInf([]string{"op-mid"}, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)
	req := newAuthorizedRequest(t, http.MethodPost, "/api/delete-message", mustJSON(t, map[string]any{"unic_id": unicID}))
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	auth.RequireAuth(DeleteMessages)(rr, req)
	require.Equal(t, http.StatusAccepted, rr.Code, "disconnecting request must not cancel the persisted operation")
	id := int64(decodeBody(t, rr)["id"].(float64))
	var operationID int64
	require.NoError(t, database.GetDB().QueryRow(`SELECT id FROM message_ops WHERE unic_id=?`, unicID).Scan(&operationID))
	require.Equal(t, id, operationID)
	var userID int64
	require.NoError(t, database.GetDB().QueryRow(`SELECT user_id FROM message_ops WHERE id=?`, id).Scan(&userID))
	require.Eventually(t, func() bool {
		op, _, e := database.GetMessageOperation(id, userID)
		return e == nil && op.Status == "completed"
	}, 5*time.Second, 20*time.Millisecond)
	status := httptest.NewRecorder()
	statusReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/message-operation?id=%d", id), nil)
	statusReq.AddCookie(req.Cookies()[0])
	auth.RequireAuth(GetMessageOperationStatus)(status, statusReq)
	require.Equal(t, http.StatusOK, status.Code)
	assert.Equal(t, "completed", decodeBody(t, status)["operation"].(map[string]any)["status"])
	assert.EqualValues(t, 1, atomic.LoadInt32(&requests))
	_, targets, err := database.GetMessageOperation(id, userID)
	require.NoError(t, err)
	assert.Equal(t, "sent", targets[0].Status)
}

func TestMessageOperationPartialDeleteCanRetry(t *testing.T) {
	initHandlersDB(t)
	var fail atomic.Bool
	fail.Store(true)
	configureTestMaxAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("message_id") == "mid-fail" && fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	manager := configureTestMessageOperations(t)
	unicID, err := database.AddNewMessagesInf([]string{"mid-ok", "mid-fail"}, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)
	userReq := newAuthorizedRequest(t, http.MethodPost, "/api/delete-message", mustJSON(t, map[string]any{"unic_id": unicID}))
	rr := httptest.NewRecorder()
	auth.RequireAuth(DeleteMessages)(rr, userReq)
	require.Equal(t, http.StatusAccepted, rr.Code)
	id := int64(decodeBody(t, rr)["id"].(float64))
	var userID int64
	require.NoError(t, database.GetDB().QueryRow(`SELECT user_id FROM message_ops WHERE id=?`, id).Scan(&userID))
	require.Eventually(t, func() bool {
		op, _, e := database.GetMessageOperation(id, userID)
		return e == nil && op.Status == "partial"
	}, 5*time.Second, 20*time.Millisecond)
	mids, err := database.GetMidFromAllMessages(unicID)
	require.NoError(t, err)
	assert.Equal(t, []string{"mid-fail"}, mids)
	fail.Store(false)
	retried, err := manager.Retry(id, userID)
	require.NoError(t, err)
	assert.Equal(t, 1, retried)
	require.Eventually(t, func() bool {
		op, _, e := database.GetMessageOperation(id, userID)
		return e == nil && op.Status == "completed"
	}, 5*time.Second, 20*time.Millisecond)
	mids, err = database.GetMidFromAllMessages(unicID)
	require.NoError(t, err)
	assert.Empty(t, mids)
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return data
}

func TestEditMessagesRejectsEmptyTextWithoutAttachments(t *testing.T) {
	initHandlersDB(t)
	configureTestMaxAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	configureTestMessageOperations(t)

	unicID, err := database.AddNewMessagesInf([]string{"mid-empty"}, "old", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	body := mustJSON(t, map[string]any{"unic_id": unicID, "text": "   "})
	rr := httptest.NewRecorder()
	auth.RequireAuth(EditMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/edit-message", body))
	require.Equal(t, http.StatusBadRequest, rr.Code)
	payload := decodeBody(t, rr)
	assert.Equal(t, false, payload["success"])
	assert.Contains(t, payload["error"], "Введите текст")

	var count int
	require.NoError(t, database.GetDB().QueryRow(`SELECT COUNT(*) FROM message_ops`).Scan(&count))
	assert.Zero(t, count, "некорректный запрос не должен попадать в очередь")
}

func TestEditMessagesRejectsTooLongText(t *testing.T) {
	initHandlersDB(t)
	configureTestMaxAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	configureTestMessageOperations(t)

	unicID, err := database.AddNewMessagesInf([]string{"mid-long"}, "old", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	body := mustJSON(t, map[string]any{
		"unic_id": unicID,
		"text":    strings.Repeat("я", maxMessageTextRunes+1),
	})
	rr := httptest.NewRecorder()
	auth.RequireAuth(EditMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/edit-message", body))
	require.Equal(t, http.StatusBadRequest, rr.Code)
	payload := decodeBody(t, rr)
	assert.Equal(t, false, payload["success"])
	assert.Contains(t, payload["error"], "4000")

	var count int
	require.NoError(t, database.GetDB().QueryRow(`SELECT COUNT(*) FROM message_ops`).Scan(&count))
	assert.Zero(t, count, "слишком длинный текст не должен попадать в очередь")
}

func TestEditMessagesAllowsEmptyTextWithAttachment(t *testing.T) {
	initHandlersDB(t)
	configureTestMaxAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	configureTestMessageOperations(t)

	require.NoError(t, database.AddTempStorage("old.pdf", 5, "old-token", "file", "old-hash"))
	unicID, err := database.AddNewMessagesInf(
		[]string{"mid-attach"}, "old", []string{"old.pdf"}, []int64{5}, []string{"old-token"}, []string{"file"}, 1,
	)
	require.NoError(t, err)
	messages, _, err := database.GetMessagesPage(1, 0, "", "")
	require.NoError(t, err)
	require.Len(t, messages[0].Attachments, 1)
	keepID := messages[0].Attachments[0].ID
	require.NoError(t, database.AddTempStorage("new.png", 6, "new-token", "image", "new-hash"))

	body := mustJSON(t, map[string]any{
		"unic_id": unicID, "text": "",
		"keep_attachment_ids": []int64{keepID}, "hashes": []string{"new-hash"},
	})
	rr := httptest.NewRecorder()
	auth.RequireAuth(EditMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/edit-message", body))
	require.Equal(t, http.StatusAccepted, rr.Code, "вложения без текста должны приниматься")

	id := int64(decodeBody(t, rr)["id"].(float64))
	waitForOperationStatus(t, id, "completed")

	messages, _, err = database.GetMessagesPage(1, 0, "", "")
	require.NoError(t, err)
	require.Len(t, messages[0].Attachments, 2)
	assert.Equal(t, "old-token", messages[0].Attachments[0].Token)
	assert.Equal(t, "new-token", messages[0].Attachments[1].Token)
}

func TestEditMessagesRejectsUnknownHash(t *testing.T) {
	initHandlersDB(t)
	configureTestMaxAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	configureTestMessageOperations(t)

	unicID, err := database.AddNewMessagesInf([]string{"mid-missing"}, "old", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	body, err := json.Marshal(map[string]any{
		"text": "new", "unic_id": unicID, "hashes": []string{"missing"},
	})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	auth.RequireAuth(EditMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/edit-messages", body))
	require.Equal(t, http.StatusBadRequest, rr.Code)
	assert.Equal(t, false, decodeBody(t, rr)["success"])
}

func TestDeleteMessagesPartialFailureReportsError(t *testing.T) {
	initHandlersDB(t)
	configureTestMaxAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("message_id") == "mid-fail" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	configureTestMessageOperations(t)

	unicID, err := database.AddNewMessagesInf([]string{"mid-ok", "mid-fail"}, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	body, err := json.Marshal(map[string]any{"unic_id": unicID})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	auth.RequireAuth(DeleteMessages)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/delete-messages", body))
	require.Equal(t, http.StatusAccepted, rr.Code)

	id := int64(decodeBody(t, rr)["id"].(float64))
	waitForOperationStatus(t, id, "partial")

	// Успешно удалённый mid убирается из истории, проблемный остаётся.
	mids, err := database.GetMidFromAllMessages(unicID)
	require.NoError(t, err)
	assert.Equal(t, []string{"mid-fail"}, mids)
}

func TestMessageOperationsNotConfiguredReturns503(t *testing.T) {
	initHandlersDB(t)
	ConfigureMessageOperations(nil)

	tests := map[string]http.HandlerFunc{
		"edit":   EditMessages,
		"delete": DeleteMessages,
	}
	for name, handler := range tests {
		t.Run(name, func(t *testing.T) {
			body := mustJSON(t, map[string]any{"unic_id": 1, "text": "text"})
			rr := httptest.NewRecorder()
			auth.RequireAuth(handler)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/message", body))
			require.Equal(t, http.StatusServiceUnavailable, rr.Code)
			payload := decodeBody(t, rr)
			assert.Equal(t, false, payload["success"])
			assert.Equal(t, "Очередь операций не настроена", payload["error"])
		})
	}
}

func TestMessageOperationRejectsConcurrentRequest(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		body    map[string]any
	}{
		{name: "edit", handler: EditMessages, body: map[string]any{"text": "first"}},
		{name: "delete", handler: DeleteMessages, body: map[string]any{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			initHandlersDB(t)
			release := make(chan struct{})
			configureTestMaxAPI(t, func(w http.ResponseWriter, r *http.Request) {
				<-release
				w.WriteHeader(http.StatusOK)
			})
			configureTestMessageOperations(t)
			defer close(release)

			unicID, err := database.AddNewMessagesInf([]string{"busy-mid"}, "text", nil, nil, nil, nil, 0)
			require.NoError(t, err)
			tc.body["unic_id"] = unicID

			first := httptest.NewRecorder()
			auth.RequireAuth(tc.handler)(first, newAuthorizedRequest(t, http.MethodPost, "/api/message", mustJSON(t, tc.body)))
			require.Equal(t, http.StatusAccepted, first.Code)

			second := httptest.NewRecorder()
			auth.RequireAuth(tc.handler)(second, newAuthorizedRequest(t, http.MethodPost, "/api/message", mustJSON(t, tc.body)))
			require.Equal(t, http.StatusConflict, second.Code)
			payload := decodeBody(t, second)
			assert.Equal(t, false, payload["success"])
			assert.Equal(t, "По этой записи уже выполняется операция", payload["error"])
		})
	}
}

func TestCancelMessageOperationAPI(t *testing.T) {
	initHandlersDB(t)
	started := make(chan struct{}, 1)
	configureTestMaxAPI(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	})
	configureTestMessageOperations(t)

	unicID, err := database.AddNewMessagesInf([]string{"mid-cancel"}, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	createReq := newAuthorizedRequest(t, http.MethodPost, "/api/delete-message", mustJSON(t, map[string]any{"unic_id": unicID}))
	rr := httptest.NewRecorder()
	auth.RequireAuth(DeleteMessages)(rr, createReq)
	require.Equal(t, http.StatusAccepted, rr.Code)
	id := int64(decodeBody(t, rr)["id"].(float64))

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("запрос к MAX API не начался")
	}

	cancelReq := httptest.NewRequest(http.MethodPost, "/api/message-operation/cancel", bytes.NewReader(mustJSON(t, map[string]any{"id": id})))
	cancelReq.AddCookie(createReq.Cookies()[0])
	cancel := httptest.NewRecorder()
	auth.RequireAuth(CancelMessageOperation)(cancel, cancelReq)
	require.Equal(t, http.StatusOK, cancel.Code)
	assert.Equal(t, true, decodeBody(t, cancel)["success"])

	waitForOperationStatus(t, id, "cancelled")
}
