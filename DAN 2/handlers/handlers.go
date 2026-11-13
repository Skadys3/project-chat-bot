package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"regexp"
	"strings"
	"sync"
	"time"

	"EHO_Center/auth"
	database "EHO_Center/database_module"
	"EHO_Center/progress"
	"EHO_Center/ratelimit"
	"EHO_Center/util"
)

const BASE_URL = "https://platform-api2.max.ru"

// var httpClient = &http.Client{
// 	Timeout: 600 * time.Second, // ← вот здесь проблема
// }

var (
	httpClient     *http.Client
	httpClientOnce sync.Once
	maxBotToken    string
	maxUploadBytes int64 = 32 << 20
)

func ConfigureRuntime(botToken string, maxUploadMB int) {
	maxBotToken = botToken
	if maxUploadMB > 0 {
		maxUploadBytes = int64(maxUploadMB) << 20
	}
}

func getHTTPClient() *http.Client {
	httpClientOnce.Do(func() {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.DialContext = (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext
		transport.TLSHandshakeTimeout = 30 * time.Second
		transport.ResponseHeaderTimeout = 60 * time.Second
		transport.IdleConnTimeout = 90 * time.Second
		transport.ExpectContinueTimeout = 1 * time.Second
		transport.MaxIdleConns = 100
		transport.MaxIdleConnsPerHost = 10

		httpClient = &http.Client{Transport: transport}
	})
	return httpClient
}

type MaxResponse struct {
	Message struct {
		Body struct {
			Mid string `json:"mid"`
		} `json:"body"`
	} `json:"message"`
}

// UploadResponse — ответ от первого запроса (получение URL для загрузки).
type UploadResponse struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

type Handler struct {
	DB              *database.DB
	PasswordLimiter *ratelimit.Limiter
	LoginLimiter    *ratelimit.Limiter
}

func NewHandler(db *database.DB) *Handler {
	return &Handler{
		DB:              db,
		PasswordLimiter: ratelimit.New(15 * time.Minute),
		LoginLimiter:    ratelimit.New(15 * time.Minute),
	}
}

func UploadToMax(fileBuffer []byte, fileName, mimeType string) (string, error) {
	fileType := util.GetFileTypeFromMime(mimeType)
	url := fmt.Sprintf("%s/uploads?type=%s", BASE_URL, fileType)

	// ===== 1. Запрашиваем URL для загрузки =====
	token := maxBotToken
	req, err := http.NewRequest(http.MethodPost, url, nil)
	if err != nil {
		return "", fmt.Errorf("create upload-url request: %w", err)
	}
	req.Header.Set("Authorization", token)

	resp, err := getHTTPClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch upload url: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("fetch upload url: status %d, body %s", resp.StatusCode, body)
	}

	var data UploadResponse
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return "", fmt.Errorf("decode upload-url response: %w", err)
	}
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")
	slog.

		// ===== 2. Загружаем файл через multipart =====
		Debug("legacy diagnostic suppressed to protect sensitive data")

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)

	// В JS form.append('data', blob, file_name) автоматически ставит MIME блоба.
	// В Go CreateFormFile ставит application/octet-stream, поэтому делаем вручную,
	// чтобы MIME совпадал с mimeType.
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition",
		fmt.Sprintf(`form-data; name="data"; filename="%s"`, escapeQuotes(fileName)))
	header.Set("Content-Type", mimeType)

	part, err := writer.CreatePart(header)
	if err != nil {
		return "", fmt.Errorf("create form part: %w", err)
	}
	if _, err := part.Write(fileBuffer); err != nil {
		return "", fmt.Errorf("write file to form: %w", err)
	}
	if err := writer.Close(); err != nil {
		return "", fmt.Errorf("close multipart writer: %w", err)
	}

	uploadReq, err := http.NewRequest(http.MethodPost, data.URL, &buf)
	if err != nil {
		return "", fmt.Errorf("create upload request: %w", err)
	}
	uploadReq.Header.Set("Content-Type", writer.FormDataContentType())
	uploadReq.Header.Set("Authorization", token)

	uploadResp, err := getHTTPClient().Do(uploadReq)
	if err != nil {
		return "", fmt.Errorf("upload file: %w", err)
	}
	defer uploadResp.Body.Close()

	body, err := io.ReadAll(uploadResp.Body)
	if err != nil {
		return "", fmt.Errorf("read upload response: %w", err)
	}
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	// ===== 3. Извлекаем token_id =====
	tokenID := data.Token

	if tokenID == "" {
		if fileType == "image" {
			// В JS: JSON.stringify(resp.photos) → regex по {"token": "..."}
			var respJSON map[string]any
			if err := json.Unmarshal(body, &respJSON); err != nil {
				return "", fmt.Errorf("decode image response: %w", err)
			}
			photosJSON, err := json.Marshal(respJSON["photos"])
			if err != nil {
				return "", fmt.Errorf("marshal photos: %w", err)
			}

			re := regexp.MustCompile(`\{"token":\s*"([^"]+)"\}`)
			match := re.FindSubmatch(photosJSON)
			if len(match) < 2 {
				return "", fmt.Errorf("token not found in image response")
			}
			tokenID = string(match[1])
		} else {
			var respJSON struct {
				Token string `json:"token"`
			}
			if err := json.Unmarshal(body, &respJSON); err != nil {
				return "", fmt.Errorf("decode response: %w", err)
			}
			tokenID = respJSON.Token
		}
	}
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	return tokenID, nil
}

// escapeQuotes экранирует кавычки в имени файла для Content-Disposition.
func escapeQuotes(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

func UploadFile(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	// Ограничиваем размер формы, например 32 МБ.
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"file":    "Ошибка парсинга формы",
		}, http.StatusBadRequest)
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"file":    "Нет файла",
		}, http.StatusBadRequest)
		return
	}
	defer file.Close()

	buf, err := io.ReadAll(file)
	if err != nil {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"file":    "Ошибка чтения файла",
		}, http.StatusBadRequest)
		return
	}

	mimeType := header.Header.Get("Content-Type")
	if mimeType == "" {
		mimeType = http.DetectContentType(buf)
	}

	fileName := header.Filename
	fileSize := int64(len(buf))
	fileType := util.GetFileTypeFromMime(mimeType)
	slog. // экспортируй функцию в uploader
		Debug("legacy diagnostic suppressed to protect sensitive data")

	// ===== МЕСТО ДЛЯ РАБОТЫ С БД =====
	// Проверяем, есть ли уже такой файл в temp_storage.
	// tokens, err := database.GetTokensFromTempStorage(fileName, fileSize, fileType)
	tokens, err := database.GetTokensFromTempStorage([]string{fileName}, []int64{fileSize}, []string{fileType})
	if err != nil {
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		util.WriteJSON(w, map[string]any{
			"success": false,
			"file":    "Ошибка проверки temp_storage",
		}, http.StatusInternalServerError)
		return
	}
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	if len(tokens) > 0 {
		// Файл уже загружали — переиспользуем.
		util.WriteJSON(w, map[string]any{
			"success": true,
			"file":    "Уже загружен",
		}, http.StatusOK)
		return
	}

	fileID, err := UploadToMax(buf, fileName, mimeType)
	if err != nil {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"file":    "Ошибка отправки в MAX",
		}, http.StatusInternalServerError)
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		return
	}
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	if fileID == "" {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"file":    "Данный тип файла не поддерживается",
		}, http.StatusOK)
		return
	}

	if err := database.AddTempStorage(fileName, fileSize, fileID, fileType); err != nil {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"file":    "Ошибка записи в temp_storage",
		}, http.StatusInternalServerError)
		return
	}
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	util.WriteJSON(w, map[string]any{
		"success": true,
		"file":    "Отправлено",
	}, http.StatusOK)
}

func oneMessageToMax(data map[string]interface{}, chatID string) (map[string]interface{}, error) {

	url := fmt.Sprintf("%s/messages?chat_id=%s", BASE_URL, chatID)

	// Кодируем данные в JSON
	jsonData, err := json.Marshal(data)
	if err != nil {
		return map[string]any{
			"success": false,
			"error":   fmt.Sprintf("ошибка кодирования JSON: %v", err),
		}, fmt.Errorf("ошибка кодирования JSON: %v", err)
	}

	// Создаём запрос
	req, err := http.NewRequest("POST", url, bytes.NewBuffer(jsonData))
	if err != nil {
		return map[string]any{
			"success": false,
			"error":   fmt.Sprintf("ошибка создания запроса: %v", err),
		}, fmt.Errorf("ошибка создания запроса: %v", err)
	}

	token := maxBotToken
	req.Header.Set("Authorization", token)
	req.Header.Set("Content-Type", "application/json")

	// Отправляем запрос
	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return map[string]any{
			"success": false,
			"error":   fmt.Sprintf("ошибка запроса: %v", err),
		}, fmt.Errorf("ошибка запроса: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return map[string]any{
			"success": false,
			"error":   fmt.Sprint("Cтатус отправки: ", resp.StatusCode),
		}, nil
	}
	// Читаем тело ответа
	body, _ := io.ReadAll(resp.Body)

	var maxResp MaxResponse
	if err := json.Unmarshal(body, &maxResp); err != nil {
		return map[string]any{
			"success": false,
			"error":   fmt.Sprintf("ошибка парсинга ответа: %v", err),
		}, fmt.Errorf("ошибка парсинга ответа: %v", err)
	}

	// Парсим ответ

	return map[string]any{
		"success": true,
		"message": "Отправлено",
		"mid":     maxResp.Message.Body.Mid,
	}, nil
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

// SendBroadcast — общая логика рассылки. Используется и HTTP-хендлером,
// и планировщиком. Возвращает готовый ответ для клиента.
//
// Если taskID пустой — SSE-события не публикуются.
func SendBroadcast(userID int64, text string, chatIDs, names []string, sizes []int64, types []string, customTokens []string, taskName string, delayMs int) (map[string]any, int) {
	var data map[string]interface{}
	var tokens []string
	sendSuccess := false
	sendError := false

	if len(sizes) != 0 && len(names) != 0 && len(types) != 0 {
		if len(customTokens) > 0 {
			tokens = customTokens
		} else {
			var err error
			tokens, err = database.GetTokensFromTempStorage(names, sizes, types)
			if err != nil {
				return map[string]any{
					"success": false,
					"error":   "Ошибка получения токенов из temp_storage",
				}, http.StatusInternalServerError
			}
			if len(tokens) < len(types) {
				return map[string]any{
					"success": false,
					"error":   "Не найдены токены для части вложений",
				}, http.StatusBadRequest
			}
		}

		attachments := []map[string]interface{}{}
		for i, token := range tokens {
			attachments = append(attachments, map[string]interface{}{
				"type": types[i],
				"payload": map[string]interface{}{
					"token": token,
				},
			})
		}

		data = map[string]interface{}{
			"text":        text,
			"attachments": attachments,
		}
	} else {
		data = map[string]interface{}{
			"text": text,
		}
	}

	data["format"] = "markdown"

	var status []map[string]interface{}
	var midArray []string
	total := len(chatIDs)

	for i, chatID := range chatIDs {
		sendRes, err := oneMessageToMax(data, chatID)

		if err == nil {
			if ok, _ := sendRes["success"].(bool); ok {
				sendSuccess = true
				if mid, ok := sendRes["mid"].(string); ok {
					midArray = append(midArray, mid)
				}
				delete(sendRes, "mid")
			} else {
				sendError = true
			}
		} else {
			sendError = true
		}

		sendRes["chatid"] = chatID
		status = append(status, sendRes)

		if userID != 0 {
			msg := fmt.Sprintf("Отправка: %d из %d", i+1, total)
			if taskName == "schedule" {
				msg = fmt.Sprintf("Запланированная: %d из %d", i+1, total)
			}
			progress.Default.Publish(userID, progress.Event{
				Type:    "progress",
				Task:    taskName,
				Current: i + 1,
				Total:   total,
				Message: msg,
			})
		}

		if delayMs < 700 {
			delayMs = 700
		}
		time.Sleep(time.Duration(delayMs) * time.Millisecond)
	}

	respToClient := map[string]interface{}{}

	attFlag := 0
	if len(tokens) > 0 {
		attFlag = 1
	}

	if sendSuccess && !sendError {
		respToClient["success"] = true
		respToClient["status"] = status

		if len(names) > 0 && len(sizes) > 0 && len(types) > 0 {
			if err := database.CleanTempStorage(); err != nil {
				respToClient["cleantemp"] = false
			} else {
				respToClient["cleantemp"] = true
			}
		} else {
			respToClient["cleantemp"] = true
		}

		_, err := database.AddNewMessagesInf(midArray, text, names, sizes, tokens, types, attFlag)
		if err != nil {
			respToClient["add"] = false
			slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		} else {
			respToClient["add"] = true
			slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		}

		if userID != 0 {
			progress.Default.Publish(userID, progress.Event{
				Type: "done", Task: taskName, Current: total, Total: total,
				Message: "Все сообщения отправлены",
			})
		}

	} else if sendSuccess && sendError {
		respToClient["success"] = false
		respToClient["error"] = fmt.Sprintf("%d сообщений не отправлены", total-len(midArray))
		respToClient["status"] = status
		respToClient["cleantemp"] = false

		_, err := database.AddNewMessagesInf(midArray, text, names, sizes, tokens, types, attFlag)
		if err != nil {
			respToClient["add"] = false
			slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		} else {
			respToClient["add"] = true
			slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		}

		if userID != 0 {
			progress.Default.Publish(userID, progress.Event{
				Type: "done", Task: taskName, Current: total, Total: total,
				Message: fmt.Sprintf("%d сообщений не отправлено", total-len(midArray)),
			})
		}

	} else {
		respToClient["success"] = false
		respToClient["error"] = "Сообщения не отправлены"
		respToClient["status"] = status
		respToClient["cleantemp"] = false
		respToClient["add"] = false

		if userID != 0 {
			progress.Default.Publish(userID, progress.Event{
				Type: "error", Task: taskName, Current: total, Total: total,
				Message: "Сообщения не отправлены",
			})
		}
	}

	return respToClient, http.StatusOK
}

func SendMessages(w http.ResponseWriter, r *http.Request) {
	// Структура для чтения JSON из тела запроса
	var reqBody struct {
		Text   string   `json:"text"`
		ChatID []string `json:"chatid"`
		Names  []string `json:"names"`
		Sizes  []int64  `json:"sizes"`
		Types  []string `json:"types"`
		Delay  int      `json:"delay"`
	}

	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": err.Error()}, http.StatusBadRequest)
		return
	}
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	if len(reqBody.ChatID) == 0 || reqBody.Text == "" {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "Нет chatID или text",
		}, http.StatusBadRequest)
		return
	}

	user, _ := auth.UserFromContext(r.Context())
	resp, status := SendBroadcast(user.ID, reqBody.Text, reqBody.ChatID, reqBody.Names, reqBody.Sizes, reqBody.Types, nil, "send", reqBody.Delay)
	util.WriteJSON(w, resp, status)
}

// ScheduleMessages — POST /api/schedule-message.
// Сохраняет рассылку в очередь, не отправляя её сейчас.
func ScheduleMessages(w http.ResponseWriter, r *http.Request) {
	var reqBody struct {
		Text        string   `json:"text"`
		ChatID      []string `json:"chatid"`
		Names       []string `json:"names"`
		Sizes       []int64  `json:"sizes"`
		Types       []string `json:"types"`
		ScheduledAt string   `json:"scheduled_at"`
		Delay       int      `json:"delay"`
	}

	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": err.Error()}, http.StatusBadRequest)
		return
	}

	if len(reqBody.ChatID) == 0 || reqBody.Text == "" {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Нет chatID или text"}, http.StatusBadRequest)
		return
	}

	if reqBody.ScheduledAt == "" {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не указана дата и время"}, http.StatusBadRequest)
		return
	}

	t, err := time.ParseInLocation("2006-01-02T15:04", reqBody.ScheduledAt, time.Local)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Неверный формат даты/времени"}, http.StatusBadRequest)
		return
	}

	if t.Before(time.Now()) {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Указанное время уже прошло"}, http.StatusBadRequest)
		return
	}

	user, _ := auth.UserFromContext(r.Context())

	var tokens []string
	if len(reqBody.Names) > 0 && len(reqBody.Sizes) > 0 && len(reqBody.Types) > 0 {
		var err error
		tokens, err = database.GetTokensFromTempStorage(reqBody.Names, reqBody.Sizes, reqBody.Types)
		if err != nil {
			util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка получения токенов: " + err.Error()}, http.StatusInternalServerError)
			return
		}
		if len(tokens) < len(reqBody.Types) {
			util.WriteJSON(w, map[string]any{"success": false, "error": "Не найдены токены для части вложений"}, http.StatusBadRequest)
			return
		}
	}

	// Собираем payload
	payload := map[string]any{
		"text":   reqBody.Text,
		"chatid": reqBody.ChatID,
		"names":  reqBody.Names,
		"sizes":  reqBody.Sizes,
		"types":  reqBody.Types,
		"tokens": tokens,
		"delay":  reqBody.Delay,
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка сборки payload"}, http.StatusInternalServerError)
		return
	}

	id, err := database.AddScheduledMessage(user.ID, t.Format("2006-01-02 15:04:05"), string(payloadJSON))
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка БД: " + err.Error()}, http.StatusInternalServerError)
		return
	}

	util.WriteJSON(w, map[string]any{
		"success":      true,
		"id":           id,
		"scheduled_at": t.Format("2006-01-02 15:04:05"),
		"count":        len(reqBody.ChatID),
	}, http.StatusOK)
}

// GetScheduledList — POST /db/get_scheduled. Возвращает список задач для UI.
func GetScheduledList(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не авторизован"}, http.StatusUnauthorized)
		return
	}
	list, err := database.GetScheduledMessages(user.ID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": err.Error()}, http.StatusInternalServerError)
		return
	}
	util.WriteJSON(w, map[string]any{"success": true, "scheduled": list}, http.StatusOK)
}

// DeleteScheduled — POST /db/delete_scheduled. Удаляет pending/error задачу по id.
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
		util.WriteJSON(w, map[string]any{"success": false, "error": err.Error()}, http.StatusBadRequest)
		return
	}
	if reqBody.ID == 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Нет id"}, http.StatusBadRequest)
		return
	}

	deleted, err := database.DeleteScheduledMessage(reqBody.ID, user.ID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": err.Error()}, http.StatusInternalServerError)
		return
	}
	if deleted == 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Задача не найдена или уже отправляется"}, http.StatusOK)
		return
	}
	util.WriteJSON(w, map[string]any{"success": true}, http.StatusOK)
}

// EditMessages — редактирует сообщение по unic_id во всех чатах,
// где оно было отправлено (по всем mid из all_messages).
func EditMessages(w http.ResponseWriter, r *http.Request) {
	var reqBody struct {
		Text       string   `json:"text"`
		UnicID     int64    `json:"unic_id"`
		Names      []string `json:"names"`
		Sizes      []int64  `json:"sizes"`
		Types      []string `json:"types"`
		FileUnicID []int64  `json:"file_unic_id"`
	}

	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": err.Error()}, http.StatusBadRequest)
		return
	}

	user, _ := auth.UserFromContext(r.Context())
	text := reqBody.Text
	unicID := reqBody.UnicID
	names := reqBody.Names
	sizes := reqBody.Sizes
	types := reqBody.Types
	fileUnicIDs := reqBody.FileUnicID
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	if unicID == 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Нет unic_ID"}, http.StatusBadRequest)
		return
	}

	// ===== Переменные, как в JS =====
	var newTokens []string
	var newNames []string
	var newSizes []int64
	var newTypes []string
	var oldTokens []string

	var data map[string]interface{}
	sendSuccess := false
	sendError := false
	sendErrorCount := 0

	hasAttachments := len(sizes) > 0 && len(names) > 0 && len(types) > 0 && len(fileUnicIDs) > 0

	if hasAttachments {
		attachments := []map[string]interface{}{}

		for i, typeOne := range types {
			var token string

			if i < len(fileUnicIDs) && fileUnicIDs[i] != 0 {
				// Старое вложение — берём токен из attachments
				t, err := database.GetTokenFromAttachments(names[i], sizes[i], typeOne, fileUnicIDs[i])
				if err != nil {
					slog.Debug("legacy diagnostic suppressed to protect sensitive data")

					util.WriteJSON(w, map[string]any{
						"success": false,
						"error":   "Ошибка получения токена из attachments",
					}, http.StatusInternalServerError)
					return
				}
				token = t
				oldTokens = append(oldTokens, token)
			} else {
				// Новое вложение — берём токен из temp_storage
				tokens, err := database.GetTokensFromTempStorage(
					[]string{names[i]}, []int64{sizes[i]}, []string{typeOne},
				)
				if err != nil || len(tokens) == 0 {
					slog.Debug("legacy diagnostic suppressed to protect sensitive data")

					util.WriteJSON(w, map[string]any{
						"success": false,
						"error":   "Ошибка получения токена из temp_storage",
					}, http.StatusInternalServerError)
					return
				}
				token = tokens[0]
				newTokens = append(newTokens, token)
				newNames = append(newNames, names[i])
				newSizes = append(newSizes, sizes[i])
				newTypes = append(newTypes, typeOne)
			}

			attachments = append(attachments, map[string]interface{}{
				"type": typeOne,
				"payload": map[string]interface{}{
					"token": token,
				},
			})
		}
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		data = map[string]interface{}{
			"text":        text,
			"attachments": attachments,
		}
	} else {
		data = map[string]interface{}{
			"text":        text,
			"attachments": []map[string]interface{}{},
		}
	}

	data["format"] = "markdown"
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	// ===== Получаем все mid по unic_id =====
	status := []map[string]interface{}{}
	messagesIDs, err := database.GetMidFromAllMessages(unicID)
	if err != nil {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   fmt.Sprintf("Ошибка получения mid: %v", err),
		}, http.StatusInternalServerError)
		return
	}

	// JSON для тела запроса — кодируем один раз, а не в каждой итерации
	jsonData, err := json.Marshal(data)
	if err != nil {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   fmt.Sprintf("ошибка кодирования JSON: %v", err),
		}, http.StatusInternalServerError)
		return
	}

	token := maxBotToken
	total := len(messagesIDs)

	// ===== Цикл по всем mid: редактируем каждое =====
	for i, id := range messagesIDs {
		url := fmt.Sprintf("%s/messages?message_id=%s", BASE_URL, id)

		req, err := http.NewRequest(http.MethodPut, url, bytes.NewBuffer(jsonData))
		if err != nil {
			sendRes := map[string]interface{}{
				"success": false,
				"error":   fmt.Sprintf("ошибка создания запроса: %v", err),
			}
			sendError = true
			sendErrorCount++
			sendRes["messages"] = id
			status = append(status, sendRes)

			if user.ID != 0 {
				progress.Default.Publish(user.ID, progress.Event{
					Type: "progress", Task: "edit", Current: i + 1, Total: total,
					Message: fmt.Sprintf("Редактирование: %d из %d", i+1, total),
				})
			}
			time.Sleep(700 * time.Millisecond)
			continue
		}

		req.Header.Set("Authorization", token)
		req.Header.Set("Content-Type", "application/json")

		resp, err := getHTTPClient().Do(req)
		if err != nil {
			sendRes := map[string]interface{}{
				"success": false,
				"error":   fmt.Sprintf("ошибка запроса: %v", err),
			}
			sendError = true
			sendErrorCount++
			sendRes["messages"] = id
			status = append(status, sendRes)

			if user.ID != 0 {
				progress.Default.Publish(user.ID, progress.Event{
					Type: "progress", Task: "edit", Current: i + 1, Total: total,
					Message: fmt.Sprintf("Редактирование: %d из %d", i+1, total),
				})
			}
			time.Sleep(700 * time.Millisecond)
			continue
		}

		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		var sendRes map[string]interface{}
		if resp.StatusCode != http.StatusOK {
			// Пытаемся разобрать JSON ошибки
			var errResp struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal(body, &errResp)

			errMsg := errResp.Message
			if errMsg == "" {
				errMsg = fmt.Sprintf("Ошибка %d", resp.StatusCode)
			}

			sendRes = map[string]interface{}{
				"success": false,
				"error":   errMsg,
			}
			sendError = true
			sendErrorCount++
		} else {
			sendRes = map[string]interface{}{
				"success": true,
				"message": "Отредактировано",
			}
			sendSuccess = true
		}
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		sendRes["messages"] = id
		status = append(status, sendRes)

		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "progress", Task: "edit", Current: i + 1, Total: total,
				Message: fmt.Sprintf("Редактирование: %d из %d", i+1, total),
			})
		}

		time.Sleep(700 * time.Millisecond)
	}

	// ===== Формируем ответ =====
	respToClient := map[string]interface{}{}
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	// Флаг вложений: 0 — если их нет, 1 — если есть.
	// Аналог data.attachments.length === 0 ? 0 : 1
	attFlag := 0
	if len(newTokens) > 0 || len(oldTokens) > 0 {
		attFlag = 1
	}

	if sendSuccess && !sendError {
		respToClient["success"] = true
		respToClient["status"] = status

		if err := database.UpdateUnicMessage(text, attFlag, unicID); err != nil {
			slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		}
		if err := database.NotDeleteOldAttachments(oldTokens, unicID); err != nil {
			slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		}
		if len(newTokens) > 0 {
			if err := database.AddNewAttachments(newTokens, newNames, newSizes, newTypes, unicID); err != nil {
				slog.Debug("legacy diagnostic suppressed to protect sensitive data")

			}
		}
		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "done", Task: "edit", Current: total, Total: total,
				Message: "Все сообщения отредактированы",
			})
		}
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	} else if sendSuccess && sendError {
		respToClient["success"] = false
		respToClient["error"] = fmt.Sprintf("%d сообщений не отредактированы", sendErrorCount)
		respToClient["status"] = status

		if err := database.UpdateUnicMessage(text, attFlag, unicID); err != nil {
			slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		}
		if err := database.NotDeleteOldAttachments(oldTokens, unicID); err != nil {
			slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		}
		if len(newTokens) > 0 {
			if err := database.AddNewAttachments(newTokens, newNames, newSizes, newTypes, unicID); err != nil {
				slog.Debug("legacy diagnostic suppressed to protect sensitive data")

			}
		}
		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "done", Task: "edit", Current: total, Total: total,
				Message: "Частично отредактировано",
			})
		}
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	} else {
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
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	util.WriteJSON(w, respToClient, http.StatusOK)
}

// DeleteMessages — удаляет сообщение по unic_id во всех чатах,
// где оно было отправлено (по всем mid из all_messages).
func DeleteMessages(w http.ResponseWriter, r *http.Request) {
	var reqBody struct {
		UnicID int64 `json:"unic_id"`
	}

	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": err.Error()}, http.StatusBadRequest)
		return
	}

	user, _ := auth.UserFromContext(r.Context())
	unicID := reqBody.UnicID
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	if unicID == 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Нет unic_ID"}, http.StatusBadRequest)
		return
	}

	// ===== Переменные, как в JS =====
	delitMessages := []string{} // mid, которые успешно удалены
	status := []map[string]interface{}{}
	sendSuccess := false
	sendError := false

	// ===== Получаем все mid по unic_id =====
	messagesIDs, err := database.GetMidFromAllMessages(unicID)
	if err != nil {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   fmt.Sprintf("Ошибка получения mid: %v", err),
		}, http.StatusInternalServerError)
		return
	}

	token := maxBotToken
	total := len(messagesIDs)

	// ===== Цикл по всем mid: удаляем каждое =====
	for i, id := range messagesIDs {
		url := fmt.Sprintf("%s/messages?message_id=%s", BASE_URL, id)

		req, err := http.NewRequest(http.MethodDelete, url, nil)
		if err != nil {
			sendRes := map[string]interface{}{
				"success": false,
				"error":   fmt.Sprintf("ошибка создания запроса: %v", err),
			}
			sendError = true
			sendRes["messages"] = id
			status = append(status, sendRes)

			if user.ID != 0 {
				progress.Default.Publish(user.ID, progress.Event{
					Type: "progress", Task: "delete", Current: i + 1, Total: total,
					Message: fmt.Sprintf("Удаление: %d из %d", i+1, total),
				})
			}
			time.Sleep(700 * time.Millisecond)
			continue
		}

		req.Header.Set("Authorization", token)

		resp, err := getHTTPClient().Do(req)
		if err != nil {
			sendRes := map[string]interface{}{
				"success": false,
				"error":   fmt.Sprintf("ошибка запроса: %v", err),
			}
			sendError = true
			sendRes["messages"] = id
			status = append(status, sendRes)

			if user.ID != 0 {
				progress.Default.Publish(user.ID, progress.Event{
					Type: "progress", Task: "delete", Current: i + 1, Total: total,
					Message: fmt.Sprintf("Удаление: %d из %d", i+1, total),
				})
			}
			time.Sleep(700 * time.Millisecond)
			continue
		}

		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		var sendRes map[string]interface{}
		if resp.StatusCode != http.StatusOK {
			// Пытаемся разобрать JSON ошибки — как в JS err.message
			var errResp struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal(body, &errResp)

			errMsg := errResp.Message
			if errMsg == "" {
				errMsg = fmt.Sprintf("Ошибка %d", resp.StatusCode)
			}

			sendRes = map[string]interface{}{
				"success": false,
				"error":   errMsg,
			}
			sendError = true
		} else {
			sendRes = map[string]interface{}{
				"success": true,
				"message": "Удалено",
			}
			sendSuccess = true
			delitMessages = append(delitMessages, id)
		}
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		sendRes["messages"] = id
		status = append(status, sendRes)

		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "progress", Task: "delete", Current: i + 1, Total: total,
				Message: fmt.Sprintf("Удаление: %d из %d", i+1, total),
			})
		}
		time.Sleep(700 * time.Millisecond)
	}

	// ===== Формируем ответ =====
	respToClient := map[string]interface{}{}
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	if sendSuccess && !sendError {
		respToClient["success"] = true
		respToClient["status"] = status

		if _, err := database.DeleteMessagesInfByUnicID(unicID); err != nil {
			slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		}
		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "done", Task: "delete", Current: total, Total: total,
				Message: "Все сообщения удалены",
			})
		}
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	} else if sendSuccess && sendError {
		respToClient["success"] = false
		respToClient["error"] = fmt.Sprintf(
			"%d сообщений не удалено",
			len(messagesIDs)-len(delitMessages),
		)
		respToClient["status"] = status

		if _, err := database.DeleteAllMessages(unicID, delitMessages); err != nil {
			slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		}
		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "done", Task: "delete", Current: total, Total: total,
				Message: "Частично удалено",
			})
		}
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	} else {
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
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	util.WriteJSON(w, respToClient, http.StatusOK)
}

func GetSearch(w http.ResponseWriter, r *http.Request) {
	var reqBody struct {
		ID     string `json:"id"`
		Street string `json:"street"`
		House  string `json:"house"`
		Uk     string `json:"uk"`
	}

	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{"error": fmt.Sprintf("Ошибка декодирования запроса: %v", err)}, http.StatusBadRequest)
		return
	}

	id := reqBody.ID
	street := reqBody.Street
	house := reqBody.House
	uk := reqBody.Uk

	respToClient, err := database.GetChats(id, street, house, uk)

	if err != nil {
		util.WriteJSON(w, map[string]any{"error": fmt.Sprintf("Ошибка поиска в базе даных chats: %v", err)}, http.StatusBadRequest)
		return
	}
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	util.WriteJSON(w, map[string]any{"chats": respToClient}, http.StatusOK)
}

func GetMessages(w http.ResponseWriter, r *http.Request) {
	var reqBody map[string]any

	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{"error": fmt.Sprintf("Ошибка декодирования запроса: %v", err)}, http.StatusBadRequest)
		return
	}
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	respToClient, err := database.GetMessagesDB()
	if err != nil {
		util.WriteJSON(w, map[string]any{"error": fmt.Sprintf("Ошибка поиска в базе даных Messages: %v", err)}, http.StatusBadRequest)
		return
	}
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	util.WriteJSON(w, map[string]any{"messages": respToClient}, http.StatusOK)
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
		util.WriteJSON(w, map[string]any{"error": fmt.Sprintf("Ошибка декодирования запроса: %v", err)}, http.StatusBadRequest)
		return
	}
	chatid := reqBody.ChatID
	street := reqBody.Street
	address := reqBody.Address
	house := reqBody.House
	uk := reqBody.Uk
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	if chatid == "" || street == "" || address == "" || house == "" || uk == "" {
		util.WriteJSON(w, map[string]any{"success": false, "add": false, "error": "Не хватает всех даных"}, http.StatusBadRequest)
	} else {
		chatid_in_db, err := database.LookForChatID(chatid)
		if err != nil {
			util.WriteJSON(w, map[string]any{"error": fmt.Sprintf("Ошибка поиска в Chats: %v", err)}, http.StatusBadRequest)
			return
		}

		if chatid_in_db {
			util.WriteJSON(w, map[string]any{"success": true, "add": false}, http.StatusOK)
			slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		} else {
			if err := database.AddChat(chatid, address, street, house, uk); err != nil {
				util.WriteJSON(w, map[string]any{"error": fmt.Sprintf("Ошибка поиска в Chats: %v", err)}, http.StatusBadRequest)
			} else {
				util.WriteJSON(w, map[string]any{"success": true, "add": true}, http.StatusOK)
				slog.Debug("legacy diagnostic suppressed to protect sensitive data")

			}
		}
	}
}

// DeleteChatToDb — обработчик удаления чата из таблицы chats.
// Принимает JSON: { "chatid": "..." }
// Возвращает:
//
//	{ "success": true }                               — если чат удалён
//	{ "success": false, "error": "ID чата не найден" } — если такого chatid нет
//	{ "success": false, "error": "Нет Chat ID" }       — если chatid пустой
func DeleteChatToDb(w http.ResponseWriter, r *http.Request) {
	var reqBody struct {
		ChatID string `json:"chatid"`
	}

	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   fmt.Sprintf("Ошибка декодирования запроса: %v", err),
		}, http.StatusBadRequest)
		return
	}

	chatid := reqBody.ChatID
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	if chatid == "" {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "Нет Chat ID",
		}, http.StatusBadRequest)
		return
	}

	deleted, err := database.DeleteChat(chatid)
	if err != nil {
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "Ошибка удаления чата из базы даных",
		}, http.StatusBadRequest)
		return
	}
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	if deleted > 0 {
		util.WriteJSON(w, map[string]any{"success": true}, http.StatusOK)
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	} else {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "ID чата не найден",
		}, http.StatusOK)
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	}
}

// EditChatToDb — обработчик изменения чата в таблице chats.
// Принимает JSON: { "chatid": "...", "street": "...", "address": "...", "house": "...", "uk": "..." }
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
			"error":   fmt.Sprintf("Ошибка декодирования запроса: %v", err),
		}, http.StatusBadRequest)
		return
	}

	chatid := reqBody.ChatID
	street := reqBody.Street
	address := reqBody.Address
	house := reqBody.House
	uk := reqBody.Uk
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	if chatid == "" || street == "" || address == "" || house == "" || uk == "" {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "Не хватает всех даных",
		}, http.StatusBadRequest)
		return
	}

	changes, err := database.EditChat(chatid, street, address, house, uk)
	if err != nil {
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "Ошибка изменения чата в базе даных",
		}, http.StatusBadRequest)
		return
	}
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	if changes > 0 {
		util.WriteJSON(w, map[string]any{"success": true}, http.StatusOK)
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	} else {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "ID чата не найден",
		}, http.StatusOK)
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	}
}
