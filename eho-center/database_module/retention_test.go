//go:build cgo

package database

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCleanOldMessagesRemovesExpiredHistory проверяет ретеншн: удаляются
// только устаревшие сообщения вместе со ссылками и вложениями, свежие
// остаются. Заодно покрывает проверку rows.Err после чтения списка.
func TestCleanOldMessagesRemovesExpiredHistory(t *testing.T) {
	initTestDB(t)
	db := GetDB().DB

	_, err := db.Exec(`INSERT INTO unic_messages(unic_id, text, attachments, date)
		VALUES (1, 'старое', 1, date('now', '-40 days'))`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO unic_messages(unic_id, text, attachments, date)
		VALUES (2, 'свежее', 0, date('now'))`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO all_messages(unic_id, self_id) VALUES (1, ''), (2, '')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO attachments(name, size, token, type, unic_id, date)
		VALUES ('file.txt', 10, 'token-1', 'file', 1, date('now', '-40 days'))`)
	require.NoError(t, err)

	result, err := CleanOldMessages(30)
	require.NoError(t, err)
	assert.Equal(t, int64(1), result["cleaned"])
	assert.Equal(t, int64(1), result["allMessagesDeleted"])
	assert.Equal(t, int64(1), result["attachmentsDeleted"])
	assert.Equal(t, int64(1), result["unicMessagesDeleted"])

	var remaining int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM unic_messages WHERE unic_id = 1`).Scan(&remaining))
	assert.Zero(t, remaining, "устаревшее сообщение должно быть удалено")
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM unic_messages WHERE unic_id = 2`).Scan(&remaining))
	assert.Equal(t, 1, remaining, "свежее сообщение должно остаться")

	var links int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM all_messages WHERE unic_id = 1`).Scan(&links))
	assert.Zero(t, links, "ссылки на удалённое сообщение не должны оставаться")
}
