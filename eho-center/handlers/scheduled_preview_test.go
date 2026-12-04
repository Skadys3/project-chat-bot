package handlers

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractScheduledPreviewRemovesAttachmentTokens(t *testing.T) {
	payload := `{"text":"привет","chatid":["chat-1"],"uploads":[{"name":"doc.pdf","size":12,"token":"secret-token","type":"file"}],"tokens":["old-secret"]}`

	preview := extractScheduledPreview(payload)

	assert.NotContains(t, preview, "secret-token")
	assert.NotContains(t, preview, "old-secret")
	assert.NotContains(t, preview, "uploads")
	assert.NotContains(t, preview, "tokens")

	var data map[string]any
	require.NoError(t, json.Unmarshal([]byte(preview), &data))
	assert.Equal(t, "привет", data["text"])
	assert.Equal(t, []any{"chat-1"}, data["chatid"])
}
