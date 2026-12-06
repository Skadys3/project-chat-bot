// Package maxapi — единый клиент HTTP API мессенджера MAX.
//
// Клиент использует одно переиспользуемое HTTP-соединение с таймаутами,
// повторяет временные ошибки (429/500/502/503/504) с экспоненциальным
// backoff и jitter, уважает заголовок Retry-After и поддерживает отмену
// через context.Context. Токен бота никогда не попадает в текст ошибок.
package maxapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultBaseURL — базовый адрес платформенного API MAX.
const DefaultBaseURL = "https://platform-api2.max.ru"

// DefaultHTTPTimeout — таймаут HTTP-клиента MAX. Отдельные запросы
// дополнительно ограничены контекстом вызывающего кода.
const DefaultHTTPTimeout = 10 * time.Minute

const (
	maxAttempts    = 3
	baseRetryDelay = 500 * time.Millisecond
	maxRatePenalty = 30 * time.Second
	maxErrorBody   = 8 << 10
	maxUploadBody  = 1 << 20
)

// defaultUploadAllowedHosts — зона MAX, куда разрешено отправлять токен бота
// при загрузке вложений. Переопределяется через UPLOAD_ALLOWED_HOSTS.
var defaultUploadAllowedHosts = []string{"max.ru", "*.max.ru", "fu.oneme.ru", "iu.oneme.ru", "omub.okcdn.ru"}

// imageTokenPattern находит токен изображения в ответе /uploads.
var imageTokenPattern = regexp.MustCompile(`\{"token":\s*"([^"]+)"\}`)

// APIError описывает неуспешный HTTP-ответ MAX API.
type APIError struct {
	StatusCode int
	Body       string
}

func (e *APIError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("max api: HTTP %d", e.StatusCode)
	}
	return fmt.Sprintf("max api: HTTP %d: %s", e.StatusCode, e.Body)
}

// IsMessageNotFound сообщает, что сообщение уже отсутствует в MAX.
// TODO: MAX API отвечает 404 на операции с несуществующим mid. Если
// появится 410 или иной код, добавить его сюда и покрыть тестом.
func IsMessageNotFound(err error) bool {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode == http.StatusNotFound
	}
	return false
}

// Client — потокобезопасный клиент MAX API.
type Client struct {
	token              string
	baseURL            string
	http               *http.Client
	retryDelay         time.Duration
	limiter            *rateLimiter
	uploadAuthHosts    []string
	uploadAllowedHosts []string

	logMu        sync.Mutex
	lastRateWarn time.Time
}

// Option настраивает клиент при создании. Опции нужны интеграционным
// тестам, чтобы направить клиент на httptest.Server и ускорить повторы.
type Option func(*Client)

// WithBaseURL заменяет базовый адрес MAX API (например, на httptest.Server).
func WithBaseURL(baseURL string) Option {
	return func(c *Client) {
		if baseURL != "" {
			c.baseURL = strings.TrimRight(baseURL, "/")
		}
	}
}

// WithHTTPClient заменяет HTTP-клиент (таймауты, транспорт).
func WithHTTPClient(client *http.Client) Option {
	return func(c *Client) {
		if client != nil {
			c.http = client
		}
	}
}

// WithRetryDelay задаёт базовую задержку перед повтором. Значение 0
// отключает задержку, отрицательное — не меняет настройку.
func WithRetryDelay(delay time.Duration) Option {
	return func(c *Client) {
		if delay >= 0 {
			c.retryDelay = delay
		}
	}
}

// WithRateLimit включает общий для клиента ограничитель запросов.
// rps — средняя скорость в запросах в секунду, burst — сколько запросов
// разрешено выполнить сразу. Некорректные значения отключают ограничитель.
func WithRateLimit(rps float64, burst int) Option {
	return func(c *Client) {
		c.limiter = newRateLimiter(rps, burst)
	}
}

// WithUploadAuthHosts разрешает отправлять токен бота на дополнительные
// хосты загрузки (например, cdn.max.ru). По умолчанию токен уходит только
// на хост baseURL. Хосты задаются без схемы и порта.
func WithUploadAuthHosts(hosts ...string) Option {
	return func(c *Client) {
		for _, host := range hosts {
			if value := strings.TrimSpace(host); value != "" {
				c.uploadAuthHosts = append(c.uploadAuthHosts, value)
			}
		}
	}
}

// WithUploadAllowedHosts задаёт хосты, на которые разрешено загружать файлы.
// Поддерживаются точные имена (max.ru) и маска поддоменов (*.max.ru).
// Хост baseURL разрешён всегда; пустой список оставляет значения по умолчанию.
func WithUploadAllowedHosts(hosts ...string) Option {
	return func(c *Client) {
		cleaned := make([]string, 0, len(hosts))
		for _, host := range hosts {
			if value := strings.ToLower(strings.TrimSpace(host)); value != "" {
				cleaned = append(cleaned, value)
			}
		}
		if len(cleaned) > 0 {
			c.uploadAllowedHosts = cleaned
		}
	}
}

// extractHost возвращает host:port из того, что могло быть передано:
//   - полный URL:   "https://fu.oneme.ru/api/upload.do?sig=..." → "fu.oneme.ru"
//   - host:port:    "iu.oneme.ru:443"                           → "iu.oneme.ru"
//   - голый host:   "max.ru"                                    → "max.ru"
func extractHost(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}

	// Схема → парсим как URL целиком.
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil {
			return u.Hostname() // без порта
		}
	}

	// Схемы нет, но может быть "host:port".
	if h, _, err := net.SplitHostPort(s); err == nil {
		return strings.Trim(h, "[]")
	}

	// На случай "host/path" без схемы — отрежем всё после первого '/'.
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	return strings.Trim(s, "[]")
}

// uploadHostAllowed проверяет хост по списку точных имён и масок "*.domain".
// Маска *.max.ru покрывает только поддомены и не совпадает с самим max.ru.
func uploadHostAllowed(host string, patterns []string) bool {
	host = strings.ToLower(extractHost(host))
	slog.Info("uploadHostAllowed", "Extract host: ", host, "Paterns: ", patterns)
	for _, pattern := range patterns {
		pattern = strings.ToLower(strings.TrimSpace(pattern))
		slog.Info("uploadHostAllowed", "Patern host: ", pattern)
		switch {
		case pattern == "":
			continue
		case strings.HasPrefix(pattern, "*."):
			suffix := pattern[1:]
			if len(host) > len(suffix) && strings.HasSuffix(host, suffix) {
				return true
			}
		case pattern == host:
			return true
		}
	}
	return false
}

// New создаёт клиент. Один экземпляр используется всеми обработчиками
// и очередью рассылок.
func New(token string) *Client {
	transport, ok := http.DefaultTransport.(*http.Transport)
	if ok {
		transport = transport.Clone()
	} else {
		transport = &http.Transport{}
	}
	transport.DialContext = (&net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext
	transport.TLSHandshakeTimeout = 30 * time.Second
	transport.ResponseHeaderTimeout = 60 * time.Second
	transport.IdleConnTimeout = 90 * time.Second
	transport.ExpectContinueTimeout = 1 * time.Second
	transport.MaxIdleConns = 100
	transport.MaxIdleConnsPerHost = 20

	return &Client{
		token:              token,
		baseURL:            DefaultBaseURL,
		retryDelay:         baseRetryDelay,
		uploadAllowedHosts: append([]string(nil), defaultUploadAllowedHosts...),
		http: &http.Client{
			Transport: transport,
			Timeout:   DefaultHTTPTimeout,
		},
	}
}

// NewWithOptions создаёт клиент и применяет опции. Без опций поведение
// полностью совпадает с New.
func NewWithOptions(token string, opts ...Option) *Client {
	client := New(token)
	for _, opt := range opts {
		if opt != nil {
			opt(client)
		}
	}
	return client
}

// Message — тело сообщения в формате MAX API.
type Message struct {
	Text        string       `json:"text"`
	Attachments []Attachment `json:"attachments,omitempty"`
	Format      string       `json:"format,omitempty"`
}

// Attachment — вложение сообщения.
type Attachment struct {
	Type    string         `json:"type"`
	Payload map[string]any `json:"payload"`
}

// SendMessage отправляет сообщение в чат и возвращает mid.
func (c *Client) SendMessage(ctx context.Context, chatID string, message any) (string, error) {
	data, err := json.Marshal(message)
	if err != nil {
		return "", fmt.Errorf("encode message: %w", err)
	}
	endpoint := fmt.Sprintf("%s/messages?chat_id=%s", c.baseURL, url.QueryEscape(chatID))

	resp, err := c.do(ctx, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", c.token)
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUploadBody))
	if err != nil {
		return "", fmt.Errorf("read message response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", &APIError{StatusCode: resp.StatusCode, Body: truncateBody(body)}
	}

	var parsed struct {
		Message struct {
			Body struct {
				Mid string `json:"mid"`
			} `json:"body"`
		} `json:"message"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("decode message response: %w", err)
	}
	return parsed.Message.Body.Mid, nil
}

// EditMessage редактирует ранее отправленное сообщение.
func (c *Client) EditMessage(ctx context.Context, messageID string, message any) error {
	data, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("encode message: %w", err)
	}
	endpoint := fmt.Sprintf("%s/messages?message_id=%s", c.baseURL, url.QueryEscape(messageID))

	resp, err := c.do(ctx, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPut, endpoint, bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", c.token)
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if resp.StatusCode != http.StatusOK {
		return &APIError{StatusCode: resp.StatusCode, Body: truncateBody(body)}
	}
	return nil
}

// DeleteMessage удаляет ранее отправленное сообщение.
func (c *Client) DeleteMessage(ctx context.Context, messageID string) error {
	endpoint := fmt.Sprintf("%s/messages?message_id=%s", c.baseURL, url.QueryEscape(messageID))

	resp, err := c.do(ctx, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodDelete, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", c.token)
		return req, nil
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if resp.StatusCode != http.StatusOK {
		return &APIError{StatusCode: resp.StatusCode, Body: truncateBody(body)}
	}
	return nil
}

// uploadURLAllowed проверяет адрес загрузки из ответа MAX. Разрешён хост
// API при совпадении схемы с baseURL, либо HTTPS-хост из UPLOAD_ALLOWED_HOSTS
// (по умолчанию max.ru / *.max.ru). HTTP для хоста API допустим только если
// сам baseURL http (локальные тесты); иначе возможна утечка токена по
// открытому HTTP. userinfo в URL отклоняется: https://max.ru@evil.example не
// должен считаться адресом MAX.
func (c *Client) uploadURLAllowed(rawURL string) bool {
	base, err := url.Parse(c.baseURL)
	if err != nil || base.Hostname() == "" {
		return false
	}
	target, err := url.Parse(rawURL)
	if err != nil || target.Hostname() == "" || target.User != nil {
		return false
	}
	host := strings.ToLower(target.Hostname())
	if strings.EqualFold(host, base.Hostname()) {
		return strings.EqualFold(target.Scheme, base.Scheme)
	}
	if !strings.EqualFold(target.Scheme, "https") {
		return false
	}
	return uploadHostAllowed(host, c.uploadAllowedHosts)
}

// uploadAuthAllowed сообщает, можно ли отправить токен бота на адрес
// загрузки. По умолчанию это только точный хост baseURL с той же схемой;
// дополнительные хосты добавляются через WithUploadAuthHosts и только по https.
func (c *Client) uploadAuthAllowed(rawURL string) bool {
	base, err := url.Parse(c.baseURL)
	if err != nil {
		return false
	}
	target, err := url.Parse(rawURL)
	if err != nil || target.User != nil {
		return false
	}
	if target.Host == "" {
		return false
	}
	if strings.EqualFold(target.Host, base.Host) {
		return strings.EqualFold(target.Scheme, base.Scheme)
	}
	if !strings.EqualFold(target.Scheme, "https") {
		return false
	}
	for _, host := range c.uploadAuthHosts {
		if strings.EqualFold(target.Hostname(), host) {
			return true
		}
	}
	return false
}

// Upload загружает файл в MAX и возвращает токен вложения.
//
// src должен поддерживать Seek: при повторе запроса файл перечитывается
// с начала, поэтому в память целиком он не загружается.
func (c *Client) Upload(ctx context.Context, src io.ReadSeeker, fileName, mimeType string) (string, error) {
	fileType := FileTypeFromMime(mimeType)
	urlEndpoint := fmt.Sprintf("%s/uploads?type=%s", c.baseURL, url.QueryEscape(fileType))

	resp, err := c.do(ctx, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPost, urlEndpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", c.token)
		return req, nil
	})
	if err != nil {
		return "", fmt.Errorf("request upload url: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if err != nil {
		return "", fmt.Errorf("read upload url response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", &APIError{StatusCode: resp.StatusCode, Body: truncateBody(body)}
	}

	var target struct {
		URL   string `json:"url"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &target); err != nil {
		return "", fmt.Errorf("decode upload url response: %w", err)
	}
	if target.URL == "" {
		return "", errors.New("max api: upload url is empty")
	}
	slog.Info("Upload", "URL upload: ", target.URL)
	if !c.uploadURLAllowed(target.URL) {
		return "", errors.New("max api: refusing to upload to untrusted host")
	}

	// ===== Шаг 2: считаем длину multipart-тела =====

	size, err := src.Seek(0, io.SeekEnd)
	if err != nil {
		return "", fmt.Errorf("get file size: %w", err)
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("rewind file: %w", err)
	}
	// Пишем multipart с ПУСТОЙ частью — получаем «обвязку».
	// Boundary у multipart.Writer имеет фиксированную длину (60 символов),
	// поэтому overhead не зависит от содержимого файла и совпадает
	// с реальным запросом.

	var calcBuf bytes.Buffer
	mwCalc := multipart.NewWriter(&calcBuf)

	calcHeader := make(textproto.MIMEHeader)
	calcHeader.Set("Content-Disposition",
		fmt.Sprintf(`form-data; name="data"; filename="%s"`, escapeQuotes(fileName)))
	calcHeader.Set("Content-Type", mimeType)

	if _, err := mwCalc.CreatePart(calcHeader); err != nil {
		return "", fmt.Errorf("calc multipart: %w", err)
	}
	if err := mwCalc.Close(); err != nil {
		return "", fmt.Errorf("calc multipart close: %w", err)
	}

	overhead := int64(calcBuf.Len())
	totalLen := overhead + size

	slog.Info("max: upload prepared",
		"url", target.URL,
		"file_size", size,
		"multipart_overhead", overhead,
		"content_length", totalLen,
		"file_name", fileName,
		"mime_type", mimeType,
		"file_type", fileType)

	// ===== Шаг 3: отправляем файл стримингом с Content-Length =====

	uploadResp, err := c.do(ctx, func() (*http.Request, error) {
		if _, err := src.Seek(0, io.SeekStart); err != nil {
			return nil, fmt.Errorf("rewind upload source: %w", err)
		}
		pr, pw := io.Pipe()
		mw := multipart.NewWriter(pw)
		contentType := mw.FormDataContentType()

		go func() {
			// Гарантируем закрытие pipe даже при панике.
			defer func() {
				if r := recover(); r != nil {
					_ = pw.CloseWithError(fmt.Errorf("multipart writer panic: %v", r))
				}
			}()

			header := make(textproto.MIMEHeader)
			header.Set("Content-Disposition",
				fmt.Sprintf(`form-data; name="data"; filename="%s"`, escapeQuotes(fileName)))
			header.Set("Content-Type", mimeType)

			part, err := mw.CreatePart(header)
			if err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			if _, err := io.Copy(part, src); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			if err := mw.Close(); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			_ = pw.Close()
		}()

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.URL, pr)
		if err != nil {
			_ = pr.CloseWithError(err)
			return nil, err
		}

		// КЛЮЧЕВОЕ: явный ContentLength, иначе Go уйдёт в chunked.
		req.ContentLength = totalLen
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Accept", "*/*")

		withAuth := c.uploadAuthAllowed(target.URL)
		if withAuth {
			req.Header.Set("Authorization", c.token)
		}

		slog.Info("max: sending upload request",
			"url", target.URL,
			"content_type", contentType,
			"content_length", req.ContentLength,
			"transfer_encoding", req.TransferEncoding,
			"accept", req.Header.Get("Accept"),
			"with_auth", withAuth,
			"expect_continue", req.Header.Get("Expect"))

		return req, nil
	})
	if err != nil {
		return "", fmt.Errorf("upload file: %w", err)
	}
	defer uploadResp.Body.Close()

	// ===== Шаг 4: читаем ответ =====
	uploadBody, err := io.ReadAll(io.LimitReader(uploadResp.Body, maxUploadBody))
	if err != nil {
		return "", fmt.Errorf("read upload response: %w", err)
	}

	slog.Info("max: upload response",
		"status", uploadResp.StatusCode,
		"content_type", uploadResp.Header.Get("Content-Type"),
		"body_len", len(uploadBody),
		"body", string(truncateBody(uploadBody)))

	if uploadResp.StatusCode != http.StatusOK {
		slog.Error("MAX upload failed", "status", uploadResp.StatusCode, "body", string(uploadBody))
		return "", &APIError{StatusCode: uploadResp.StatusCode, Body: truncateBody(uploadBody)}
	}

	// ===== Шаг 5: извлекаем токен =====
	if target.Token != "" {
		return target.Token, nil
	}

	if fileType == "image" {
		var parsed map[string]any
		if err := json.Unmarshal(uploadBody, &parsed); err != nil {
			return "", fmt.Errorf("decode image upload response: %w", err)
		}
		photos, err := json.Marshal(parsed["photos"])
		if err != nil {
			return "", fmt.Errorf("encode photos: %w", err)
		}
		match := imageTokenPattern.FindSubmatch(photos)
		if len(match) < 2 {
			return "", errors.New("max api: token not found in image response")
		}
		return string(match[1]), nil
	}

	var parsed struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(uploadBody, &parsed); err != nil {
		return "", fmt.Errorf("decode upload response: %w", err)
	}
	if parsed.Token == "" {
		return "", errors.New("max api: attachment token is empty")
	}
	return parsed.Token, nil
}

// FileTypeFromMime возвращает категорию вложения, ожидаемую MAX API.
func FileTypeFromMime(mimeType string) string {
	switch {
	case strings.HasPrefix(mimeType, "image/"):
		return "image"
	case strings.HasPrefix(mimeType, "video/"):
		return "video"
	case strings.HasPrefix(mimeType, "audio/"):
		return "audio"
	default:
		return "file"
	}
}

func (c *Client) wait(ctx context.Context) error {
	if c.limiter == nil {
		return nil
	}
	return c.limiter.Wait(ctx)
}

// do выполняет запрос, повторяя временные ошибки.
func (c *Client) do(ctx context.Context, newRequest func() (*http.Request, error)) (*http.Response, error) {
	var lastErr error

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Слот резервируется перед каждой попыткой, включая повтор после
		// 429/5xx: повторы не должны обходить общий бюджет запросов.
		if err := c.wait(ctx); err != nil {
			return nil, err
		}
		req, err := newRequest()
		if err != nil {
			return nil, err
		}
		var wroteRequest atomic.Bool
		trace := &httptrace.ClientTrace{
			WroteRequest: func(httptrace.WroteRequestInfo) { wroteRequest.Store(true) },
		}
		req = req.WithContext(httptrace.WithClientTrace(ctx, trace))

		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// Неидемпотентный запрос безопасно повторить только если тело
			// ещё не ушло: иначе MAX может получить дубль сообщения.
			if attempt == maxAttempts || !retryableNetworkError(req.Method, wroteRequest.Load()) {
				break
			}
			if err := sleepBackoff(ctx, attempt, 0, c.retryDelay); err != nil {
				return nil, err
			}
			continue
		}

		if !retryableStatus(resp.StatusCode) {
			return resp, nil
		}
		// POST/PATCH не повторяем на 5xx: сервер мог уже применить запрос.
		// 429 — явный отказ до обработки, его повторяем для любого метода.
		if !idempotentMethod(req.Method) && resp.StatusCode != http.StatusTooManyRequests {
			return resp, nil
		}

		retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		_ = resp.Body.Close()
		lastErr = &APIError{StatusCode: resp.StatusCode, Body: truncateBody(body)}

		if resp.StatusCode == http.StatusTooManyRequests {
			penalty := rateLimitPenalty(attempt, retryAfter)
			if c.limiter != nil {
				c.limiter.Penalize(penalty)
				c.warnRateLimited(penalty)
			}
			if attempt == maxAttempts {
				break
			}
			// При включённом лимитере следующий Wait сам выдержит штраф.
			if c.limiter == nil {
				if err := sleepBackoff(ctx, attempt, retryAfter, c.retryDelay); err != nil {
					return nil, err
				}
			}
			continue
		}

		if attempt == maxAttempts {
			break
		}
		if err := sleepBackoff(ctx, attempt, retryAfter, c.retryDelay); err != nil {
			return nil, err
		}
	}

	if lastErr == nil {
		lastErr = errors.New("max api: request failed")
	}
	return nil, lastErr
}

func rateLimitPenalty(attempt int, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		if retryAfter > maxRatePenalty {
			return maxRatePenalty
		}
		return retryAfter
	}
	penalty := baseRetryDelay * time.Duration(1<<uint(attempt-1))
	if penalty > maxRatePenalty {
		return maxRatePenalty
	}
	return penalty
}

func (c *Client) warnRateLimited(penalty time.Duration) {
	now := time.Now()
	c.logMu.Lock()
	if now.Sub(c.lastRateWarn) < time.Second {
		c.logMu.Unlock()
		return
	}
	c.lastRateWarn = now
	c.logMu.Unlock()
	slog.Warn("MAX API rate limited", "penalty", penalty)
}

func retryableStatus(status int) bool {
	switch status {
	case http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func idempotentMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete, http.MethodOptions:
		return true
	default:
		return false
	}
}

// retryableNetworkError разрешает повтор сетевой ошибки. Для GET/PUT/DELETE
// повтор безопасен; для POST/PATCH — только пока тело запроса не записано.
func retryableNetworkError(method string, wroteRequest bool) bool {
	if idempotentMethod(method) {
		return true
	}
	return !wroteRequest
}

func sleepBackoff(ctx context.Context, attempt int, retryAfter, baseDelay time.Duration) error {
	delay := retryAfter
	if delay <= 0 {
		if baseDelay <= 0 {
			baseDelay = baseRetryDelay
		}
		delay = baseDelay * time.Duration(1<<uint(attempt-1))
		// jitter: +/- 25%
		if r, err := randomInt64(int64(delay / 2)); err == nil {
			delay = delay - delay/4 + time.Duration(r)
		}
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func randomInt64(limit int64) (int64, error) {
	if limit <= 0 {
		return 0, nil
	}
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return 0, err
	}
	return int64(binary.BigEndian.Uint64(buf[:]) % uint64(limit)), nil
}

func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := time.ParseDuration(value + "s"); err == nil && seconds > 0 {
		return seconds
	}
	if when, err := http.ParseTime(value); err == nil {
		if delay := time.Until(when); delay > 0 {
			return delay
		}
	}
	return 0
}

func truncateBody(body []byte) string {
	text := strings.TrimSpace(string(body))
	if len(text) > 512 {
		return text[:512] + "…"
	}
	return text
}

func escapeQuotes(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}
