//go:build cgo

package database

import (
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"eho-center/migrations"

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
		"0006_all_messages_unique_mid.sql",
		"0007_broadcast_target_sending.sql",
		"0008_clear_sessions.sql",
		"0009_attachment_ids.sql",
		"0010_message_operations.sql",
	}, versions)

	expectedColumns := map[string][]string{
		"chats":              {"id", "address", "street", "house", "uk"},
		"users":              {"id", "username", "password_hash", "must_change_password", "created_at"},
		"sessions":           {"token", "user_id", "expires_at", "created_at"},
		"temp_storage":       {"name", "size", "token", "type", "hash", "created_at"},
		"attachments":        {"id", "name", "size", "token", "type", "unic_id", "date"},
		"scheduled_messages": {"id", "scheduled_at", "payload", "status", "created_at", "sent_at", "user_id", "broadcast_id", "started_at"},
		"broadcasts":         {"id", "user_id", "kind", "payload", "status", "total", "sent", "failed", "scheduled_id", "history_id", "created_at", "started_at", "finished_at"},
		"broadcast_targets":  {"id", "broadcast_id", "chat_id", "status", "mid", "error", "attempts", "updated_at"},
		"message_ops":        {"id", "user_id", "kind", "unic_id", "payload", "status", "created_at", "started_at", "finished_at"},
		"message_op_targets": {"id", "op_id", "mid", "status", "error", "attempts", "updated_at"},
	}
	for table, columns := range expectedColumns {
		for _, column := range columns {
			assert.True(t, columnExistsDB(t, db.DB, table, column), "%s.%s", table, column)
		}
	}

	expectedIndexes := map[string][]string{
		"all_messages":       {"idx_all_messages_unic_id", "idx_all_messages_unic_mid"},
		"attachments":        {"idx_attachments_unic_id", "idx_attachments_unic_id_token"},
		"scheduled_messages": {"idx_scheduled_status_time"},
		"sessions":           {"idx_sessions_user_id", "idx_sessions_expires_at"},
		"temp_storage":       {"idx_temp_storage_hash"},
		"broadcasts":         {"idx_broadcasts_status"},
		"broadcast_targets":  {"idx_broadcast_targets_broadcast"},
		"message_ops":        {"idx_message_ops_user_created", "idx_message_ops_status", "idx_message_ops_active_history"},
		"message_op_targets": {"idx_message_op_targets_op_status"},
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

	assert.Len(t, first, 10)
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
		`INSERT INTO sessions(token, user_id, expires_at) VALUES('old-session-token', 1, '2026-01-01T00:00:00Z')`,
	}
	for _, statement := range statements {
		_, err := raw.Exec(statement)
		require.NoError(t, err, statement)
	}
}

func TestMigrationsUpgradeLegacySchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	createLegacyDB(t, path)
	legacyDB, err := sql.Open("sqlite3", testDSN(path))
	require.NoError(t, err)
	_, err = legacyDB.Exec(
		`INSERT INTO attachments(name, size, token, type, unic_id, date) VALUES(?, ?, ?, ?, ?, ?)`,
		"legacy.pdf", 4, "legacy-token", "file", 1, time.Now().UTC().Format("2006-01-02"),
	)
	require.NoError(t, err)
	require.NoError(t, legacyDB.Close())

	require.NoError(t, Init(Config{Path: path, Password: testDBPassword}))
	t.Cleanup(func() {
		if db := GetDB(); db != nil {
			_ = db.Close()
		}
	})
	db := GetDB()

	assert.Len(t, migrationVersions(t, db.DB), 10)
	var attachmentID int64
	var attachmentName, attachmentToken string
	require.NoError(t, db.QueryRow(`SELECT id, name, token FROM attachments`).Scan(&attachmentID, &attachmentName, &attachmentToken))
	assert.NotZero(t, attachmentID)
	assert.Equal(t, "legacy.pdf", attachmentName)
	assert.Equal(t, "legacy-token", attachmentToken)
	var oldSessions int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE token = 'old-session-token'`).Scan(&oldSessions))
	assert.Zero(t, oldSessions, "migration 0008 must invalidate old raw session tokens")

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

	chats, total, err := GetChatsPage("", "", "", "", "", 10, 0)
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

// TestMigration0006DedupesHistory проверяет, что миграция 0006 убирает
// существующие дубликаты mid и не даёт записать их снова, при этом
// legacy-запросы к all_messages продолжают работать.
func TestMigration0006DedupesHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "duplicates.db")
	createLegacyDB(t, path)

	raw, err := sql.Open("sqlite3", testDSN(path))
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	for _, statement := range []string{
		`INSERT INTO unic_messages(unic_id, text, attachments, date) VALUES(7, 'legacy', 0, '2026-01-01')`,
		`INSERT INTO all_messages(unic_id, self_id) VALUES(7, 'mid-a')`,
		`INSERT INTO all_messages(unic_id, self_id) VALUES(7, 'mid-a')`,
		`INSERT INTO all_messages(unic_id, self_id) VALUES(7, 'mid-b')`,
	} {
		_, err := raw.Exec(statement)
		require.NoError(t, err, statement)
	}
	require.NoError(t, raw.Close())

	require.NoError(t, Init(Config{Path: path, Password: testDBPassword}))
	t.Cleanup(func() {
		if db := GetDB(); db != nil {
			_ = db.Close()
		}
	})

	mids, err := GetMidFromAllMessages(7)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"mid-a", "mid-b"}, mids, "дубликаты должны быть удалены")

	// Повторная запись того же mid не создаёт новую строку.
	require.NoError(t, AppendMidsToUnic(7, []string{"mid-a", "mid-b", "mid-c"}))
	mids, err = GetMidFromAllMessages(7)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"mid-a", "mid-b", "mid-c"}, mids)

	// Legacy-путь AddNewMessagesInf продолжает работать и тоже идемпотентен.
	unicID, err := AddNewMessagesInf([]string{"mid-x", "mid-x"}, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)
	mids, err = GetMidFromAllMessages(unicID)
	require.NoError(t, err)
	assert.Equal(t, []string{"mid-x"}, mids)
}

func TestGetUploadsByHashesPreservesOrderDeduplicatesAndExpires(t *testing.T) {
	initTestDB(t)
	require.NoError(t, AddTempStorage("a.pdf", 10, "token-a", "file", "hash-a"))
	require.NoError(t, AddTempStorage("b.png", 20, "token-b", "image", "hash-b"))

	uploads, err := GetUploadsByHashes([]string{"hash-b", "hash-a", "hash-b"})
	require.NoError(t, err)
	require.Len(t, uploads, 2)
	assert.Equal(t, "token-b", uploads[0].Token)
	assert.Equal(t, "b.png", uploads[0].Name)
	assert.Equal(t, "image", uploads[0].Type)
	assert.Equal(t, "token-a", uploads[1].Token)

	_, err = GetDB().Exec("UPDATE temp_storage SET created_at = ? WHERE hash = ?",
		time.Now().UTC().Add(-UploadCacheTTL-time.Minute).Format(time.RFC3339), "hash-a")
	require.NoError(t, err)
	missing, err := GetUploadsByHashes([]string{"missing-hash"})
	require.NoError(t, err)
	assert.Empty(t, missing)
	uploads, err = GetUploadsByHashes([]string{"hash-b", "hash-a"})
	require.NoError(t, err)
	require.Len(t, uploads, 1)
	assert.Equal(t, "token-b", uploads[0].Token)
	_, err = GetTokenByHash("hash-a")
	assert.Error(t, err)
}

func TestOpenEscapesPathAndRoundTripsSpecialPassword(t *testing.T) {
	queryDelimiterPath := filepath.Join(t.TempDir(), "db ?#% space.sqlite")
	password := " ' % + & # space Юникод"
	assert.Contains(t, databaseDSN(queryDelimiterPath, password, 4096), "%3F")
	path := filepath.Join(t.TempDir(), "db #% space.sqlite")
	first, err := Open(Config{Path: path, Password: password, CipherPageSize: 4096})
	require.NoError(t, err)
	_, err = first.Exec(`CREATE TABLE dsn_roundtrip(value TEXT)`)
	require.NoError(t, err)
	require.NoError(t, first.Close())

	second, err := Open(Config{Path: path, Password: password, CipherPageSize: 4096})
	require.NoError(t, err)
	defer second.Close()
	var count int
	require.NoError(t, second.QueryRow(`SELECT COUNT(*) FROM dsn_roundtrip`).Scan(&count))
	assert.Zero(t, count)
}

func TestAttachmentsAreSelectedAndReplacedByRowID(t *testing.T) {
	initTestDB(t)
	unicID, err := AddNewMessagesInf(
		[]string{"mid-a"}, "text", []string{"a.pdf", "b.png"}, []int64{10, 20},
		[]string{"token-a", "token-b"}, []string{"file", "image"}, 1,
	)
	require.NoError(t, err)
	messages, _, err := GetMessagesPage(1, 0, "", "")
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Len(t, messages[0].Attachments, 2)
	first, second := messages[0].Attachments[0], messages[0].Attachments[1]
	require.NotZero(t, first.ID)

	kept, err := GetAttachmentsByIDs([]int64{second.ID, first.ID, second.ID}, unicID)
	require.NoError(t, err)
	require.Len(t, kept, 2)
	assert.Equal(t, second.ID, kept[0].ID)
	assert.Equal(t, first.ID, kept[1].ID)
	_, err = GetAttachmentsByIDs([]int64{first.ID}, unicID+1)
	assert.Error(t, err)

	require.NoError(t, ReplaceAttachments(
		[]int64{second.ID},
		[]NewAttachment{{Name: "c.txt", Size: 30, Token: "token-c", Type: "file"}},
		unicID,
	))
	messages, _, err = GetMessagesPage(1, 0, "", "")
	require.NoError(t, err)
	require.Len(t, messages[0].Attachments, 2)
	assert.Equal(t, []string{"token-b", "token-c"}, []string{
		messages[0].Attachments[0].Token, messages[0].Attachments[1].Token,
	})
}

func TestChatsPagination(t *testing.T) {
	initTestDB(t)
	require.NoError(t, AddChat("c1", "Address 1", "Ленина", "1", "UK-1"))
	require.NoError(t, AddChat("c2", "Address 2", "Ленина", "2", "UK-1"))
	require.NoError(t, AddChat("c3", "Address 3", "Мира", "3", "UK-2"))
	require.NoError(t, AddChat("c4", "Address 4", "Мира", "4", "UK-2"))
	require.NoError(t, AddChat("c5", "Address 5", "Садовая", "5", "UK-3"))

	page, total, err := GetChatsPage("", "", "", "", "", 2, 0)
	require.NoError(t, err)
	assert.Equal(t, 5, total)
	require.Len(t, page, 2)
	assert.Equal(t, "c1", page[0].ID)
	assert.Equal(t, "c2", page[1].ID)

	page, total, err = GetChatsPage("", "", "", "", "", 2, 4)
	require.NoError(t, err)
	assert.Equal(t, 5, total)
	require.Len(t, page, 1)
	assert.Equal(t, "c5", page[0].ID)

	// street фильтрует колонку street, address — колонку address.
	page, total, err = GetChatsPage("", "", "Мира", "", "", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 2, total)
	assert.Len(t, page, 2)

	page, total, err = GetChatsPage("", "Address", "", "", "", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 5, total)
	assert.Len(t, page, 5)

	page, total, err = GetChatsPage("", "", "", "", "UK-2", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 2, total)
	assert.Len(t, page, 2)

	all, _, err := GetChatsPage("", "", "", "", "", 0, 0)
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

	// Дата сообщений хранится в UTC (см. AddNewMessagesInf): локальная дата
	// вблизи полуночи не совпала бы с сохранённой и тест падал бы по времени суток.
	today := time.Now().UTC().Format("2006-01-02")
	page, total, err = GetMessagesPage(10, 0, today, today)
	require.NoError(t, err)
	assert.Equal(t, 3, total)
	assert.Len(t, page, 3)

	_, total, err = GetMessagesPage(10, 0, "2999-01-01", "")
	require.NoError(t, err)
	assert.Equal(t, 0, total)

	all, _, err := GetMessagesPage(0, 0, "", "")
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

// createDBBeforeMigration создаёт базу со всеми миграциями до upTo
// включительно. Нужен, чтобы проверить обновление уже существующих данных.
func createDBBeforeMigration(t *testing.T, path, upTo string) {
	t.Helper()

	raw, err := sql.Open("sqlite3", testDSN(path))
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	defer raw.Close()

	_, err = raw.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations(
		version    TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`)
	require.NoError(t, err)

	entries, err := migrations.FS.ReadDir(".")
	require.NoError(t, err)
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)

	for _, name := range names {
		if name > upTo {
			break
		}
		script, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)

		tx, err := raw.Begin()
		require.NoError(t, err)
		for _, statement := range splitSQLStatements(string(script)) {
			// Повторяем логику runMigration: ADD COLUMN пропускается,
			// если колонка уже создана миграцией 0001.
			if table, column, ok := addColumnTarget(statement); ok {
				exists, err := columnExists(tx, table, column)
				require.NoError(t, err)
				if exists {
					continue
				}
			}
			_, err := tx.Exec(statement)
			require.NoError(t, err, "%s: %s", name, statement)
		}
		_, err = tx.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES(?, ?)`,
			name, time.Now().UTC().Format(time.RFC3339))
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
	}
}

// TestMigration0007PreservesTargetsAndAllowsSending проверяет, что пересоздание
// таблицы не теряет адресатов и их id, а статус sending становится допустимым.
func TestMigration0007PreservesTargetsAndAllowsSending(t *testing.T) {
	path := filepath.Join(t.TempDir(), "targets.db")
	createDBBeforeMigration(t, path, "0006_all_messages_unique_mid.sql")

	raw, err := sql.Open("sqlite3", testDSN(path))
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)

	now := time.Now().UTC().Format(time.RFC3339)
	_, err = raw.Exec(
		`INSERT INTO broadcasts(id, user_id, kind, payload, status, total, created_at)
		 VALUES(42, 1, 'send', '{}', 'running', 2, ?)`, now)
	require.NoError(t, err)
	_, err = raw.Exec(
		`INSERT INTO broadcast_targets(id, broadcast_id, chat_id, status, mid, attempts, updated_at)
		 VALUES(7, 42, 'chat-a', 'sent', 'mid-a', 1, ?),
		       (8, 42, 'chat-b', 'pending', '', 0, ?)`, now, now)
	require.NoError(t, err)
	require.NoError(t, raw.Close())

	require.NoError(t, Init(Config{Path: path, Password: testDBPassword}))
	t.Cleanup(func() {
		if db := GetDB(); db != nil {
			_ = db.Close()
		}
	})

	targets, err := GetBroadcastTargets(42)
	require.NoError(t, err)
	require.Len(t, targets, 2)
	assert.Equal(t, int64(7), targets[0].ID, "id адресата должен сохраниться")
	assert.Equal(t, "sent", targets[0].Status)
	assert.Equal(t, "mid-a", targets[0].Mid)
	assert.Equal(t, 1, targets[0].Attempts)
	assert.Equal(t, "pending", targets[1].Status)

	require.NoError(t, MarkBroadcastTargetSending(8))
	targets, err = GetBroadcastTargets(42)
	require.NoError(t, err)
	assert.Equal(t, "sending", targets[1].Status)

	// CHECK по-прежнему отсекает неизвестные статусы.
	_, err = GetDB().Exec(`UPDATE broadcast_targets SET status = 'bogus' WHERE id = 7`)
	assert.Error(t, err)

	// Отменённую цель начало отправки не трогает.
	_, err = GetDB().Exec(`UPDATE broadcast_targets SET status = 'cancelled' WHERE id = 7`)
	require.NoError(t, err)
	require.NoError(t, MarkBroadcastTargetSending(7))
	targets, err = GetBroadcastTargets(42)
	require.NoError(t, err)
	assert.Equal(t, "cancelled", targets[0].Status)
}

// TestRecoverRunningBroadcastsMarksInterruptedTargetsAsError проверяет, что
// адресат, отправка которому началась перед падением процесса, не будет
// отправлен повторно автоматически.
func TestRecoverRunningBroadcastsMarksInterruptedTargetsAsError(t *testing.T) {
	initTestDB(t)

	now := time.Now().UTC()
	id, err := CreateBroadcast(1, "send", `{"text":"hi","chatid":["chat-a","chat-b"]}`,
		[]string{"chat-a", "chat-b"}, 0)
	require.NoError(t, err)

	targets, err := GetBroadcastTargets(id)
	require.NoError(t, err)
	require.Len(t, targets, 2)

	require.NoError(t, MarkBroadcastTargetSending(targets[0].ID))
	require.NoError(t, MarkBroadcastTargetSending(targets[1].ID))
	// Вторую цель как будто успели отправить до падения.
	require.NoError(t, UpdateBroadcastTarget(targets[1].ID, "sent", "mid-b", "", 1))

	_, err = GetDB().Exec(`UPDATE broadcasts SET status = 'running', started_at = ? WHERE id = ?`,
		now.Add(-time.Minute).UTC().Format(time.RFC3339), id)
	require.NoError(t, err)

	ids, err := RecoverRunningBroadcasts(now)
	require.NoError(t, err)
	assert.Contains(t, ids, id)

	targets, err = GetBroadcastTargets(id)
	require.NoError(t, err)
	assert.Equal(t, "error", targets[0].Status, "неизвестный результат не должен переотправляться автоматически")
	assert.Contains(t, targets[0].Error, "неизвестен")
	assert.Equal(t, "sent", targets[1].Status)
	assert.Equal(t, "mid-b", targets[1].Mid)

	pending, err := GetPendingTargets(id)
	require.NoError(t, err)
	assert.Empty(t, pending, "зависшая цель не должна попасть в автоматическую повторную отправку")
}

func TestGetChatsPageSearchesStreetAndAddressWithEscapedLike(t *testing.T) {
	initTestDB(t)

	require.NoError(t, AddChat("c1", "100% Address", "Ленина", "1", "UK-1"))
	require.NoError(t, AddChat("c2", "1000 Address", "Ленина", "2", "UK-1"))
	require.NoError(t, AddChat("c3", "Address_1", "Мира", "3", "UK-1"))
	require.NoError(t, AddChat("c4", "AddressX1", "Мира", "4", "UK-1"))

	page, total, err := GetChatsPage("", "", "Ленина", "", "", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 2, total, "street должен фильтровать одноимённую колонку")
	assert.Len(t, page, 2)

	page, total, err = GetChatsPage("", "100%", "", "", "", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 1, total, "%% в запросе должен искаться буквально")
	require.Len(t, page, 1)
	assert.Equal(t, "c1", page[0].ID)

	page, total, err = GetChatsPage("", "Address_1", "", "", "", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 1, total, "_ в запросе должен искаться буквально")
	require.Len(t, page, 1)
	assert.Equal(t, "c3", page[0].ID)

	page, total, err = GetChatsPage("", "", "", "", "UK_1", 10, 0)
	require.NoError(t, err)
	assert.Zero(t, total, "подчёркивание не должно работать как маска")
	assert.Empty(t, page)
}

func TestEscapeLike(t *testing.T) {
	assert.Equal(t, `%100\%%`, escapeLike("100%"))
	assert.Equal(t, `%a\_b%`, escapeLike("a_b"))
	assert.Equal(t, `%a\\b%`, escapeLike(`a\b`))
}
