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
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// DefaultBaseURL — базовый адрес платформенного API MAX.
const DefaultBaseURL = "https://platform-api2.max.ru"

const (
	maxAttempts    = 3
	baseRetryDelay = 500 * time.Millisecond
	maxErrorBody   = 8 << 10
	maxUploadBody  = 1 << 20
)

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

// Client — потокобезопасный клиент MAX API.
type Client struct {
	token      string
	baseURL    string
	http       *http.Client
	retryDelay time.Duration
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
		token:      token,
		baseURL:    DefaultBaseURL,
		retryDelay: baseRetryDelay,
		http: &http.Client{
			Transport: transport,
			Timeout:   10 * time.Minute,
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

	uploadResp, err := c.do(ctx, func() (*http.Request, error) {
		if _, err := src.Seek(0, io.SeekStart); err != nil {
			return nil, fmt.Errorf("rewind upload source: %w", err)
		}
		pr, pw := io.Pipe()
		mw := multipart.NewWriter(pw)
		contentType := mw.FormDataContentType()

		go func() {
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

		req, err := http.NewRequest(http.MethodPost, target.URL, pr)
		if err != nil {
			_ = pr.CloseWithError(err)
			return nil, err
		}
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Authorization", c.token)
		return req, nil
	})
	if err != nil {
		return "", fmt.Errorf("upload file: %w", err)
	}
	defer uploadResp.Body.Close()

	uploadBody, err := io.ReadAll(io.LimitReader(uploadResp.Body, maxUploadBody))
	if err != nil {
		return "", fmt.Errorf("read upload response: %w", err)
	}
	if uploadResp.StatusCode != http.StatusOK {
		return "", &APIError{StatusCode: uploadResp.StatusCode, Body: truncateBody(uploadBody)}
	}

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
		match := regexp.MustCompile(`\{"token":\s*"([^"]+)"\}`).FindSubmatch(photos)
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

// do выполняет запрос, повторяя временные ошибки.
func (c *Client) do(ctx context.Context, newRequest func() (*http.Request, error)) (*http.Response, error) {
	var lastErr error

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		req, err := newRequest()
		if err != nil {
			return nil, err
		}
		req = req.WithContext(ctx)

		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if attempt == maxAttempts {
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

		retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		_ = resp.Body.Close()
		lastErr = &APIError{StatusCode: resp.StatusCode, Body: truncateBody(body)}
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
