package logging

import (
	"io"
	"log/slog"
	"strings"
)

func NewHandler(output io.Writer) slog.Handler {
	return slog.NewTextHandler(output, &slog.HandlerOptions{
		Level: slog.LevelInfo,
		ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
			key := strings.ToLower(strings.ReplaceAll(attr.Key, "-", "_"))
			if strings.Contains(key, "token") || strings.Contains(key, "chat_id") ||
				strings.Contains(key, "chatid") || strings.Contains(key, "payload") ||
				strings.Contains(key, "password") || strings.Contains(key, "authorization") ||
				key == "sql" || key == "query" || key == "body" || key == "response_body" {
				attr.Value = slog.StringValue("[REDACTED]")
			}
			return attr
		},
	})
}
