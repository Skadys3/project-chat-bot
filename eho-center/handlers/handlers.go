package handlers

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"eho-center/auth"
	database "eho-center/database_module"
	"eho-center/internal/maxapi"
	"eho-center/internal/queue"
	"eho-center/progress"
	"eho-center/util"
)

var (
	maxAPI            *maxapi.Client
	broadcastQueue    *queue.Manager
	messageOperations *queue.OperationManager
	maxUploadBytes    int64 = 250 << 20

	// maxRecipients — верхняя граница числа уникальных получателей рассылки.
	// Значение задаётся через MAX_RECIPIENTS.
	maxRecipients = 5000
	// maxMessageTextRunes — лимит текста сообщения в символах (рунах, не
	// байтах). Значение задаётся через MAX_TEXT_RUNES.
	maxMessageTextRunes = 4000
)

var errMissingTokens = errors.New("не найдены токены для части вложений")

const (
	// maxSSEConnectionsPerUser ограничивает число одновременных SSE-потоков
	// пользователя: вкладки и переподключения не должны копиться на сервере.
	maxSSEConnectionsPerUser = 5
	// maxConcurrentUploads ограничивает параллельные загрузки файлов.
	maxConcurrentUploads = 2
)

// connectionGuard считает активные подключения по ключу пользователя.
type connectionGuard struct {
	mu     sync.Mutex
	counts map[int64]int
}

func newConnectionGuard() *connectionGuard {
	return &connectionGuard{counts: make(map[int64]int)}
}

// acquire занимает слот. false означает, что лимит уже исчерпан.
func (g *connectionGuard) acquire(key int64, limit int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.counts[key] >= limit {
		return false
	}
	g.counts[key]++
	return true
}

func (g *connectionGuard) release(key int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.counts[key] <= 1 {
		delete(g.counts, key)
		return
	}
	g.counts[key]--
}

var (
	sseGuard    = newConnectionGuard()
	uploadSlots = make(chan struct{}, maxConcurrentUploads)
)

const (
	// maxScheduleHorizon ограничивает горизонт планирования отложенных
	// рассылок: дальше года ошибка в дате почти наверняка опечатка.
	maxScheduleHorizon = 6 * 24 * time.Hour
	// batchOperationTimeout ограничивает редактирование и удаление истории.
	// Операция не привязана к соединению клиента, но не может длиться вечно.
	batchOperationTimeout = 30 * time.Minute
)

// ConfigureRuntime подключает единый клиент MAX API и общий лимит загрузки.
func ConfigureRuntime(client *maxapi.Client, maxUploadMB int) {
	maxAPI = client
	if maxUploadMB > 0 {
		maxUploadBytes = int64(maxUploadMB) << 20
	}
}

// ConfigureLimits задаёт ограничения рассылки из конфигурации.
// Некорректные значения игнорируются, чтобы не отключить проверку.
func ConfigureLimits(recipients, textRunes int) {
	if recipients > 0 {
		maxRecipients = recipients
	}
	if textRunes > 0 {
		maxMessageTextRunes = textRunes
	}
}

// ConfigureQueue подключает фоновую очередь рассылок.
func ConfigureQueue(manager *queue.Manager) {
	broadcastQueue = manager
}

func ConfigureMessageOperations(manager *queue.OperationManager) { messageOperations = manager }

func uploadLimitFor(mimeType string) int64 {
	limit := maxUploadBytes
	switch {
	case strings.HasPrefix(mimeType, "image/"):
		limit = 50 << 20
	case strings.HasPrefix(mimeType, "video/"):
		limit = 250 << 20
	case strings.HasPrefix(mimeType, "audio/"):
		limit = 256 << 20
	}
	if limit > maxUploadBytes {
		limit = maxUploadBytes
	}
	return limit
}

// UploadFile принимает файл потоком, считает SHA-256, проверяет тип по
// сигнатуре и загружает в MAX без буферизации всего файла в памяти.
func UploadFile(w http.ResponseWriter, r *http.Request) {
	// Не больше двух параллельных загрузок: каждая пишет временный файл
	// и держит соединение с MAX.
	select {
	case uploadSlots <- struct{}{}:
		defer func() { <-uploadSlots }()
	default:
		util.WriteJSON(w, map[string]any{"success": false, "file": "Слишком много одновременных загрузок"}, http.StatusTooManyRequests)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)

	reader, err := r.MultipartReader()
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "file": "Ошибка парсинга формы"}, http.StatusBadRequest)
		return
	}

	var part *multipart.Part
	for {
		next, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			util.WriteJSON(w, map[string]any{"success": false, "file": "Ошибка чтения формы"}, http.StatusBadRequest)
			return
		}
		if next.FormName() == "file" {
			part = next
			break
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(next, 1<<20))
		_ = next.Close()
	}
	if part == nil {
		util.WriteJSON(w, map[string]any{"success": false, "file": "Нет файла"}, http.StatusBadRequest)
		return
	}
	defer part.Close()

	tmp, err := os.CreateTemp("", "eho-upload-*")
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "file": "Ошибка подготовки файла"}, http.StatusInternalServerError)
		return
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	defer tmp.Close()

	head := make([]byte, 512)
	n, err := io.ReadFull(part, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		util.WriteJSON(w, map[string]any{"success": false, "file": "Ошибка чтения файла"}, http.StatusBadRequest)
		return
	}
	head = head[:n]

	sniffed := http.DetectContentType(head)
	declared := part.Header.Get("Content-Type")
	if parsed, _, parseErr := mime.ParseMediaType(declared); parseErr == nil {
		declared = parsed
	}
	if declared == "" || declared == "application/octet-stream" {
		declared = sniffed
	}
	if strings.HasPrefix(sniffed, "image/") || strings.HasPrefix(sniffed, "video/") || strings.HasPrefix(sniffed, "audio/") {
		declared = sniffed
	}

	limit := uploadLimitFor(declared)
	hasher := sha256.New()
	if _, err := tmp.Write(head); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "file": "Ошибка записи файла"}, http.StatusInternalServerError)
		return
	}
	_, _ = hasher.Write(head)

	written, err := io.Copy(tmp, io.LimitReader(part, limit-int64(len(head))+1))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			util.WriteJSON(w, map[string]any{"success": false, "file": "Файл превышает допустимый размер"}, http.StatusRequestEntityTooLarge)
			return
		}
		util.WriteJSON(w, map[string]any{"success": false, "file": "Ошибка чтения файла"}, http.StatusBadRequest)
		return
	}
	total := int64(len(head)) + written
	if total > limit {
		util.WriteJSON(w, map[string]any{"success": false, "file": "Файл превышает допустимый размер"}, http.StatusRequestEntityTooLarge)
		return
	}

	hash := hex.EncodeToString(hasher.Sum(nil))

	fileName := filepath.Base(strings.ReplaceAll(part.FileName(), "\\", "/"))
	if fileName == "" || fileName == "." {
		fileName = "upload"
	}
	fileType := util.GetFileTypeFromMime(declared)

	token, err := database.GetTokenByHash(hash)
	if err == nil && token != "" {
		util.WriteJSON(w, map[string]any{"success": true, "file": "Уже загружен", "hash": hash}, http.StatusOK)
		return
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		util.WriteJSON(w, map[string]any{"success": false, "file": "Ошибка проверки temp_storage"}, http.StatusInternalServerError)
		return
	}

	if maxAPI == nil {
		util.WriteJSON(w, map[string]any{"success": false, "file": "Клиент MAX не настроен"}, http.StatusInternalServerError)
		return
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "file": "Ошибка подготовки файла"}, http.StatusInternalServerError)
		return
	}

	fileID, err := maxAPI.Upload(r.Context(), tmp, fileName, declared)
	if err != nil {
		slog.Error("failed to upload file to MAX", "file_type", fileType, "size", total, "error", err)
		util.WriteJSON(w, map[string]any{"success": false, "file": "Ошибка отправки в MAX"}, http.StatusInternalServerError)
		return
	}
	if fileID == "" {
		util.WriteJSON(w, map[string]any{"success": false, "file": "Данный тип файла не поддерживается"}, http.StatusOK)
		return
	}

	if err := database.AddTempStorage(fileName, total, fileID, fileType, hash); err != nil {
		if existing, lookupErr := database.GetTokenByHash(hash); lookupErr == nil && existing != "" {
			util.WriteJSON(w, map[string]any{"success": true, "file": "Уже загружен", "hash": hash}, http.StatusOK)
			return
		}
		slog.Error("failed to save temporary upload", "error", err)
		util.WriteJSON(w, map[string]any{"success": false, "file": "Ошибка записи в temp_storage"}, http.StatusInternalServerError)
		return
	}

	util.WriteJSON(w, map[string]any{"success": true, "file": "Отправлено", "hash": hash}, http.StatusOK)
}

func CheckUploads(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Hashes []string `json:"hashes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Некорректный JSON"}, decodeErrorStatus(err))
		return
	}
	if len(body.Hashes) > 100 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Слишком много файлов для проверки"}, http.StatusBadRequest)
		return
	}
	valid := make([]string, 0, len(body.Hashes))
	missing := make([]string, 0)
	seen := make(map[string]struct{}, len(body.Hashes))
	for _, hash := range body.Hashes {
		if _, ok := seen[hash]; ok {
			continue
		}
		seen[hash] = struct{}{}
		uploads, err := database.GetUploadsByHashes([]string{hash})
		if err != nil {
			util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка проверки загрузок"}, http.StatusInternalServerError)
			return
		}
		if len(uploads) == 1 {
			valid = append(valid, hash)
		} else {
			missing = append(missing, hash)
		}
	}
	util.WriteJSON(w, map[string]any{"success": true, "valid_hashes": valid, "missing_hashes": missing}, http.StatusOK)
}

// ============================ SSE-СОБЫТИЯ ============================

// EventsStream — единый SSE-поток для всех событий пользователя.
func EventsStream(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	if !sseGuard.acquire(user.ID, maxSSEConnectionsPerUser) {
		http.Error(w, "too many connections", http.StatusTooManyRequests)
		return
	}
	defer sseGuard.release(user.ID)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ch := progress.Default.Subscribe(user.ID)
	defer progress.Default.Unsubscribe(user.ID, ch)

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	fmt.Fprintf(w, ": connected\n\n")
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case data, ok := <-ch:
			if !ok {
				return
			}
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		}
	}
}

// ============================ ОТПРАВКА СООБЩЕНИЙ ============================

func resolveUploads(hashes []string) ([]database.NewAttachment, error) {
	seen := make(map[string]struct{}, len(hashes))
	unique := make([]string, 0, len(hashes))
	for _, hash := range hashes {
		if _, ok := seen[hash]; ok {
			continue
		}
		seen[hash] = struct{}{}
		unique = append(unique, hash)
	}
	if len(unique) == 0 {
		return nil, nil
	}
	uploads, err := database.GetUploadsByHashes(unique)
	if err != nil {
		return nil, err
	}
	if len(uploads) != len(unique) {
		return nil, errMissingTokens
	}
	return uploads, nil
}

func attachmentsFromUploads(uploads []database.NewAttachment) []queue.Attachment {
	attachments := make([]queue.Attachment, 0, len(uploads))
	for _, upload := range uploads {
		attachments = append(attachments, queue.Attachment{Type: upload.Type, Token: upload.Token})
	}
	return attachments
}

func uploadNames(uploads []database.NewAttachment) []string {
	values := make([]string, 0, len(uploads))
	for _, upload := range uploads {
		values = append(values, upload.Name)
	}
	return values
}

func uploadSizes(uploads []database.NewAttachment) []int64 {
	values := make([]int64, 0, len(uploads))
	for _, upload := range uploads {
		values = append(values, upload.Size)
	}
	return values
}

func uploadTypes(uploads []database.NewAttachment) []string {
	values := make([]string, 0, len(uploads))
	for _, upload := range uploads {
		values = append(values, upload.Type)
	}
	return values
}

func sendErrorStatus(err error) int {
	if errors.Is(err, errMissingTokens) {
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

// SendMessages ставит рассылку в очередь и сразу возвращает её id.
func SendMessages(w http.ResponseWriter, r *http.Request) {
	var reqBody struct {
		Text   string   `json:"text"`
		ChatID []string `json:"chatid"`
		Hashes []string `json:"hashes"`
		Delay  int      `json:"delay"`
	}

	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Некорректный JSON"}, decodeErrorStatus(err))
		return
	}
	if strings.TrimSpace(reqBody.Text) == "" {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Нет chatID или text"}, http.StatusBadRequest)
		return
	}
	if utf8.RuneCountInString(reqBody.Text) > maxMessageTextRunes {
		util.WriteJSON(w, map[string]any{"success": false, "error": fmt.Sprintf("Текст длиннее %d символов", maxMessageTextRunes)}, http.StatusBadRequest)
		return
	}
	recipients, ok := validateRecipients(w, reqBody.ChatID)
	if !ok {
		return
	}
	if broadcastQueue == nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Очередь рассылок не настроена"}, http.StatusInternalServerError)
		return
	}

	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не авторизован"}, http.StatusUnauthorized)
		return
	}

	uploads, err := resolveUploads(reqBody.Hashes)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка получения токенов вложений"}, sendErrorStatus(err))
		return
	}

	message := queue.Message{
		Text:        reqBody.Text,
		ChatIDs:     recipients,
		Names:       uploadNames(uploads),
		Sizes:       uploadSizes(uploads),
		Types:       uploadTypes(uploads),
		Attachments: attachmentsFromUploads(uploads),
		Delay:       clampDelay(reqBody.Delay),
	}

	id, err := broadcastQueue.Create(user.ID, "send", message, 0)
	if err != nil {
		slog.Error("failed to create broadcast", "error", err)
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка создания рассылки"}, http.StatusInternalServerError)
		return
	}
	util.WriteJSON(w, map[string]any{
		"success": true,
		"id":      id,
		"count":   len(recipients),
	}, http.StatusOK)
}

// ScheduleMessages — сохраняет рассылку в очередь отложенных задач.
func ScheduleMessages(w http.ResponseWriter, r *http.Request) {
	var reqBody struct {
		Text        string   `json:"text"`
		ChatID      []string `json:"chatid"`
		Hashes      []string `json:"hashes"`
		ScheduledAt string   `json:"scheduled_at"`
		Delay       int      `json:"delay"`
	}

	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Некорректный JSON"}, decodeErrorStatus(err))
		return
	}
	if len(reqBody.ChatID) == 0 || strings.TrimSpace(reqBody.Text) == "" {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Нет chatID или text"}, http.StatusBadRequest)
		return
	}
	if utf8.RuneCountInString(reqBody.Text) > maxMessageTextRunes {
		util.WriteJSON(w, map[string]any{"success": false, "error": fmt.Sprintf("Текст длиннее %d символов", maxMessageTextRunes)}, http.StatusBadRequest)
		return
	}
	if reqBody.ScheduledAt == "" {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не указана дата и время"}, http.StatusBadRequest)
		return
	}

	// Время принимается только в RFC3339 с поясом; в БД храним UTC.
	t, err := parseScheduledAt(reqBody.ScheduledAt)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Неверный формат даты/времени"}, http.StatusBadRequest)
		return
	}
	now := time.Now()
	if !t.After(now) {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Указанное время уже прошло"}, http.StatusBadRequest)
		return
	}
	if t.After(now.Add(maxScheduleHorizon)) {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Слишком далеко: планировать можно не более чем на 6 дней вперёд"}, http.StatusBadRequest)
		return
	}

	recipients, ok := validateRecipients(w, reqBody.ChatID)
	if !ok {
		return
	}

	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не авторизован"}, http.StatusUnauthorized)
		return
	}

	uploads, err := resolveUploads(reqBody.Hashes)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка получения токенов вложений"}, sendErrorStatus(err))
		return
	}

	payload := map[string]any{
		"text":    reqBody.Text,
		"chatid":  recipients,
		"uploads": uploads,
		"delay":   clampDelay(reqBody.Delay),
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка сборки payload"}, http.StatusInternalServerError)
		return
	}

	scheduledAt := t.UTC().Format(time.RFC3339)
	id, err := database.AddScheduledMessage(user.ID, scheduledAt, string(payloadJSON))
	if err != nil {
		slog.Error("failed to store scheduled message", "error", err)
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка БД"}, http.StatusInternalServerError)
		return
	}
	util.WriteJSON(w, map[string]any{
		"success":      true,
		"id":           id,
		"scheduled_at": scheduledAt,
		"count":        len(recipients),
	}, http.StatusOK)
}

func clampDelay(delay int) int {
	if delay < 0 {
		return 0
	}
	if delay > 60000 {
		return 60000
	}
	return delay
}

// decodeErrorStatus отделяет превышение лимита тела от прочих ошибок
// разбора JSON: клиенту не нужно знать подробности парсера.
func decodeErrorStatus(err error) int {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

// maxAPIErrorMessage описывает ошибку MAX без тела ответа и токена бота.
func maxAPIErrorMessage(err error) string {
	var apiErr *maxapi.APIError
	if errors.As(err, &apiErr) {
		return fmt.Sprintf("Ошибка MAX API (код %d)", apiErr.StatusCode)
	}
	return "Ошибка MAX API"
}

// normalizeRecipients нормализует chatid: убирает пустые значения,
// проверяет формат и дедуплицирует, сохраняя порядок первого появления.
func normalizeRecipients(raw []string) ([]string, error) {
	seen := make(map[string]struct{}, len(raw))
	recipients := make([]string, 0, len(raw))
	for _, value := range raw {
		if strings.TrimSpace(value) == "" {
			continue
		}
		id, err := database.NormalizeChatID(value)
		if err != nil {
			return nil, err
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		recipients = append(recipients, id)
	}
	if len(recipients) > maxRecipients {
		return nil, fmt.Errorf("не более %d получателей", maxRecipients)
	}
	return recipients, nil
}

// validateRecipients проверяет получателей и отвечает 400, если список пуст,
// превышает лимит или содержит чаты, которых нет в таблице chats.
func validateRecipients(w http.ResponseWriter, raw []string) ([]string, bool) {
	recipients, err := normalizeRecipients(raw)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Некорректный chatID: " + err.Error()}, http.StatusBadRequest)
		return nil, false
	}
	if len(recipients) == 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не указаны получатели"}, http.StatusBadRequest)
		return nil, false
	}
	missing, err := database.MissingChatIDs(recipients)
	if err != nil {
		slog.Error("failed to check recipients", "error", err)
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка проверки получателей"}, http.StatusInternalServerError)
		return nil, false
	}
	if len(missing) > 0 {
		util.WriteJSON(w, map[string]any{
			"success":         false,
			"error":           "Неизвестные chatID",
			"unknown_chatids": missing,
		}, http.StatusBadRequest)
		return nil, false
	}
	return recipients, true
}

// parseScheduledAt разбирает время отложенной рассылки. Принимается только
// RFC3339 с явным поясом (фронтенд отправляет toISOString, то есть UTC);
// время без пояса отклоняется, чтобы сервер не угадывал часовой пояс.
func parseScheduledAt(value string) (time.Time, error) {
	return time.Parse(time.RFC3339, value)
}

// extractScheduledPreview оставляет для UI только безопасные поля payload.
func extractScheduledPreview(payload string) string {
	var data map[string]any
	if err := json.Unmarshal([]byte(payload), &data); err != nil {
		return payload
	}
	delete(data, "tokens")
	// Вложения в payload содержат token MAX; UI показывает только текст и
	// число чатов, поэтому токены не должны покидать сервер.
	delete(data, "uploads")
	cleaned, err := json.Marshal(data)
	if err != nil {
		return payload
	}
	return string(cleaned)
}

func GetScheduledList(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не авторизован"}, http.StatusUnauthorized)
		return
	}
	list, err := database.GetScheduledMessages(user.ID)
	if err != nil {
		slog.Error("failed to list scheduled messages", "user_id", user.ID, "error", err)
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка получения отложенных рассылок"}, http.StatusInternalServerError)
		return
	}
	for i := range list {
		list[i].Payload = extractScheduledPreview(list[i].Payload)
	}
	util.WriteJSON(w, map[string]any{"success": true, "scheduled": list}, http.StatusOK)
}

func DeleteScheduled(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не авторизован"}, http.StatusUnauthorized)
		return
	}
	var reqBody struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Некорректный JSON"}, decodeErrorStatus(err))
		return
	}
	if reqBody.ID == 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Нет id"}, http.StatusBadRequest)
		return
	}

	deleted, err := database.DeleteScheduledMessage(reqBody.ID, user.ID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка БД"}, http.StatusInternalServerError)
		return
	}
	if deleted == 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Задача не найдена или уже отправляется"}, http.StatusOK)
		return
	}
	util.WriteJSON(w, map[string]any{"success": true}, http.StatusOK)
}

// ============================ УПРАВЛЕНИЕ РАССЫЛКОЙ ============================

func CancelBroadcast(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не авторизован"}, http.StatusUnauthorized)
		return
	}
	var reqBody struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Некорректный JSON"}, decodeErrorStatus(err))
		return
	}
	if reqBody.ID == 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Нет id"}, http.StatusBadRequest)
		return
	}
	if _, err := database.GetBroadcastForUser(reqBody.ID, user.ID); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Рассылка не найдена"}, http.StatusNotFound)
		return
	}

	cancelled, err := database.CancelBroadcast(reqBody.ID, user.ID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка отмены"}, http.StatusInternalServerError)
		return
	}
	if !cancelled {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Рассылка уже завершена"}, http.StatusOK)
		return
	}
	if broadcastQueue != nil {
		broadcastQueue.Cancel(reqBody.ID)
	}
	util.WriteJSON(w, map[string]any{"success": true}, http.StatusOK)
}

func RetryBroadcast(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не авторизован"}, http.StatusUnauthorized)
		return
	}
	var reqBody struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Некорректный JSON"}, decodeErrorStatus(err))
		return
	}
	if reqBody.ID == 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Нет id"}, http.StatusBadRequest)
		return
	}

	retried, err := database.RetryFailedBroadcast(reqBody.ID, user.ID)
	if errors.Is(err, sql.ErrNoRows) {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Рассылка не найдена"}, http.StatusNotFound)
		return
	}
	if errors.Is(err, database.ErrBroadcastActive) {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Рассылка ещё выполняется"}, http.StatusConflict)
		return
	}
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка повтора"}, http.StatusInternalServerError)
		return
	}
	if retried == 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Нет неуспешных адресатов"}, http.StatusOK)
		return
	}
	if broadcastQueue == nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Очередь рассылок не настроена"}, http.StatusInternalServerError)
		return
	}
	broadcastQueue.Enqueue(reqBody.ID)
	util.WriteJSON(w, map[string]any{"success": true, "retried": retried}, http.StatusOK)
}

func GetBroadcastStatus(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не авторизован"}, http.StatusUnauthorized)
		return
	}
	var reqBody struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil || reqBody.ID == 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Нет id"}, http.StatusBadRequest)
		return
	}
	broadcast, err := database.GetBroadcastForUser(reqBody.ID, user.ID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Рассылка не найдена"}, http.StatusNotFound)
		return
	}
	targets, err := database.GetBroadcastTargets(reqBody.ID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка БД"}, http.StatusInternalServerError)
		return
	}
	util.WriteJSON(w, map[string]any{"success": true, "broadcast": broadcast, "targets": targets}, http.StatusOK)
}

func GetMessageOperationStatus(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не авторизован"}, http.StatusUnauthorized)
		return
	}
	id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if err != nil || id <= 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Некорректный id"}, http.StatusBadRequest)
		return
	}
	op, targets, err := database.GetMessageOperation(id, user.ID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Операция не найдена"}, http.StatusNotFound)
		return
	}
	util.WriteJSON(w, map[string]any{"success": true, "operation": op, "targets": targets, "can_retry": op.Status == "partial" || op.Status == "failed"}, http.StatusOK)
}

func RetryMessageOperation(w http.ResponseWriter, r *http.Request) {
	messageOperationAction(w, r, true)
}
func CancelMessageOperation(w http.ResponseWriter, r *http.Request) {
	messageOperationAction(w, r, false)
}
func messageOperationAction(w http.ResponseWriter, r *http.Request, retry bool) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не авторизован"}, http.StatusUnauthorized)
		return
	}
	var body struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ID <= 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Некорректный id"}, http.StatusBadRequest)
		return
	}
	if messageOperations == nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Очередь операций не настроена"}, http.StatusServiceUnavailable)
		return
	}
	if retry {
		n, err := messageOperations.Retry(body.ID, user.ID)
		if err != nil {
			util.WriteJSON(w, map[string]any{"success": false, "error": "Операция не найдена или не готова к повтору"}, http.StatusConflict)
			return
		}
		util.WriteJSON(w, map[string]any{"success": true, "retried": n, "id": body.ID}, http.StatusOK)
		return
	}
	if err := messageOperations.Cancel(body.ID, user.ID); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не удалось отменить операцию"}, http.StatusConflict)
		return
	}
	util.WriteJSON(w, map[string]any{"success": true, "id": body.ID}, http.StatusOK)
}

// ============================ РЕДАКТИРОВАНИЕ И УДАЛЕНИЕ ============================

// sleepContext ждёт delay или завершения ctx.
func sleepContext(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// operationContext отвязывает долгую операцию от соединения клиента.
// Раньше обрыв запроса прерывал цикл на середине, но флаги успеха
// оставались истинными, и в БД менялось всё. Теперь операция продолжается
// независимо от клиента, но ограничена общим таймаутом.
func operationContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), batchOperationTimeout)
}

func EditMessages(w http.ResponseWriter, r *http.Request) {
	if messageOperations == nil {
		editMessagesDirect(w, r)
		return
	}
	var body struct {
		Text    string   `json:"text"`
		UnicID  int64    `json:"unic_id"`
		KeepIDs []int64  `json:"keep_attachment_ids"`
		Hashes  []string `json:"hashes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Некорректный JSON"}, decodeErrorStatus(err))
		return
	}
	if body.UnicID <= 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не указан unic_id"}, http.StatusBadRequest)
		return
	}
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не авторизован"}, http.StatusUnauthorized)
		return
	}
	exists, err := database.HistoryExists(body.UnicID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка базы данных"}, http.StatusInternalServerError)
		return
	}
	if !exists {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Сообщение не найдено"}, http.StatusNotFound)
		return
	}
	kept, err := database.GetAttachmentsByIDs(body.KeepIDs, body.UnicID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не удалось получить выбранные вложения"}, http.StatusBadRequest)
		return
	}
	uploads, err := resolveUploads(body.Hashes)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка получения новых вложений"}, sendErrorStatus(err))
		return
	}
	keepIDs := make([]int64, 0, len(kept))
	for _, a := range kept {
		keepIDs = append(keepIDs, a.ID)
	}
	mids, err := database.GetMidFromAllMessages(body.UnicID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка базы данных"}, http.StatusInternalServerError)
		return
	}
	if len(mids) == 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "У истории нет сообщений для обработки"}, http.StatusConflict)
		return
	}
	id, err := messageOperations.Create(user.ID, "edit", body.UnicID, queue.EditPayload{Text: body.Text, KeepIDs: keepIDs, Uploads: uploads}, mids)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			util.WriteJSON(w, map[string]any{"success": false, "error": "Сообщение не найдено"}, http.StatusNotFound)
			return
		}
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не удалось поставить операцию в очередь"}, http.StatusConflict)
		return
	}
	util.WriteJSON(w, map[string]any{"success": true, "id": id}, http.StatusAccepted)
}

func editMessagesDirect(w http.ResponseWriter, r *http.Request) {
	if maxAPI == nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Клиент MAX не настроен"}, http.StatusInternalServerError)
		return
	}
	var reqBody struct {
		Text              string   `json:"text"`
		UnicID            int64    `json:"unic_id"`
		KeepAttachmentIDs []int64  `json:"keep_attachment_ids"`
		Hashes            []string `json:"hashes"`
	}

	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Некорректный JSON"}, decodeErrorStatus(err))
		return
	}

	user, _ := auth.UserFromContext(r.Context())
	text := reqBody.Text
	unicID := reqBody.UnicID
	hashes := reqBody.Hashes

	if unicID == 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Нет unic_ID"}, http.StatusBadRequest)
		return
	}

	keptAttachments, err := database.GetAttachmentsByIDs(reqBody.KeepAttachmentIDs, unicID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не удалось получить выбранные вложения"}, http.StatusBadRequest)
		return
	}
	uploads, err := resolveUploads(hashes)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка получения новых вложений"}, sendErrorStatus(err))
		return
	}
	keepIDs := make([]int64, 0, len(keptAttachments))
	attachments := make([]map[string]any, 0, len(keptAttachments)+len(uploads))
	for _, attachment := range keptAttachments {
		keepIDs = append(keepIDs, attachment.ID)
		attachments = append(attachments, map[string]any{
			"type":    attachment.Type,
			"payload": map[string]any{"token": attachment.Token},
		})
	}
	for _, upload := range uploads {
		attachments = append(attachments, map[string]any{
			"type":    upload.Type,
			"payload": map[string]any{"token": upload.Token},
		})
	}
	sendSuccess := false
	sendError := false
	sendErrorCount := 0

	if attachments == nil {
		attachments = []map[string]any{}
	}

	data := map[string]any{
		"text":        text,
		"format":      "markdown",
		"attachments": attachments,
	}

	status := []map[string]any{}
	messagesIDs, err := database.GetMidFromAllMessages(unicID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка получения mid"}, http.StatusInternalServerError)
		return
	}

	opCtx, cancelOp := operationContext(r)
	defer cancelOp()

	total := len(messagesIDs)
	processed := 0
	for _, id := range messagesIDs {
		if opCtx.Err() != nil {
			break
		}
		if err := maxAPI.EditMessage(opCtx, id, data); err != nil {
			slog.Warn("failed to edit message", "error", err, "message_id", id)
			sendError = true
			sendErrorCount++
			status = append(status, map[string]any{"success": false, "error": maxAPIErrorMessage(err), "messages": id})
		} else {
			sendSuccess = true
			status = append(status, map[string]any{"success": true, "message": "Отредактировано", "messages": id})
		}
		processed++

		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "progress", Task: "edit", Current: processed, Total: total,
				Message: fmt.Sprintf("Редактирование: %d из %d", processed, total),
			})
		}
		if !sleepContext(opCtx, 700*time.Millisecond) {
			break
		}
	}

	respToClient := map[string]any{}
	attFlag := 0
	if len(uploads) > 0 || len(keptAttachments) > 0 {
		attFlag = 1
	}
	dbFailed := false
	allProcessed := processed == total

	if allProcessed && !sendError {
		if err := database.UpdateUnicMessage(text, attFlag, unicID); err != nil {
			dbFailed = true
			slog.Error("failed to update message record", "error", err)
		}
		if err := database.ReplaceAttachments(keepIDs, uploads, unicID); err != nil {
			dbFailed = true
			slog.Error("failed to replace attachments", "error", err)
		}
	}

	switch {
	case allProcessed && sendSuccess && !sendError && !dbFailed:
		respToClient["success"] = true
		respToClient["status"] = status
		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "done", Task: "edit", Current: total, Total: total,
				Message: "Все сообщения отредактированы",
			})
		}
	case !allProcessed:
		respToClient["success"] = false
		respToClient["error"] = fmt.Sprintf("Операция прервана: обработано %d из %d", processed, total)
		respToClient["status"] = status
		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "error", Task: "edit", Current: processed, Total: total,
				Message: "Редактирование прервано",
			})
		}
	case dbFailed:
		respToClient["success"] = false
		respToClient["error"] = "Сообщения отредактированы, но история не обновлена"
		respToClient["status"] = status
		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "error", Task: "edit", Current: total, Total: total,
				Message: "Ошибка обновления истории",
			})
		}
	case sendSuccess:
		respToClient["success"] = false
		respToClient["error"] = fmt.Sprintf("%d сообщений не отредактированы", sendErrorCount)
		respToClient["status"] = status
		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "done", Task: "edit", Current: total, Total: total,
				Message: "Частично отредактировано",
			})
		}
	default:
		respToClient["success"] = false
		respToClient["error"] = "Сообщения не отредактированы"
		respToClient["status"] = status
		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "error", Task: "edit", Current: total, Total: total,
				Message: "Ошибка редактирования",
			})
		}
	}

	util.WriteJSON(w, respToClient, http.StatusOK)
}

func DeleteMessages(w http.ResponseWriter, r *http.Request) {
	if messageOperations == nil {
		deleteMessagesDirect(w, r)
		return
	}
	var body struct {
		UnicID int64 `json:"unic_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Некорректный JSON"}, decodeErrorStatus(err))
		return
	}
	if body.UnicID <= 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не указан unic_id"}, http.StatusBadRequest)
		return
	}
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не авторизован"}, http.StatusUnauthorized)
		return
	}
	exists, err := database.HistoryExists(body.UnicID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка базы данных"}, http.StatusInternalServerError)
		return
	}
	if !exists {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Сообщение не найдено"}, http.StatusNotFound)
		return
	}
	mids, err := database.GetMidFromAllMessages(body.UnicID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка базы данных"}, http.StatusInternalServerError)
		return
	}
	if len(mids) == 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "У истории нет сообщений для обработки"}, http.StatusConflict)
		return
	}
	id, err := messageOperations.Create(user.ID, "delete", body.UnicID, map[string]any{}, mids)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			util.WriteJSON(w, map[string]any{"success": false, "error": "Сообщение не найдено"}, http.StatusNotFound)
			return
		}
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не удалось поставить операцию в очередь"}, http.StatusConflict)
		return
	}
	util.WriteJSON(w, map[string]any{"success": true, "id": id}, http.StatusAccepted)
}

func deleteMessagesDirect(w http.ResponseWriter, r *http.Request) {
	if maxAPI == nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Клиент MAX не настроен"}, http.StatusInternalServerError)
		return
	}
	var reqBody struct {
		UnicID int64 `json:"unic_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Некорректный JSON"}, decodeErrorStatus(err))
		return
	}

	user, _ := auth.UserFromContext(r.Context())
	unicID := reqBody.UnicID
	if unicID == 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Нет unic_ID"}, http.StatusBadRequest)
		return
	}

	deletedMessages := []string{}
	status := []map[string]any{}
	sendSuccess := false
	sendError := false

	messagesIDs, err := database.GetMidFromAllMessages(unicID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка получения mid"}, http.StatusInternalServerError)
		return
	}

	opCtx, cancelOp := operationContext(r)
	defer cancelOp()

	total := len(messagesIDs)
	processed := 0
	for _, id := range messagesIDs {
		if opCtx.Err() != nil {
			break
		}
		if err := maxAPI.DeleteMessage(opCtx, id); err != nil {
			if maxapi.IsMessageNotFound(err) {
				// Сообщение уже удалено в MAX. Для истории это успех,
				// иначе запись осталась бы навсегда.
				sendSuccess = true
				deletedMessages = append(deletedMessages, id)
				status = append(status, map[string]any{"success": true, "message": "Удалено", "messages": id})
			} else {
				slog.Warn("failed to delete message", "error", err, "message_id", id)
				sendError = true
				status = append(status, map[string]any{"success": false, "error": maxAPIErrorMessage(err), "messages": id})
			}
		} else {
			sendSuccess = true
			deletedMessages = append(deletedMessages, id)
			status = append(status, map[string]any{"success": true, "message": "Удалено", "messages": id})
		}
		processed++

		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "progress", Task: "delete", Current: processed, Total: total,
				Message: fmt.Sprintf("Удаление: %d из %d", processed, total),
			})
		}
		if !sleepContext(opCtx, 700*time.Millisecond) {
			break
		}
	}

	respToClient := map[string]any{}
	allProcessed := processed == total
	switch {
	case allProcessed && sendSuccess && !sendError:
		respToClient["success"] = true
		respToClient["status"] = status
		if _, err := database.DeleteMessagesInfByUnicID(unicID); err != nil {
			slog.Error("failed to delete message records", "error", err)
			respToClient["success"] = false
			respToClient["error"] = "Сообщения удалены, но история не очищена"
		}
		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "done", Task: "delete", Current: total, Total: total,
				Message: "Все сообщения удалены",
			})
		}
	case !allProcessed:
		respToClient["success"] = false
		respToClient["error"] = fmt.Sprintf("Операция прервана: удалено %d из %d", len(deletedMessages), total)
		respToClient["status"] = status
		if _, err := database.DeleteAllMessages(unicID, deletedMessages); err != nil {
			slog.Error("failed to delete message links", "error", err)
		}
		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "error", Task: "delete", Current: processed, Total: total,
				Message: "Удаление прервано",
			})
		}
	case sendSuccess:
		respToClient["success"] = false
		respToClient["error"] = fmt.Sprintf("%d сообщений не удалено", total-len(deletedMessages))
		respToClient["status"] = status
		if _, err := database.DeleteAllMessages(unicID, deletedMessages); err != nil {
			slog.Error("failed to delete message links", "error", err)
		}
		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "done", Task: "delete", Current: total, Total: total,
				Message: "Частично удалено",
			})
		}
	default:
		respToClient["success"] = false
		respToClient["error"] = "Сообщения не удалены"
		respToClient["status"] = status
		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "error", Task: "delete", Current: total, Total: total,
				Message: "Ошибка удаления",
			})
		}
	}

	util.WriteJSON(w, respToClient, http.StatusOK)
}

// ============================ ЧАТЫ ============================

func GetSearch(w http.ResponseWriter, r *http.Request) {
	// Поиск работает только через GET и query-параметры.
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		util.WriteJSON(w, map[string]any{"error": "Метод не поддерживается"}, http.StatusMethodNotAllowed)
		return
	}

	limit, offset, err := pageParams(r, 1000, 5000)
	if err != nil {
		util.WriteJSON(w, map[string]any{"error": err.Error()}, http.StatusBadRequest)
		return
	}

	query := r.URL.Query()
	id := strings.TrimSpace(query.Get("chatid"))
	if id == "" {
		id = strings.TrimSpace(query.Get("id"))
	}
	address := strings.TrimSpace(query.Get("address"))
	street := strings.TrimSpace(query.Get("street"))
	house := strings.TrimSpace(query.Get("house"))
	uk := strings.TrimSpace(query.Get("uk"))

	chats, total, err := database.GetChatsPage(id, address, street, house, uk, limit, offset)
	if err != nil {
		slog.Error("failed to search chats", "error", err)
		util.WriteJSON(w, map[string]any{"error": "Ошибка поиска чатов"}, http.StatusInternalServerError)
		return
	}

	util.WriteJSON(w, map[string]any{
		"chats":          chats,
		"total":          total,
		"limit":          limit,
		"offset":         offset,
		"max_recipients": maxRecipients,
	}, http.StatusOK)
}

func GetMessages(w http.ResponseWriter, r *http.Request) {
	limit, offset, err := pageParams(r, 50, 500)
	if err != nil {
		util.WriteJSON(w, map[string]any{"error": err.Error()}, http.StatusBadRequest)
		return
	}

	dateFrom, err := dateParam(r, "date_from")
	if err != nil {
		util.WriteJSON(w, map[string]any{"error": err.Error()}, http.StatusBadRequest)
		return
	}
	dateTo, err := dateParam(r, "date_to")
	if err != nil {
		util.WriteJSON(w, map[string]any{"error": err.Error()}, http.StatusBadRequest)
		return
	}
	if dateFrom != "" && dateTo != "" && dateFrom > dateTo {
		util.WriteJSON(w, map[string]any{"error": "date_from не может быть позже date_to"}, http.StatusBadRequest)
		return
	}

	messages, total, err := database.GetMessagesPage(limit, offset, dateFrom, dateTo)
	if err != nil {
		slog.Error("failed to load messages", "error", err)
		util.WriteJSON(w, map[string]any{"error": "Ошибка поиска сообщений"}, http.StatusInternalServerError)
		return
	}

	util.WriteJSON(w, map[string]any{
		"messages": messages,
		"total":    total,
		"limit":    limit,
		"offset":   offset,
	}, http.StatusOK)
}

// pageParams читает limit/offset из query. limit=0 означает значение по
// умолчанию, слишком большое значение обрезается до maxLimit.
func pageParams(r *http.Request, defaultLimit, maxLimit int) (limit, offset int, err error) {
	limit, err = nonNegativeQuery(r, "limit", defaultLimit)
	if err != nil {
		return 0, 0, err
	}
	if limit == 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}

	offset, err = nonNegativeQuery(r, "offset", 0)
	if err != nil {
		return 0, 0, err
	}
	return limit, offset, nil
}

func nonNegativeQuery(r *http.Request, name string, fallback int) (int, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		return 0, fmt.Errorf("параметр %s должен быть неотрицательным числом", name)
	}
	return value, nil
}

func dateParam(r *http.Request, name string) (string, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return "", nil
	}
	if _, err := time.Parse("2006-01-02", raw); err != nil {
		return "", fmt.Errorf("параметр %s должен быть в формате YYYY-MM-DD", name)
	}
	return raw, nil
}

func AddChatToDb(w http.ResponseWriter, r *http.Request) {
	var reqBody struct {
		ChatID  string `json:"chatid"`
		Street  string `json:"street"`
		Address string `json:"address"`
		House   string `json:"house"`
		Uk      string `json:"uk"`
	}

	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Некорректный JSON"}, decodeErrorStatus(err))
		return
	}

	chatID, err := database.NormalizeChatID(reqBody.ChatID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "add": false, "error": err.Error()}, http.StatusBadRequest)
		return
	}
	reqBody.ChatID = chatID

	reqBody.Address = strings.TrimSpace(reqBody.Address)
	reqBody.Street = strings.TrimSpace(reqBody.Street)
	reqBody.House = strings.TrimSpace(reqBody.House)
	reqBody.Uk = strings.TrimSpace(reqBody.Uk)
	if err := validateChatFields(reqBody.ChatID, reqBody.Address, reqBody.Street, reqBody.House, reqBody.Uk); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "add": false, "error": "Заполните все поля"}, http.StatusBadRequest)
		return
	}

	chatIDInDB, err := database.LookForChatID(reqBody.ChatID)
	if err != nil {
		slog.Error("failed to look up chat", "error", err)
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка поиска чата"}, http.StatusInternalServerError)
		return
	}
	if chatIDInDB {
		util.WriteJSON(w, map[string]any{"success": true, "add": false}, http.StatusOK)
		return
	}
	if err := database.AddChat(reqBody.ChatID, reqBody.Address, reqBody.Street, reqBody.House, reqBody.Uk); err != nil {
		slog.Error("failed to add chat", "error", err)
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка добавления чата"}, http.StatusInternalServerError)
		return
	}
	util.WriteJSON(w, map[string]any{"success": true, "add": true}, http.StatusOK)
}

func DeleteChatToDb(w http.ResponseWriter, r *http.Request) {
	var reqBody struct {
		ChatID string `json:"chatid"`
	}

	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "Некорректный JSON",
		}, decodeErrorStatus(err))
		return
	}

	chatID, err := database.NormalizeChatID(reqBody.ChatID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": err.Error()}, http.StatusBadRequest)
		return
	}
	reqBody.ChatID = chatID

	deleted, err := database.DeleteChat(reqBody.ChatID)
	if err != nil {
		slog.Error("failed to delete chat", "error", err)
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "Ошибка удаления чата из базы данных",
		}, http.StatusInternalServerError)
		return
	}

	if deleted > 0 {
		util.WriteJSON(w, map[string]any{"success": true}, http.StatusOK)
	} else {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "ID чата не найден",
		}, http.StatusOK)
	}
}

func EditChatToDb(w http.ResponseWriter, r *http.Request) {
	var reqBody struct {
		ChatID  string `json:"chatid"`
		Street  string `json:"street"`
		Address string `json:"address"`
		House   string `json:"house"`
		Uk      string `json:"uk"`
	}

	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "Некорректный JSON",
		}, decodeErrorStatus(err))
		return
	}

	chatID, err := database.NormalizeChatID(reqBody.ChatID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": err.Error()}, http.StatusBadRequest)
		return
	}
	reqBody.ChatID = chatID

	reqBody.Address = strings.TrimSpace(reqBody.Address)
	reqBody.Street = strings.TrimSpace(reqBody.Street)
	reqBody.House = strings.TrimSpace(reqBody.House)
	reqBody.Uk = strings.TrimSpace(reqBody.Uk)
	if err := validateChatFields(reqBody.ChatID, reqBody.Address, reqBody.Street, reqBody.House, reqBody.Uk); err != nil {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "Заполните все поля",
		}, http.StatusBadRequest)
		return
	}

	changes, err := database.EditChat(reqBody.ChatID, reqBody.Street, reqBody.Address, reqBody.House, reqBody.Uk)
	if err != nil {
		slog.Error("failed to update chat", "error", err)
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "Ошибка изменения чата в базе данных",
		}, http.StatusInternalServerError)
		return
	}

	if changes > 0 {
		util.WriteJSON(w, map[string]any{"success": true}, http.StatusOK)
	} else {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "ID чата не найден",
		}, http.StatusOK)
	}
}
