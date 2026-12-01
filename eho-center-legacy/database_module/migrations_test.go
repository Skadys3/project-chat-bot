//go:build cgo

package database

import (
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testDBPassword = "test-db-password"

func initTestDB(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	require.NoError(t, Init(Config{Path: path, Password: testDBPassword}))
	t.Cleanup(func() {
		if db := GetDB(); db != nil {
			_ = db.Close()
		}
	})
}

func testDSN(path string) string {
	return fmt.Sprintf(
		"file:%s?_pragma_key=%s&_pragma_cipher_page_size=4096&_busy_timeout=5000&_foreign_keys=on&_journal_mode=WAL&_synchronous=NORMAL",
		filepath.ToSlash(path), url.QueryEscape(testDBPassword))
}

func migrationVersions(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT version FROM schema_migrations ORDER BY version`)
	require.NoError(t, err)
	defer rows.Close()

	var versions []string
	for rows.Next() {
		var version string
		require.NoError(t, rows.Scan(&version))
		versions = append(versions, version)
	}
	require.NoError(t, rows.Err())
	return versions
}

func columnExistsDB(t *testing.T, db *sql.DB, table, column string) bool {
	t.Helper()
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	require.NoError(t, err)
	defer rows.Close()

	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue sql.NullString
		require.NoError(t, rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey))
		if name == column {
			return true
		}
	}
	require.NoError(t, rows.Err())
	return false
}

func indexNames(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.Query(`PRAGMA index_list(` + table + `)`)
	require.NoError(t, err)
	defer rows.Close()

	var names []string
	for rows.Next() {
		var seq, unique, partial int
		var name, origin string
		require.NoError(t, rows.Scan(&seq, &name, &unique, &origin, &partial))
		names = append(names, name)
	}
	require.NoError(t, rows.Err())
	return names
}

func TestFreshMigrationsCreateSchema(t *testing.T) {
	initTestDB(t)
	db := GetDB()

	versions := migrationVersions(t, db.DB)
	assert.ElementsMatch(t, []string{
		"0001_init.sql",
		"0002_alter_legacy_columns.sql",
		"0003_indexes.sql",
		"0004_data_backfill.sql",
		"0005_chats_relax_check.sql",
	}, versions)

	expectedColumns := map[string][]string{
		"chats":              {"id", "address", "street", "house", "uk"},
		"users":              {"id", "username", "password_hash", "must_change_password", "created_at"},
		"sessions":           {"token", "user_id", "expires_at", "created_at"},
		"temp_storage":       {"name", "size", "token", "type", "hash", "created_at"},
		"scheduled_messages": {"id", "scheduled_at", "payload", "status", "created_at", "sent_at", "user_id", "broadcast_id", "started_at"},
		"broadcasts":         {"id", "user_id", "kind", "payload", "status", "total", "sent", "failed", "scheduled_id", "history_id", "created_at", "started_at", "finished_at"},
		"broadcast_targets":  {"id", "broadcast_id", "chat_id", "status", "mid", "error", "attempts", "updated_at"},
	}
	for table, columns := range expectedColumns {
		for _, column := range columns {
			assert.True(t, columnExistsDB(t, db.DB, table, column), "%s.%s", table, column)
		}
	}

	expectedIndexes := map[string][]string{
		"all_messages":       {"idx_all_messages_unic_id"},
		"attachments":        {"idx_attachments_unic_id", "idx_attachments_unic_id_token"},
		"scheduled_messages": {"idx_scheduled_status_time"},
		"sessions":           {"idx_sessions_user_id", "idx_sessions_expires_at"},
		"temp_storage":       {"idx_temp_storage_hash"},
		"broadcasts":         {"idx_broadcasts_status"},
		"broadcast_targets":  {"idx_broadcast_targets_broadcast"},
	}
	for table, expected := range expectedIndexes {
		actual := indexNames(t, db.DB, table)
		for _, index := range expected {
			assert.Contains(t, actual, index, table)
		}
	}
}

func TestMigrationsAreIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repeat.db")
	require.NoError(t, Init(Config{Path: path, Password: testDBPassword}))
	first := migrationVersions(t, GetDB().DB)
	require.NoError(t, GetDB().Close())

	require.NoError(t, Init(Config{Path: path, Password: testDBPassword}))
	t.Cleanup(func() {
		if db := GetDB(); db != nil {
			_ = db.Close()
		}
	})
	second := migrationVersions(t, GetDB().DB)

	assert.Len(t, first, 5)
	assert.Equal(t, first, second)
}

func createLegacyDB(t *testing.T, path string) {
	t.Helper()
	raw, err := sql.Open("sqlite3", testDSN(path))
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	defer raw.Close()

	statements := []string{
		`CREATE TABLE chats(
			id TEXT PRIMARY KEY CHECK (
				length(id) = 15 AND
				id GLOB '-[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]'
			),
			address TEXT, street TEXT, house TEXT, uk TEXT
		)`,
		`CREATE TABLE unic_messages(
			unic_id INTEGER PRIMARY KEY,
			text TEXT,
			attachments INTEGER NOT NULL CHECK (attachments IN (0, 1)),
			date TEXT NOT NULL CHECK (date = strftime('%Y-%m-%d', date))
		)`,
		`CREATE TABLE all_messages(unic_id INTEGER, self_id TEXT)`,
		`CREATE TABLE temp_storage(
			name TEXT NOT NULL, size INTEGER NOT NULL,
			token TEXT NOT NULL, type TEXT NOT NULL
		)`,
		`CREATE TABLE attachments(
			name TEXT NOT NULL, size INTEGER NOT NULL, token TEXT NOT NULL,
			type TEXT NOT NULL, unic_id INTEGER,
			date TEXT NOT NULL CHECK (date = strftime('%Y-%m-%d', date))
		)`,
		`CREATE TABLE users(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			username TEXT NOT NULL UNIQUE,
			password_hash TEXT NOT NULL,
			created_at TEXT NOT NULL DEFAULT (datetime('now'))
		)`,
		`CREATE TABLE sessions(
			token TEXT PRIMARY KEY,
			user_id INTEGER NOT NULL,
			expires_at TEXT NOT NULL,
			created_at TEXT NOT NULL DEFAULT (datetime('now')),
			FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
		)`,
		`CREATE TABLE scheduled_messages(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			scheduled_at TEXT NOT NULL,
			payload TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','sending','sent','error')),
			created_at TEXT NOT NULL,
			sent_at TEXT
		)`,
		`INSERT INTO chats(id, address, street, house, uk)
			VALUES('-12345678901234', 'Address', 'Street', '1', 'UK')`,
		`INSERT INTO temp_storage(name, size, token, type)
			VALUES('legacy.pdf', 11, 'legacy-token', 'file')`,
		`INSERT INTO scheduled_messages(scheduled_at, payload, status, created_at)
			VALUES('2026-01-02 03:04:05', '{}', 'pending', '2026-01-01T00:00:00Z')`,
		`INSERT INTO users(username, password_hash) VALUES('legacy', 'hash')`,
	}
	for _, statement := range statements {
		_, err := raw.Exec(statement)
		require.NoError(t, err, statement)
	}
}

func TestMigrationsUpgradeLegacySchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	createLegacyDB(t, path)

	require.NoError(t, Init(Config{Path: path, Password: testDBPassword}))
	t.Cleanup(func() {
		if db := GetDB(); db != nil {
			_ = db.Close()
		}
	})
	db := GetDB()

	assert.Len(t, migrationVersions(t, db.DB), 5)

	addedColumns := map[string][]string{
		"users":              {"must_change_password"},
		"temp_storage":       {"hash", "created_at"},
		"scheduled_messages": {"user_id", "broadcast_id", "started_at"},
	}
	for table, columns := range addedColumns {
		for _, column := range columns {
			assert.True(t, columnExistsDB(t, db.DB, table, column), "%s.%s", table, column)
		}
	}

	chats, total, err := GetChatsPage("", "", "", "", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	require.Len(t, chats, 1)
	assert.Equal(t, "-12345678901234", chats[0].ID)
	assert.Equal(t, "Address", chats[0].Address)

	var scheduledAt string
	require.NoError(t, db.QueryRow(`SELECT scheduled_at FROM scheduled_messages`).Scan(&scheduledAt))
	parsed, err := time.Parse(time.RFC3339, scheduledAt)
	require.NoError(t, err, "scheduled_at должен быть переведён в RFC3339: %q", scheduledAt)
	expected := time.Date(2026, 1, 2, 3, 4, 5, 0, time.Local).UTC()
	assert.True(t, parsed.Equal(expected), "got %s, want %s", parsed, expected)

	var createdAt, hash string
	require.NoError(t, db.QueryRow(`SELECT created_at, hash FROM temp_storage`).Scan(&createdAt, &hash))
	assert.NotEmpty(t, createdAt, "0004 должна заполнить created_at")
	assert.Empty(t, hash)

	var legacyUsers int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM users WHERE username = 'legacy'`).Scan(&legacyUsers))
	assert.Equal(t, 1, legacyUsers)
}

func TestGetTokensFromTempStorage(t *testing.T) {
	initTestDB(t)

	require.NoError(t, AddTempStorage("a.pdf", 10, "token-a", "file", "hash-a"))
	require.NoError(t, AddTempStorage("b.png", 20, "token-b", "image", "hash-b"))

	tokens, err := GetTokensFromTempStorage(
		[]string{"b.png", "a.pdf"}, []int64{20, 10}, []string{"image", "file"})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"token-a", "token-b"}, tokens)

	tokens, err = GetTokensFromTempStorage(
		[]string{"b.png"}, []int64{20}, []string{"file"})
	require.NoError(t, err)
	assert.Empty(t, tokens, "тип должен учитываться при поиске")

	_, err = GetTokensFromTempStorage([]string{"a.pdf"}, []int64{10, 20}, []string{"file"})
	assert.Error(t, err, "массивы разной длины должны отклоняться")

	tokens, err = GetTokensByHashes([]string{"hash-b", "hash-a"})
	require.NoError(t, err)
	assert.Equal(t, []string{"token-b", "token-a"}, tokens)

	require.NoError(t, CleanTempFiles([]string{"a.pdf"}, []int64{10}, []string{"file"}))
	var remaining int
	require.NoError(t, GetDB().QueryRow(`SELECT COUNT(*) FROM temp_storage`).Scan(&remaining))
	assert.Equal(t, 1, remaining)
}

func TestChatsPagination(t *testing.T) {
	initTestDB(t)
	require.NoError(t, AddChat("c1", "Address 1", "Ленина", "1", "UK-1"))
	require.NoError(t, AddChat("c2", "Address 2", "Ленина", "2", "UK-1"))
	require.NoError(t, AddChat("c3", "Address 3", "Мира", "3", "UK-2"))
	require.NoError(t, AddChat("c4", "Address 4", "Мира", "4", "UK-2"))
	require.NoError(t, AddChat("c5", "Address 5", "Садовая", "5", "UK-3"))

	page, total, err := GetChatsPage("", "", "", "", 2, 0)
	require.NoError(t, err)
	assert.Equal(t, 5, total)
	require.Len(t, page, 2)
	assert.Equal(t, "c1", page[0].ID)
	assert.Equal(t, "c2", page[1].ID)

	page, total, err = GetChatsPage("", "", "", "", 2, 4)
	require.NoError(t, err)
	assert.Equal(t, 5, total)
	require.Len(t, page, 1)
	assert.Equal(t, "c5", page[0].ID)

	// Параметр street в текущем SQL фильтрует address (LIKE).
	page, total, err = GetChatsPage("", "Address", "", "", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 5, total)
	assert.Len(t, page, 5)

	page, total, err = GetChatsPage("", "", "", "UK-2", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 2, total)
	assert.Len(t, page, 2)

	all, err := GetChats("", "", "", "")
	require.NoError(t, err)
	assert.Len(t, all, 5)
}

func TestMessagesPaginationAndAttachments(t *testing.T) {
	initTestDB(t)

	firstID, err := AddNewMessagesInf([]string{"m1", "m2"}, "first", nil, nil, nil, nil, 0)
	require.NoError(t, err)
	secondID, err := AddNewMessagesInf(
		[]string{"m3"}, "second",
		[]string{"doc.pdf"}, []int64{123}, []string{"token-1"}, []string{"file"}, 1)
	require.NoError(t, err)
	thirdID, err := AddNewMessagesInf([]string{"m4"}, "third", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	page, total, err := GetMessagesPage(2, 0, "", "")
	require.NoError(t, err)
	assert.Equal(t, 3, total)
	require.Len(t, page, 2)
	assert.Equal(t, thirdID, page[0].UnicID)
	assert.Equal(t, secondID, page[1].UnicID)
	require.Len(t, page[1].Attachments, 1)
	assert.Equal(t, "doc.pdf", page[1].Attachments[0].Name)
	assert.Equal(t, int64(123), page[1].Attachments[0].Size)
	assert.Equal(t, "token-1", page[1].Attachments[0].Token)

	page, total, err = GetMessagesPage(2, 2, "", "")
	require.NoError(t, err)
	assert.Equal(t, 3, total)
	require.Len(t, page, 1)
	assert.Equal(t, firstID, page[0].UnicID)

	today := time.Now().Format("2006-01-02")
	page, total, err = GetMessagesPage(10, 0, today, today)
	require.NoError(t, err)
	assert.Equal(t, 3, total)
	assert.Len(t, page, 3)

	_, total, err = GetMessagesPage(10, 0, "2999-01-01", "")
	require.NoError(t, err)
	assert.Equal(t, 0, total)

	all, err := GetMessagesDB()
	require.NoError(t, err)
	assert.Len(t, all, 3)
}

func TestCleanOldTempFiles(t *testing.T) {
	initTestDB(t)
	require.NoError(t, AddTempStorage("old.pdf", 1, "old-token", "file", "old-hash"))
	require.NoError(t, AddTempStorage("new.pdf", 1, "new-token", "file", "new-hash"))

	_, err := GetDB().Exec(`UPDATE temp_storage SET created_at = ? WHERE name = ?`,
		time.Now().Add(-30*24*time.Hour).UTC().Format(time.RFC3339), "old.pdf")
	require.NoError(t, err)

	removed, err := CleanOldTempFiles(time.Now().UTC().Add(-7 * 24 * time.Hour))
	require.NoError(t, err)
	assert.Equal(t, int64(1), removed)

	var remaining string
	require.NoError(t, GetDB().QueryRow(`SELECT name FROM temp_storage`).Scan(&remaining))
	assert.Equal(t, "new.pdf", remaining)
}
