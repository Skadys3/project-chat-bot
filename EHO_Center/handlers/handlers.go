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
	"EHO_Center/util"

	"golang.org/x/crypto/bcrypt"
)

const BASE_URL = "https://platform-api2.max.ru"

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

type UploadResponse struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

func UploadToMax(fileBuffer []byte, fileName, mimeType string) (string, error) {
	fileType := util.GetFileTypeFromMime(mimeType)
	url := fmt.Sprintf("%s/uploads?type=%s", BASE_URL, fileType)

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

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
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

	tokenID := data.Token

	if tokenID == "" {
		if fileType == "image" {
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

	return tokenID, nil
}

func escapeQuotes(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

func UploadFile(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "file": "Ошибка парсинга формы"}, http.StatusBadRequest)
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "file": "Нет файла"}, http.StatusBadRequest)
		return
	}
	defer file.Close()

	buf, err := io.ReadAll(file)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "file": "Ошибка чтения файла"}, http.StatusBadRequest)
		return
	}

	mimeType := header.Header.Get("Content-Type")
	if mimeType == "" {
		mimeType = http.DetectContentType(buf)
	}

	fileName := header.Filename
	fileSize := int64(len(buf))
	fileType := util.GetFileTypeFromMime(mimeType)
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	tokens, err := database.GetTokensFromTempStorage([]string{fileName}, []int64{fileSize}, []string{fileType})
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "file": "Ошибка проверки temp_storage"}, http.StatusInternalServerError)
		return
	}
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	if len(tokens) > 0 {
		util.WriteJSON(w, map[string]any{"success": true, "file": "Уже загружен"}, http.StatusOK)
		return
	}

	fileID, err := UploadToMax(buf, fileName, mimeType)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "file": "Ошибка отправки в MAX"}, http.StatusInternalServerError)
		return
	}

	if fileID == "" {
		util.WriteJSON(w, map[string]any{"success": false, "file": "Данный тип файла не поддерживается"}, http.StatusOK)
		return
	}

	if err := database.AddTempStorage(fileName, fileSize, fileID, fileType); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "file": "Ошибка записи в temp_storage"}, http.StatusInternalServerError)
		return
	}
	slog.Debug("legacy diagnostic suppressed to protect sensitive data")

	util.WriteJSON(w, map[string]any{"success": true, "file": "Отправлено"}, http.StatusOK)
}

func oneMessageToMax(data map[string]interface{}, chatID string) (map[string]interface{}, error) {
	url := fmt.Sprintf("%s/messages?chat_id=%s", BASE_URL, chatID)
	jsonData, err := json.Marshal(data)
	if err != nil {
		return map[string]any{"success": false, "error": fmt.Sprintf("ошибка кодирования JSON: %v", err)}, err
	}

	req, err := http.NewRequest("POST", url, bytes.NewBuffer(jsonData))
	if err != nil {
		return map[string]any{"success": false, "error": fmt.Sprintf("ошибка создания запроса: %v", err)}, err
	}

	token := maxBotToken
	req.Header.Set("Authorization", token)
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return map[string]any{"success": false, "error": fmt.Sprintf("ошибка запроса: %v", err)}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return map[string]any{"success": false, "error": fmt.Sprint("Cтатус отправки: ", resp.StatusCode)}, nil
	}
	body, _ := io.ReadAll(resp.Body)

	var maxResp MaxResponse
	if err := json.Unmarshal(body, &maxResp); err != nil {
		return map[string]any{"success": false, "error": fmt.Sprintf("ошибка парсинга ответа: %v", err)}, err
	}

	return map[string]any{"success": true, "message": "Отправлено", "mid": maxResp.Message.Body.Mid}, nil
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

// SendBroadcast — общая логика рассылки.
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
				return map[string]any{"success": false, "error": "Ошибка получения токенов из temp_storage"}, http.StatusInternalServerError
			}
			if len(tokens) < len(types) {
				return map[string]any{"success": false, "error": "Не найдены токены для части вложений"}, http.StatusBadRequest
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

		if delayMs > 0 {
			time.Sleep(time.Duration(delayMs) * time.Millisecond)
		}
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
			if err := database.CleanTempFiles(names, sizes, types); err != nil {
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

		if len(names) > 0 && len(sizes) > 0 && len(types) > 0 {
			if err := database.CleanTempFiles(names, sizes, types); err != nil {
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

	if len(reqBody.ChatID) == 0 || reqBody.Text == "" {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Нет chatID или text"}, http.StatusBadRequest)
		return
	}

	user, _ := auth.UserFromContext(r.Context())
	resp, status := SendBroadcast(user.ID, reqBody.Text, reqBody.ChatID, reqBody.Names, reqBody.Sizes, reqBody.Types, nil, "send", reqBody.Delay)
	util.WriteJSON(w, resp, status)
}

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

// ============================ РЕДАКТИРОВАНИЕ И УДАЛЕНИЕ ============================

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

	if unicID == 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Нет unic_ID"}, http.StatusBadRequest)
		return
	}

	var newTokens, newNames, newTypes, oldTokens []string
	var newSizes []int64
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
				t, err := database.GetTokenFromAttachments(names[i], sizes[i], typeOne, fileUnicIDs[i])
				if err != nil {
					util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка получения токена из attachments"}, http.StatusInternalServerError)
					return
				}
				token = t
				oldTokens = append(oldTokens, token)
			} else {
				tokens, err := database.GetTokensFromTempStorage([]string{names[i]}, []int64{sizes[i]}, []string{typeOne})
				if err != nil || len(tokens) == 0 {
					util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка получения токена из temp_storage"}, http.StatusInternalServerError)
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
		data = map[string]interface{}{"text": text, "attachments": attachments}
	} else {
		data = map[string]interface{}{"text": text, "attachments": []map[string]interface{}{}}
	}

	data["format"] = "markdown"

	status := []map[string]interface{}{}
	messagesIDs, err := database.GetMidFromAllMessages(unicID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": fmt.Sprintf("Ошибка получения mid: %v", err)}, http.StatusInternalServerError)
		return
	}

	jsonData, err := json.Marshal(data)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": fmt.Sprintf("ошибка кодирования JSON: %v", err)}, http.StatusInternalServerError)
		return
	}

	token := maxBotToken
	total := len(messagesIDs)

	for i, id := range messagesIDs {
		url := fmt.Sprintf("%s/messages?message_id=%s", BASE_URL, id)

		req, err := http.NewRequest(http.MethodPut, url, bytes.NewBuffer(jsonData))
		if err != nil {
			sendRes := map[string]interface{}{"success": false, "error": fmt.Sprintf("ошибка создания запроса: %v", err)}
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
			sendRes := map[string]interface{}{"success": false, "error": fmt.Sprintf("ошибка запроса: %v", err)}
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

		var sendRes map[string]interface{}
		if resp.StatusCode != http.StatusOK {
			var errResp struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal(body, &errResp)
			errMsg := errResp.Message
			if errMsg == "" {
				errMsg = fmt.Sprintf("Ошибка %d", resp.StatusCode)
			}
			sendRes = map[string]interface{}{"success": false, "error": errMsg}
			sendError = true
			sendErrorCount++
		} else {
			sendRes = map[string]interface{}{"success": true, "message": "Отредактировано"}
			sendSuccess = true
		}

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

	respToClient := map[string]interface{}{}
	attFlag := 0
	if len(newTokens) > 0 || len(oldTokens) > 0 {
		attFlag = 1
	}

	if sendSuccess && !sendError {
		respToClient["success"] = true
		respToClient["status"] = status
		database.UpdateUnicMessage(text, attFlag, unicID)
		database.NotDeleteOldAttachments(oldTokens, unicID)
		if len(newTokens) > 0 {
			database.AddNewAttachments(newTokens, newNames, newSizes, newTypes, unicID)
		}
		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "done", Task: "edit", Current: total, Total: total,
				Message: "Все сообщения отредактированы",
			})
		}
	} else if sendSuccess && sendError {
		respToClient["success"] = false
		respToClient["error"] = fmt.Sprintf("%d сообщений не отредактированы", sendErrorCount)
		respToClient["status"] = status
		database.UpdateUnicMessage(text, attFlag, unicID)
		database.NotDeleteOldAttachments(oldTokens, unicID)
		if len(newTokens) > 0 {
			database.AddNewAttachments(newTokens, newNames, newSizes, newTypes, unicID)
		}
		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "done", Task: "edit", Current: total, Total: total,
				Message: "Частично отредактировано",
			})
		}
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

	util.WriteJSON(w, respToClient, http.StatusOK)
}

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

	if unicID == 0 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Нет unic_ID"}, http.StatusBadRequest)
		return
	}

	delitMessages := []string{}
	status := []map[string]interface{}{}
	sendSuccess := false
	sendError := false

	messagesIDs, err := database.GetMidFromAllMessages(unicID)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": fmt.Sprintf("Ошибка получения mid: %v", err)}, http.StatusInternalServerError)
		return
	}

	token := maxBotToken
	total := len(messagesIDs)

	for i, id := range messagesIDs {
		url := fmt.Sprintf("%s/messages?message_id=%s", BASE_URL, id)

		req, err := http.NewRequest(http.MethodDelete, url, nil)
		if err != nil {
			sendRes := map[string]interface{}{"success": false, "error": fmt.Sprintf("ошибка создания запроса: %v", err)}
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
			sendRes := map[string]interface{}{"success": false, "error": fmt.Sprintf("ошибка запроса: %v", err)}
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

		var sendRes map[string]interface{}
		if resp.StatusCode != http.StatusOK {
			var errResp struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal(body, &errResp)
			errMsg := errResp.Message
			if errMsg == "" {
				errMsg = fmt.Sprintf("Ошибка %d", resp.StatusCode)
			}
			sendRes = map[string]interface{}{"success": false, "error": errMsg}
			sendError = true
		} else {
			sendRes = map[string]interface{}{"success": true, "message": "Удалено"}
			sendSuccess = true
			delitMessages = append(delitMessages, id)
		}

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

	respToClient := map[string]interface{}{}
	if sendSuccess && !sendError {
		respToClient["success"] = true
		respToClient["status"] = status
		database.DeleteMessagesInfByUnicID(unicID)
		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "done", Task: "delete", Current: total, Total: total,
				Message: "Все сообщения удалены",
			})
		}
	} else if sendSuccess && sendError {
		respToClient["success"] = false
		respToClient["error"] = fmt.Sprintf("%d сообщений не удалено", len(messagesIDs)-len(delitMessages))
		respToClient["status"] = status
		database.DeleteAllMessages(unicID, delitMessages)
		if user.ID != 0 {
			progress.Default.Publish(user.ID, progress.Event{
				Type: "done", Task: "delete", Current: total, Total: total,
				Message: "Частично удалено",
			})
		}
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

	util.WriteJSON(w, respToClient, http.StatusOK)
}

// ============================ ЧАТЫ ============================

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

	respToClient, err := database.GetChats(reqBody.ID, reqBody.Street, reqBody.House, reqBody.Uk)
	if err != nil {
		util.WriteJSON(w, map[string]any{"error": fmt.Sprintf("Ошибка поиска в базе даных chats: %v", err)}, http.StatusBadRequest)
		return
	}

	util.WriteJSON(w, map[string]any{"chats": respToClient}, http.StatusOK)
}

func GetMessages(w http.ResponseWriter, r *http.Request) {
	respToClient, err := database.GetMessagesDB()
	if err != nil {
		util.WriteJSON(w, map[string]any{"error": fmt.Sprintf("Ошибка поиска в базе даных Messages: %v", err)}, http.StatusBadRequest)
		return
	}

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

	if reqBody.ChatID == "" || reqBody.Street == "" || reqBody.Address == "" || reqBody.House == "" || reqBody.Uk == "" {
		util.WriteJSON(w, map[string]any{"success": false, "add": false, "error": "Не хватает всех даных"}, http.StatusBadRequest)
	} else {
		chatid_in_db, err := database.LookForChatID(reqBody.ChatID)
		if err != nil {
			util.WriteJSON(w, map[string]any{"error": fmt.Sprintf("Ошибка поиска в Chats: %v", err)}, http.StatusBadRequest)
			return
		}

		if chatid_in_db {
			util.WriteJSON(w, map[string]any{"success": true, "add": false}, http.StatusOK)
		} else {
			if err := database.AddChat(reqBody.ChatID, reqBody.Address, reqBody.Street, reqBody.House, reqBody.Uk); err != nil {
				util.WriteJSON(w, map[string]any{"error": fmt.Sprintf("Ошибка поиска в Chats: %v", err)}, http.StatusBadRequest)
			} else {
				util.WriteJSON(w, map[string]any{"success": true, "add": true}, http.StatusOK)
			}
		}
	}
}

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

	if reqBody.ChatID == "" {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "Нет Chat ID",
		}, http.StatusBadRequest)
		return
	}

	deleted, err := database.DeleteChat(reqBody.ChatID)
	if err != nil {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "Ошибка удаления чата из базы даных",
		}, http.StatusBadRequest)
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
			"error":   fmt.Sprintf("Ошибка декодирования запроса: %v", err),
		}, http.StatusBadRequest)
		return
	}

	if reqBody.ChatID == "" || reqBody.Street == "" || reqBody.Address == "" || reqBody.House == "" || reqBody.Uk == "" {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "Не хватает всех даных",
		}, http.StatusBadRequest)
		return
	}

	changes, err := database.EditChat(reqBody.ChatID, reqBody.Street, reqBody.Address, reqBody.House, reqBody.Uk)
	if err != nil {
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "Ошибка изменения чата в базе даных",
		}, http.StatusBadRequest)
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

// ChangePassword — обработчик смены пароля.
func ChangePassword(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не авторизован"}, http.StatusUnauthorized)
		return
	}

	var reqBody struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}

	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка чтения данных"}, http.StatusBadRequest)
		return
	}

	if reqBody.OldPassword == "" || reqBody.NewPassword == "" {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Заполните все поля"}, http.StatusBadRequest)
		return
	}

	// 1. Получаем текущий хеш из БД
	db := database.GetDB()
	var currentHash string
	if len(reqBody.NewPassword) < 8 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Новый пароль должен быть не короче 8 символов"}, http.StatusBadRequest)
		return
	}
	if reqBody.OldPassword == reqBody.NewPassword {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Новый пароль должен отличаться от текущего"}, http.StatusBadRequest)
		return
	}
	err := db.QueryRow(`SELECT password_hash FROM users WHERE id = ?`, user.ID).Scan(&currentHash)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка базы данных"}, http.StatusInternalServerError)
		return
	}

	// 2. Сверяем старый пароль
	if err := bcrypt.CompareHashAndPassword([]byte(currentHash), []byte(reqBody.OldPassword)); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Неверный текущий пароль"}, http.StatusBadRequest)
		return
	}

	// 3. Хешируем и сохраняем новый
	newHash, err := bcrypt.GenerateFromPassword([]byte(reqBody.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка шифрования"}, http.StatusInternalServerError)
		return
	}

	currentToken := ""
	if cookie, err := r.Cookie("session_token"); err == nil {
		currentToken = cookie.Value
	}
	if err := database.UpdateUserPassword(user.ID, string(newHash), currentToken); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка сохранения в БД"}, http.StatusInternalServerError)
		return
	}

	util.WriteJSON(w, map[string]any{"success": true, "message": "Пароль успешно изменен"}, http.StatusOK)
}
