package database

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/mutecomm/go-sqlcipher/v4"
)

// DB — обёртка над *sql.DB, чтобы вызывающий код не зависел
// от конкретного драйвера и мог расширяться методами.
type DB struct {
	*sql.DB
	path string
}

// Config — параметры инициализации.
type Config struct {
	// Path — путь до файла БД.
	Path string
	// Password — ключ шифрования SQLCipher.
	Password string
	// CipherPageSize — размер страницы, по умолчанию 4096.
	CipherPageSize int
}

// ScheduledMessage — запланированная рассылка.
type ScheduledMessage struct {
	ID          int64  `json:"id"`
	UserID      int64  `json:"user_id"`
	ScheduledAt string `json:"scheduled_at"`
	Payload     string `json:"payload"`
	Status      string `json:"status"`
	CreatedAt   string `json:"created_at"`
	SentAt      string `json:"sent_at,omitempty"`
	BroadcastID int64  `json:"broadcast_id,omitempty"`
	StartedAt   string `json:"started_at,omitempty"`
}

// Broadcast — задание очереди рассылки.
type Broadcast struct {
	ID          int64  `json:"id"`
	UserID      int64  `json:"user_id"`
	Kind        string `json:"kind"`
	Payload     string `json:"payload"`
	Status      string `json:"status"`
	Total       int    `json:"total"`
	Sent        int    `json:"sent"`
	Failed      int    `json:"failed"`
	ScheduledID int64  `json:"scheduled_id,omitempty"`
	HistoryID   int64  `json:"history_id,omitempty"`
	CreatedAt   string `json:"created_at"`
	StartedAt   string `json:"started_at,omitempty"`
	FinishedAt  string `json:"finished_at,omitempty"`
}

// BroadcastTarget — результат отправки в конкретный чат.
type BroadcastTarget struct {
	ID          int64  `json:"id"`
	BroadcastID int64  `json:"broadcast_id"`
	ChatID      string `json:"chat_id"`
	Status      string `json:"status"`
	Mid         string `json:"mid,omitempty"`
	Error       string `json:"error,omitempty"`
	Attempts    int    `json:"attempts"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

type Chat struct {
	ID      string `json:"id"`
	Address string `json:"address"`
	Street  string `json:"street"`
	House   string `json:"house"`
	UK      string `json:"uk"`
}

type Attachment struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Token string `json:"token"`
	Type  string `json:"type"`
	Date  string `json:"date,omitempty"`
}

type NewAttachment struct {
	Name  string
	Size  int64
	Token string
	Type  string
}

type UnicMessage struct {
	UnicID      int64        `json:"unic_id"`
	Text        string       `json:"text"`
	Date        string       `json:"date"`
	Attachments []Attachment `json:"attachments"`
}

var defaultDB *DB

// схемы таблиц. Порядок важен: chats создаётся первой.
var schema = []string{
	`CREATE TABLE IF NOT EXISTS chats(
		id TEXT PRIMARY KEY CHECK (
			length(id) = 15 AND
			id GLOB '-[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]'
		),
		address TEXT,
		street TEXT,
		house TEXT,
		uk TEXT
	)`,
	`CREATE TABLE IF NOT EXISTS unic_messages(
		unic_id INTEGER PRIMARY KEY,
		text TEXT,
		attachments INTEGER NOT NULL CHECK (attachments IN (0, 1)),
		date TEXT NOT NULL CHECK (date = strftime('%Y-%m-%d', date))
	)`,
	`CREATE TABLE IF NOT EXISTS all_messages(
		unic_id INTEGER,
		self_id TEXT
	)`,
	`CREATE TABLE IF NOT EXISTS temp_storage(
		name TEXT NOT NULL,
		size INTEGER NOT NULL,
		token TEXT NOT NULL,
		type TEXT NOT NULL,
		hash TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE TABLE IF NOT EXISTS attachments(
		name TEXT NOT NULL,
		size INTEGER NOT NULL,
		token TEXT NOT NULL,
		type TEXT NOT NULL,
		unic_id INTEGER,
		date TEXT NOT NULL CHECK (date = strftime('%Y-%m-%d', date))
	)`,
	`CREATE TABLE IF NOT EXISTS users(
		id            INTEGER PRIMARY KEY AUTOINCREMENT,
		username      TEXT NOT NULL UNIQUE,
		password_hash TEXT NOT NULL,
		must_change_password INTEGER NOT NULL DEFAULT 0,
		created_at    TEXT NOT NULL DEFAULT (datetime('now'))
	)`,

	`CREATE TABLE IF NOT EXISTS sessions(
		token      TEXT PRIMARY KEY,
		user_id    INTEGER NOT NULL,
		expires_at TEXT NOT NULL,
		created_at TEXT NOT NULL DEFAULT (datetime('now')),
		FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
	)`,
	`CREATE TABLE IF NOT EXISTS scheduled_messages(
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER,
		scheduled_at TEXT NOT NULL,
		payload TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','sending','sent','error')),
		created_at TEXT NOT NULL,
		sent_at TEXT,
		broadcast_id INTEGER,
		started_at TEXT
	)`,
	`CREATE TABLE IF NOT EXISTS broadcasts(
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL,
		kind TEXT NOT NULL DEFAULT 'send',
		payload TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','running','completed','partial','failed','cancelled')),
		total INTEGER NOT NULL DEFAULT 0,
		sent INTEGER NOT NULL DEFAULT 0,
		failed INTEGER NOT NULL DEFAULT 0,
		scheduled_id INTEGER,
		history_id INTEGER,
		created_at TEXT NOT NULL,
		started_at TEXT,
		finished_at TEXT
	)`,
	`CREATE TABLE IF NOT EXISTS broadcast_targets(
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		broadcast_id INTEGER NOT NULL,
		chat_id TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','sent','error','cancelled')),
		mid TEXT NOT NULL DEFAULT '',
		error TEXT NOT NULL DEFAULT '',
		attempts INTEGER NOT NULL DEFAULT 0,
		updated_at TEXT NOT NULL DEFAULT '',
		FOREIGN KEY (broadcast_id) REFERENCES broadcasts(id) ON DELETE CASCADE
	)`,
}

func Init(cfg Config) error {
	d, err := Open(cfg)
	if err != nil {
		return err
	}
	defaultDB = d
	return nil
}

func Open(cfg Config) (*DB, error) {
	if cfg.Path == "" {
		return nil, fmt.Errorf("storage: пустой путь к БД")
	}
	if cfg.Password == "" {
		return nil, fmt.Errorf("storage: пустой пароль")
	}
	if cfg.CipherPageSize == 0 {
		cfg.CipherPageSize = 4096
	}
	if err := os.MkdirAll(filepath.Dir(cfg.Path), 0700); err != nil {
		return nil, fmt.Errorf("storage: create database directory: %w", err)
	}

	// _pragma_key применяется к каждому соединению из пула автоматически.
	dsn := fmt.Sprintf(
		"file:%s?_pragma_key=%s&_pragma_cipher_page_size=%d&_busy_timeout=5000&_foreign_keys=on",
		cfg.Path,
		url.QueryEscape(cfg.Password),
		cfg.CipherPageSize,
	)

	sqlDB, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("storage: sql.Open: %w", err)
	}

	// SQLite плохо переносит параллельные писатели — ограничим пул.
	sqlDB.SetMaxOpenConns(1)

	if err := sqlDB.Ping(); err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("storage: ping: %w", err)
	}

	if err := applySchema(sqlDB); err != nil {
		sqlDB.Close()
		return nil, err
	}

	return &DB{DB: sqlDB, path: cfg.Path}, nil
}

// applySchema создаёт все таблицы и применяет лёгкие миграции в одной транзакции.
func applySchema(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("storage: begin: %w", err)
	}
	defer tx.Rollback()

	for i, stmt := range schema {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("storage: схема[%d]: %w", i, err)
		}
	}

	migrations := []struct {
		table  string
		column string
		ddl    string
	}{
		{"users", "must_change_password", `ALTER TABLE users ADD COLUMN must_change_password INTEGER NOT NULL DEFAULT 0`},
		{"temp_storage", "hash", `ALTER TABLE temp_storage ADD COLUMN hash TEXT NOT NULL DEFAULT ''`},
		{"temp_storage", "created_at", `ALTER TABLE temp_storage ADD COLUMN created_at TEXT NOT NULL DEFAULT ''`},
		{"scheduled_messages", "broadcast_id", `ALTER TABLE scheduled_messages ADD COLUMN broadcast_id INTEGER`},
		{"scheduled_messages", "started_at", `ALTER TABLE scheduled_messages ADD COLUMN started_at TEXT`},
	}
	for _, migration := range migrations {
		exists, err := columnExists(tx, migration.table, migration.column)
		if err != nil {
			return err
		}
		if !exists {
			if _, err := tx.Exec(migration.ddl); err != nil {
				return fmt.Errorf("storage: migrate %s.%s: %w", migration.table, migration.column, err)
			}
		}
	}

	indexes := []string{
		`CREATE INDEX IF NOT EXISTS idx_broadcasts_status ON broadcasts(status, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_broadcast_targets_broadcast ON broadcast_targets(broadcast_id, status)`,
		`CREATE INDEX IF NOT EXISTS idx_scheduled_status_time ON scheduled_messages(status, scheduled_at)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_temp_storage_hash ON temp_storage(hash) WHERE hash <> ''`,
	}
	for _, stmt := range indexes {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("storage: create index: %w", err)
		}
	}

	if err := migrateScheduledToUTC(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE temp_storage SET created_at = ? WHERE created_at = ''`,
		time.Now().UTC().Format(time.RFC3339)); err != nil {
		return fmt.Errorf("storage: backfill temp_storage.created_at: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("storage: commit: %w", err)
	}
	return nil
}

func columnExists(tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, fmt.Errorf("storage: inspect %s schema: %w", table, err)
	}
	defer rows.Close()

	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return false, fmt.Errorf("storage: inspect %s schema: %w", table, err)
		}
		if name == column {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("storage: inspect %s schema: %w", table, err)
	}
	return false, nil
}

// migrateScheduledToUTC переводит старые локальные значения scheduled_at
// в RFC3339 UTC. Новые записи сразу пишутся в UTC.
func migrateScheduledToUTC(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT id, scheduled_at FROM scheduled_messages WHERE scheduled_at NOT LIKE '%T%'`)
	if err != nil {
		return fmt.Errorf("storage: inspect scheduled timestamps: %w", err)
	}

	type legacy struct {
		id    int64
		value string
	}
	var pending []legacy
	for rows.Next() {
		var item legacy
		if err := rows.Scan(&item.id, &item.value); err != nil {
			rows.Close()
			return fmt.Errorf("storage: inspect scheduled timestamps: %w", err)
		}
		pending = append(pending, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("storage: inspect scheduled timestamps: %w", err)
	}
	rows.Close()

	for _, item := range pending {
		parsed, err := time.ParseInLocation("2006-01-02 15:04:05", item.value, time.Local)
		if err != nil {
			continue
		}
		if _, err := tx.Exec(`UPDATE scheduled_messages SET scheduled_at = ? WHERE id = ?`,
			parsed.UTC().Format(time.RFC3339), item.id); err != nil {
			return fmt.Errorf("storage: migrate scheduled timestamp: %w", err)
		}
	}
	return nil
}

// Close закрывает соединение.
func (d *DB) Close() error {
	if d == nil || d.DB == nil {
		return nil
	}
	return d.DB.Close()
}

// Path возвращает путь к файлу БД (удобно для логов).
func (d *DB) Path() string { return d.path }

func GetDB() *DB { return defaultDB }

//===================РАБОТА С БД==========================

//===================== CHATS ============================

func GetChats(id, street, house, uk string) ([]Chat, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}

	var conditions []string
	var params []interface{}

	if id != "" {
		conditions = append(conditions, "id = ?")
		params = append(params, id)
	}
	if street != "" {
		conditions = append(conditions, "address LIKE ?")
		params = append(params, "%"+street+"%")
	}
	if house != "" {
		conditions = append(conditions, "house = ?")
		params = append(params, house)
	}
	if uk != "" {
		conditions = append(conditions, "uk LIKE ?")
		params = append(params, "%"+uk+"%")
	}

	query := "SELECT id, address, street, house, uk FROM chats"
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	slog.Debug("database query", "query", query)

	rows, err := d.Query(query, params...)
	if err != nil {
		return nil, fmt.Errorf("ошибка при поиске чатов: %w", err)
	}
	defer rows.Close()

	var chats []Chat
	for rows.Next() {
		var c Chat
		if err := rows.Scan(&c.ID, &c.Address, &c.Street, &c.House, &c.UK); err != nil {
			return nil, err
		}
		chats = append(chats, c)
	}
	return chats, rows.Err()
}

func AddChat(id, address, street, house, uk string) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}
	_, err := d.Exec(
		`INSERT INTO chats(id, address, street, house, uk) VALUES(?, ?, ?, ?, ?)`,
		id, address, street, house, uk)
	return err
}

// DeleteChat удаляет чат по id и возвращает количество удалённых строк.
func DeleteChat(chatid string) (int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return 0, fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}

	res, err := d.Exec(
		`DELETE FROM chats WHERE id = ?`,
		chatid,
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// EditChat обновляет данные чата по id и возвращает количество изменённых строк.
// Если вернулось 0 — значит чата с таким id в таблице не было.
func EditChat(chatid, street, address, house, uk string) (int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return 0, fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}

	res, err := d.Exec(
		`UPDATE chats SET street = ?, address = ?, house = ?, uk = ? WHERE id = ?`,
		street, address, house, uk, chatid,
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func LookForChatID(chatID string) (bool, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return false, fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}

	var id string
	err := d.QueryRow(`SELECT id FROM chats WHERE id = ?`, chatID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

//================UNIC MESSAGES===================

// AddNewMessagesInf сохраняет информацию об отправленной рассылке.
func AddNewMessagesInf(mids []string, text string, names []string, sizes []int64, tokens []string, types []string, attFlag int) (int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return 0, fmt.Errorf("database: соединение не инициализировано")
	}

	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	today := time.Now().Format("2006-01-02")

	res, err := tx.Exec(
		`INSERT INTO unic_messages(text, attachments, date) VALUES(?, ?, ?)`,
		text, attFlag, today,
	)
	if err != nil {
		return 0, err
	}

	unicID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}

	for _, mid := range mids {
		if _, err := tx.Exec(
			`INSERT INTO all_messages(unic_id, self_id) VALUES(?, ?)`,
			unicID, mid,
		); err != nil {
			return 0, err
		}
	}

	if len(names) != len(tokens) || len(names) != len(sizes) || len(names) != len(types) {
		slog.Warn("attachment metadata lengths differ", "names_count", len(names), "token_count", len(tokens), "sizes_count", len(sizes), "types_count", len(types))
	}

	for i := range names {
		if i >= len(tokens) || i >= len(sizes) || i >= len(types) {
			slog.Warn("attachment metadata incomplete", "attachment_index", i)
			break
		}
		if _, err := tx.Exec(
			`INSERT INTO attachments(name, size, token, type, unic_id, date) VALUES(?, ?, ?, ?, ?, ?)`,
			names[i], sizes[i], tokens[i], types[i], unicID, today,
		); err != nil {
			slog.Error("failed to save attachment metadata", "error", err)
			return 0, err
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}

	return unicID, nil
}

func GetMessagesDB() ([]UnicMessage, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано")
	}

	// === Проход 1: только сообщения ===
	rows, err := d.Query(`SELECT unic_id, text, attachments, date FROM unic_messages`)
	if err != nil {
		return nil, err
	}

	var messages []UnicMessage
	for rows.Next() {
		var (
			m    UnicMessage
			flag int
		)
		if err := rows.Scan(&m.UnicID, &m.Text, &flag, &m.Date); err != nil {
			rows.Close()
			return nil, err
		}
		m.Attachments = []Attachment{}
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close() // ← закрываем ДО второго прохода, освобождаем соединение

	// === Проход 2: вложения для каждого сообщения ===
	for i := range messages {
		attRows, err := d.Query(
			`SELECT name, size, token, type, date FROM attachments WHERE unic_id = ?`,
			messages[i].UnicID)
		if err != nil {
			return nil, err
		}

		for attRows.Next() {
			var a Attachment
			if err := attRows.Scan(&a.Name, &a.Size, &a.Token, &a.Type, &a.Date); err != nil {
				attRows.Close()
				return nil, err
			}
			messages[i].Attachments = append(messages[i].Attachments, a)
		}
		if err := attRows.Err(); err != nil {
			attRows.Close()
			return nil, err
		}
		attRows.Close() // ← закрываем на каждой итерации, не через defer
	}

	return messages, nil
}

func UpdateUnicMessage(text string, attachments int, unicID int64) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}

	_, err := d.Exec(
		`UPDATE unic_messages SET text = ?, attachments = ? WHERE unic_id = ?`,
		text, attachments, unicID)
	return err
}

func DeleteMessagesInfByUnicID(unicID int64) (map[string]int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}

	slog.Info("deleting message records")

	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	res1, err := tx.Exec(`DELETE FROM all_messages WHERE unic_id = ?`, unicID)
	if err != nil {
		return nil, err
	}
	c1, _ := res1.RowsAffected()

	res2, err := tx.Exec(`DELETE FROM attachments WHERE unic_id = ?`, unicID)
	if err != nil {
		return nil, err
	}
	c2, _ := res2.RowsAffected()

	res3, err := tx.Exec(`DELETE FROM unic_messages WHERE unic_id = ?`, unicID)
	if err != nil {
		return nil, err
	}
	c3, _ := res3.RowsAffected()

	total := c1 + c2 + c3
	if total == 0 {
		slog.Info("no message records found")
	} else {
		slog.Info("message records deleted", "count", total)
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return map[string]int64{
		"unic_id":            unicID,
		"totalDeleted":       total,
		"allMessagesDeleted": c1,
		"attachmentsDeleted": c2,
		"unicMessageDeleted": c3,
	}, nil
}

//================ ALL MESSAGES ==================

func GetMidFromAllMessages(unicID int64) ([]string, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}

	rows, err := d.Query(`SELECT self_id FROM all_messages WHERE unic_id = ?`, unicID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		result = append(result, s)
	}
	return result, rows.Err()
}

// CleanOldMessages удаляет сообщения старше указанного числа дней.
func CleanOldMessages(days int) (map[string]int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}
	slog.Info("pruning message history", "retention_days", days)

	modifier := fmt.Sprintf("-%d days", days)

	rows, err := d.Query(
		`SELECT unic_id FROM unic_messages WHERE date < date('now', ?)`, modifier)
	if err != nil {
		return nil, err
	}

	var oldIDs []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		oldIDs = append(oldIDs, id)
	}
	rows.Close()

	if len(oldIDs) == 0 {
		slog.Info("message history is within retention")
		return map[string]int64{"cleaned": 0}, nil
	}

	placeholders := make([]string, len(oldIDs))
	args := make([]interface{}, len(oldIDs))
	for i, id := range oldIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	ph := strings.Join(placeholders, ", ")

	slog.Info("expired message records found", "count", len(oldIDs))

	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	res1, err := tx.Exec(`DELETE FROM all_messages WHERE unic_id IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	c1, _ := res1.RowsAffected()
	slog.Info("expired message links removed", "count", c1)

	res2, err := tx.Exec(`DELETE FROM attachments WHERE unic_id IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	c2, _ := res2.RowsAffected()
	slog.Info("expired attachments removed", "count", c2)

	res3, err := tx.Exec(`DELETE FROM unic_messages WHERE unic_id IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	c3, _ := res3.RowsAffected()
	slog.Info("expired messages removed", "count", c3)

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	slog.Info("message history pruning complete")

	return map[string]int64{
		"cleaned":             int64(len(oldIDs)),
		"allMessagesDeleted":  c1,
		"attachmentsDeleted":  c2,
		"unicMessagesDeleted": c3,
	}, nil
}

// DeleteAllMessages удаляет конкретные self_id у заданного unic_id.
func DeleteAllMessages(unicID int64, delitMessages []string) (int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return 0, fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}

	if len(delitMessages) == 0 {
		slog.Info("no message links requested for deletion")
		return 0, nil
	}

	slog.Info("deleting message links", "count", len(delitMessages))

	placeholders := make([]string, len(delitMessages))
	args := make([]interface{}, 0, len(delitMessages)+1)
	args = append(args, unicID)
	for i, m := range delitMessages {
		placeholders[i] = "?"
		args = append(args, m)
	}

	res, err := d.Exec(
		`DELETE FROM all_messages WHERE unic_id = ? AND self_id IN (`+
			strings.Join(placeholders, ", ")+`)`, args...)
	if err != nil {
		return 0, err
	}
	changes, _ := res.RowsAffected()
	slog.Info("message links deleted", "count", changes)
	return changes, nil
}

//=================TEMP STOREGE===================

func AddTempStorage(name string, size int64, token, typeStr, hash string) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}
	_, err := d.Exec(
		`INSERT INTO temp_storage(name, size, token, type, hash, created_at) VALUES(?, ?, ?, ?, ?, ?)`,
		name, size, token, typeStr, hash, time.Now().UTC().Format(time.RFC3339))
	return err
}

// GetTokenByHash возвращает токен ранее загруженного файла по SHA-256.
func GetTokenByHash(hash string) (string, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return "", fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}
	var token string
	err := d.QueryRow(`SELECT token FROM temp_storage WHERE hash = ? LIMIT 1`, hash).Scan(&token)
	return token, err
}

// GetTokensByHashes возвращает токены в порядке переданных hash-значений.
func GetTokensByHashes(hashes []string) ([]string, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}
	if len(hashes) == 0 {
		return nil, nil
	}
	hashesJSON, err := json.Marshal(hashes)
	if err != nil {
		return nil, err
	}
	rows, err := d.Query(
		`SELECT t.token
		 FROM json_each(?) h
		 JOIN temp_storage t ON t.hash = h.value
		 ORDER BY h.key`, string(hashesJSON))
	if err != nil {
		return nil, fmt.Errorf("ошибка при получении токенов по hash: %w", err)
	}
	defer rows.Close()

	var tokens []string
	for rows.Next() {
		var token string
		if err := rows.Scan(&token); err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
	}
	return tokens, rows.Err()
}

// CleanTempFilesByHash удаляет из temp_storage записи по SHA-256.
func CleanTempFilesByHash(hashes []string) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано")
	}
	if len(hashes) == 0 {
		return nil
	}
	hashesJSON, err := json.Marshal(hashes)
	if err != nil {
		return err
	}
	_, err = d.Exec(
		`DELETE FROM temp_storage WHERE hash IN (SELECT value FROM json_each(?))`,
		string(hashesJSON))
	return err
}

// CleanOldTempFiles удаляет записи temp_storage старше cutoff.
func CleanOldTempFiles(cutoff time.Time) (int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return 0, fmt.Errorf("database: соединение не инициализировано")
	}
	res, err := d.Exec(
		`DELETE FROM temp_storage WHERE created_at <> '' AND created_at < ?`,
		cutoff.UTC().Format(time.RFC3339))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func GetTokensFromTempStorage(names []string, sizes []int64, types []string) ([]string, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}

	if len(names) != len(sizes) || len(names) != len(types) {
		return nil, errors.New("все три массива должны быть одной длины")
	}

	namesJSON, err := json.Marshal(names)
	if err != nil {
		return nil, err
	}
	sizesJSON, err := json.Marshal(sizes)
	if err != nil {
		return nil, err
	}
	typesJSON, err := json.Marshal(types)
	if err != nil {
		return nil, err
	}

	query := `WITH triples AS (
		SELECT a.value AS a, b.value AS b, c.value AS c
		FROM json_each(?1) a
		JOIN json_each(?2) b ON a.key = b.key
		JOIN json_each(?3) c ON a.key = c.key
	)
	SELECT t.token
	FROM triples
	JOIN temp_storage t ON t.name = triples.a
	                   AND t.size = triples.b
	                   AND t.type = triples.c`

	rows, err := d.Query(query, string(namesJSON), string(sizesJSON), string(typesJSON))
	if err != nil {
		return nil, fmt.Errorf("ошибка при получении токена из временного хранилища: %w", err)
	}
	defer rows.Close()

	var tokens []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		tokens = append(tokens, t)
	}
	return tokens, rows.Err()
}

// CleanTempFiles удаляет из временного хранилища только те файлы,
// которые были успешно отправлены. Остальные остаются нетронутыми.
func CleanTempFiles(names []string, sizes []int64, types []string) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано")
	}

	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for i := range names {
		if i >= len(sizes) || i >= len(types) {
			break
		}
		_, err := tx.Exec(
			`DELETE FROM temp_storage WHERE name = ? AND size = ? AND type = ?`,
			names[i], sizes[i], types[i],
		)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

//================ ATTACHMENTS====================

func GetTokenFromAttachments(name string, size int64, typeStr string, unicID int64) (string, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return "", fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}

	var token string
	err := d.QueryRow(
		`SELECT token FROM attachments
		 WHERE name = ? AND size = ? AND type = ? AND unic_id = ?`,
		name, size, typeStr, unicID).Scan(&token)
	if err != nil {
		return "", err
	}
	return token, nil
}

func NotDeleteOldAttachments(oldTokens []string, unicID int64) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}

	tokensJSON, err := json.Marshal(oldTokens)
	if err != nil {
		return err
	}
	_, err = d.Exec(
		`DELETE FROM attachments
		 WHERE unic_id = ? AND token NOT IN (SELECT value FROM json_each(?))`,
		unicID, string(tokensJSON))
	return err
}

func AddNewAttachments(tokens []string, names []string, sizes []int64, types []string, unicID int64) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}

	var date string
	if err := d.QueryRow(
		`SELECT date FROM unic_messages WHERE unic_id = ?`, unicID).Scan(&date); err != nil {
		return err
	}

	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for i := range tokens {
		if i >= len(names) || i >= len(sizes) || i >= len(types) {
			break
		}
		if _, err := tx.Exec(
			`INSERT INTO attachments(name, size, token, type, unic_id, date) VALUES(?, ?, ?, ?, ?, ?)`,
			names[i], sizes[i], tokens[i], types[i], unicID, date); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ============================ SCHEDULED ============================

// AddScheduledMessage сохраняет новую запланированную рассылку.
// scheduledAt должен быть в RFC3339 UTC.
func AddScheduledMessage(userID int64, scheduledAt, payload string) (int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return 0, fmt.Errorf("database: соединение не инициализировано")
	}

	now := time.Now().UTC().Format(time.RFC3339)
	res, err := d.Exec(
		`INSERT INTO scheduled_messages(user_id, scheduled_at, payload, status, created_at) VALUES(?, ?, ?, 'pending', ?)`,
		userID, scheduledAt, payload, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ClaimDueScheduledMessages атомарно помечает созревшие задачи как sending.
func ClaimDueScheduledMessages(now time.Time, limit int) ([]ScheduledMessage, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано")
	}
	if limit <= 0 {
		limit = 100
	}

	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	rows, err := tx.Query(
		`SELECT id, user_id, scheduled_at, payload, status, created_at,
		        COALESCE(sent_at, ''), COALESCE(broadcast_id, 0), COALESCE(started_at, '')
		 FROM scheduled_messages
		 WHERE status = 'pending' AND scheduled_at <= ?
		 ORDER BY scheduled_at ASC
		 LIMIT ?`, now.UTC().Format(time.RFC3339), limit)
	if err != nil {
		return nil, err
	}

	var candidates []ScheduledMessage
	for rows.Next() {
		var m ScheduledMessage
		if err := rows.Scan(&m.ID, &m.UserID, &m.ScheduledAt, &m.Payload, &m.Status,
			&m.CreatedAt, &m.SentAt, &m.BroadcastID, &m.StartedAt); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, m)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	startedAt := now.UTC().Format(time.RFC3339)
	var claimed []ScheduledMessage
	for _, m := range candidates {
		res, err := tx.Exec(
			`UPDATE scheduled_messages SET status = 'sending', started_at = ? WHERE id = ? AND status = 'pending'`,
			startedAt, m.ID)
		if err != nil {
			return nil, err
		}
		if affected, _ := res.RowsAffected(); affected > 0 {
			m.Status = "sending"
			m.StartedAt = startedAt
			claimed = append(claimed, m)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return claimed, nil
}

// RecoverScheduledMessages чинит строки, застрявшие в sending после
// предыдущего запуска процесса. Если связанная рассылка уже завершена,
// статус синхронизируется с её результатом; если рассылки нет — задача
// возвращается в pending. Активные рассылки не трогаем: очередь сама
// выставит итоговый статус.
func RecoverScheduledMessages(now time.Time) (int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return 0, fmt.Errorf("database: соединение не инициализировано")
	}

	// Синхронизируем задачи, чья рассылка уже завершилась.
	if _, err := d.Exec(
		`UPDATE scheduled_messages
		 SET status = CASE WHEN (SELECT b.status FROM broadcasts b WHERE b.id = scheduled_messages.broadcast_id) = 'completed'
		                   THEN 'sent' ELSE 'error' END,
		     sent_at = CASE WHEN (SELECT b.status FROM broadcasts b WHERE b.id = scheduled_messages.broadcast_id) = 'completed'
		                    THEN ? ELSE sent_at END,
		     started_at = CASE WHEN (SELECT b.status FROM broadcasts b WHERE b.id = scheduled_messages.broadcast_id) = 'completed'
		                       THEN started_at ELSE NULL END
		 WHERE status = 'sending'
		   AND broadcast_id IS NOT NULL AND broadcast_id <> 0
		   AND EXISTS (
		       SELECT 1 FROM broadcasts b
		       WHERE b.id = scheduled_messages.broadcast_id
		         AND b.status NOT IN ('pending','running')
		   )`, now.UTC().Format(time.RFC3339)); err != nil {
		return 0, fmt.Errorf("database: reconcile scheduled messages: %w", err)
	}

	// Задачи без связанной рассылки безопасно вернуть в очередь.
	res, err := d.Exec(
		`UPDATE scheduled_messages SET status = 'pending', started_at = NULL
		 WHERE status = 'sending'
		   AND (broadcast_id IS NULL OR broadcast_id = 0
		        OR NOT EXISTS (SELECT 1 FROM broadcasts b WHERE b.id = scheduled_messages.broadcast_id))`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// GetScheduledMessages возвращает все запланированные рассылки (для UI).
func GetScheduledMessages(userID int64) ([]ScheduledMessage, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано")
	}

	rows, err := d.Query(
		`SELECT id, user_id, scheduled_at, payload, status, created_at,
		        COALESCE(sent_at, ''), COALESCE(broadcast_id, 0), COALESCE(started_at, '')
		 FROM scheduled_messages WHERE user_id = ?
		 ORDER BY scheduled_at ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []ScheduledMessage
	for rows.Next() {
		var m ScheduledMessage
		if err := rows.Scan(&m.ID, &m.UserID, &m.ScheduledAt, &m.Payload, &m.Status,
			&m.CreatedAt, &m.SentAt, &m.BroadcastID, &m.StartedAt); err != nil {
			return nil, err
		}
		result = append(result, m)
	}
	if result == nil {
		result = []ScheduledMessage{}
	}
	return result, rows.Err()
}

// MarkScheduledStatus обновляет статус задачи. Если status == "sent", ставит sent_at.
func MarkScheduledStatus(id int64, status string) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано")
	}

	if status == "sent" {
		_, err := d.Exec(
			`UPDATE scheduled_messages SET status = ?, sent_at = ? WHERE id = ?`,
			status, time.Now().UTC().Format(time.RFC3339), id)
		return err
	}
	_, err := d.Exec(`UPDATE scheduled_messages SET status = ?, started_at = NULL WHERE id = ?`, status, id)
	return err
}

// SetScheduledBroadcast связывает задачу расписания с заданием очереди.
func SetScheduledBroadcast(id, broadcastID int64) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано")
	}
	_, err := d.Exec(`UPDATE scheduled_messages SET broadcast_id = ? WHERE id = ?`, broadcastID, id)
	return err
}

// DeleteScheduledMessage удаляет задачу по id.
// Разрешает удалять только pending и error.
func DeleteScheduledMessage(id, userID int64) (int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return 0, fmt.Errorf("database: соединение не инициализировано")
	}
	res, err := d.Exec(
		`DELETE FROM scheduled_messages WHERE id = ? AND user_id = ? AND status IN ('pending','error')`, id, userID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ============================ BROADCAST QUEUE ============================

// CreateBroadcast создаёт задание и список адресатов в одной транзакции.
func CreateBroadcast(userID int64, kind, payload string, chatIDs []string, scheduledID int64) (int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return 0, fmt.Errorf("database: соединение не инициализировано")
	}
	if len(chatIDs) == 0 {
		return 0, errors.New("broadcast: пустой список чатов")
	}

	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.Exec(
		`INSERT INTO broadcasts(user_id, kind, payload, status, total, scheduled_id, created_at)
		 VALUES(?, ?, ?, 'pending', ?, NULLIF(?, 0), ?)`,
		userID, kind, payload, len(chatIDs), scheduledID, now)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}

	for _, chatID := range chatIDs {
		if _, err := tx.Exec(
			`INSERT INTO broadcast_targets(broadcast_id, chat_id, status, updated_at) VALUES(?, ?, 'pending', ?)`,
			id, chatID, now); err != nil {
			return 0, err
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

func scanBroadcast(scanner interface{ Scan(...any) error }) (*Broadcast, error) {
	var b Broadcast
	err := scanner.Scan(&b.ID, &b.UserID, &b.Kind, &b.Payload, &b.Status, &b.Total,
		&b.Sent, &b.Failed, &b.ScheduledID, &b.HistoryID, &b.CreatedAt, &b.StartedAt, &b.FinishedAt)
	if err != nil {
		return nil, err
	}
	return &b, nil
}

const broadcastColumns = `id, user_id, kind, payload, status, total, sent, failed,
	COALESCE(scheduled_id, 0), COALESCE(history_id, 0), created_at,
	COALESCE(started_at, ''), COALESCE(finished_at, '')`

// GetBroadcast возвращает задание по id.
func GetBroadcast(id int64) (*Broadcast, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано")
	}
	return scanBroadcast(d.QueryRow(`SELECT `+broadcastColumns+` FROM broadcasts WHERE id = ?`, id))
}

// GetBroadcastForUser возвращает задание, только если оно принадлежит пользователю.
func GetBroadcastForUser(id, userID int64) (*Broadcast, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано")
	}
	return scanBroadcast(d.QueryRow(
		`SELECT `+broadcastColumns+` FROM broadcasts WHERE id = ? AND user_id = ?`, id, userID))
}

// GetPendingTargets возвращает адресатов, ожидающих отправки.
func GetPendingTargets(broadcastID int64) ([]BroadcastTarget, error) {
	return getTargets(broadcastID, `status = 'pending'`)
}

// GetBroadcastTargets возвращает всех адресатов задания.
func GetBroadcastTargets(broadcastID int64) ([]BroadcastTarget, error) {
	return getTargets(broadcastID, `1 = 1`)
}

func getTargets(broadcastID int64, condition string) ([]BroadcastTarget, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано")
	}
	rows, err := d.Query(
		`SELECT id, broadcast_id, chat_id, status, mid, error, attempts, updated_at
		 FROM broadcast_targets WHERE broadcast_id = ? AND `+condition+` ORDER BY id`,
		broadcastID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var targets []BroadcastTarget
	for rows.Next() {
		var t BroadcastTarget
		if err := rows.Scan(&t.ID, &t.BroadcastID, &t.ChatID, &t.Status, &t.Mid,
			&t.Error, &t.Attempts, &t.UpdatedAt); err != nil {
			return nil, err
		}
		targets = append(targets, t)
	}
	return targets, rows.Err()
}

// MarkBroadcastRunning переводит задание из pending в running.
func MarkBroadcastRunning(id int64) (bool, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return false, fmt.Errorf("database: соединение не инициализировано")
	}
	res, err := d.Exec(
		`UPDATE broadcasts SET status = 'running', started_at = ?
		 WHERE id = ? AND status = 'pending'`,
		time.Now().UTC().Format(time.RFC3339), id)
	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	return affected > 0, nil
}

// UpdateBroadcastTarget сохраняет результат отправки в конкретный чат.
func UpdateBroadcastTarget(targetID int64, status, mid, errMessage string, attempts int) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано")
	}
	_, err := d.Exec(
		`UPDATE broadcast_targets SET status = ?, mid = ?, error = ?, attempts = ?, updated_at = ?
		 WHERE id = ?`,
		status, mid, errMessage, attempts, time.Now().UTC().Format(time.RFC3339), targetID)
	return err
}

// FinalizeBroadcast фиксирует итоговый статус и пересчитывает счётчики.
func FinalizeBroadcast(id int64, status string) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано")
	}
	_, err := d.Exec(
		`UPDATE broadcasts SET
			status = ?,
			sent = (SELECT COUNT(*) FROM broadcast_targets WHERE broadcast_id = ? AND status = 'sent'),
			failed = (SELECT COUNT(*) FROM broadcast_targets WHERE broadcast_id = ? AND status = 'error'),
			finished_at = ?
		 WHERE id = ?`,
		status, id, id, time.Now().UTC().Format(time.RFC3339), id)
	return err
}

// SetBroadcastHistory связывает задание с записью истории сообщений.
func SetBroadcastHistory(id, unicID int64) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано")
	}
	_, err := d.Exec(`UPDATE broadcasts SET history_id = ? WHERE id = ?`, unicID, id)
	return err
}

// CancelBroadcast отменяет задание владельца и помечает неотправленные цели.
func CancelBroadcast(id, userID int64) (bool, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return false, fmt.Errorf("database: соединение не инициализировано")
	}
	tx, err := d.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	res, err := tx.Exec(
		`UPDATE broadcasts SET status = 'cancelled', finished_at = ?
		 WHERE id = ? AND user_id = ? AND status IN ('pending','running')`,
		time.Now().UTC().Format(time.RFC3339), id, userID)
	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return false, nil
	}
	if _, err := tx.Exec(
		`UPDATE broadcast_targets SET status = 'cancelled', updated_at = ?
		 WHERE broadcast_id = ? AND status = 'pending'`,
		time.Now().UTC().Format(time.RFC3339), id); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// ErrBroadcastActive возвращается, когда задание ещё выполняется.
var ErrBroadcastActive = errors.New("broadcast is still running")

// RetryFailedBroadcast возвращает ошибочные цели в pending и перезапускает задание.
func RetryFailedBroadcast(id, userID int64) (int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return 0, fmt.Errorf("database: соединение не инициализировано")
	}
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var owner int64
	var status string
	if err := tx.QueryRow(`SELECT user_id, status FROM broadcasts WHERE id = ?`, id).Scan(&owner, &status); err != nil {
		return 0, err
	}
	if owner != userID {
		return 0, sql.ErrNoRows
	}
	if status != "partial" && status != "failed" && status != "completed" && status != "cancelled" {
		return 0, ErrBroadcastActive
	}

	res, err := tx.Exec(
		`UPDATE broadcast_targets SET status = 'pending', error = '', updated_at = ?
		 WHERE broadcast_id = ? AND status = 'error'`,
		time.Now().UTC().Format(time.RFC3339), id)
	if err != nil {
		return 0, err
	}
	count, _ := res.RowsAffected()
	if count == 0 {
		return 0, nil
	}
	if _, err := tx.Exec(
		`UPDATE broadcasts SET status = 'pending', finished_at = NULL WHERE id = ?`, id); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}

// GetPendingBroadcasts возвращает задания, поставленные в очередь, но ещё
// не запущенные. Используется для восстановления после перезапуска.
func GetPendingBroadcasts() ([]int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано")
	}
	rows, err := d.Query(`SELECT id FROM broadcasts WHERE status = 'pending' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// RecoverRunningBroadcasts возвращает все задания, оставшиеся в running
// после предыдущего запуска процесса, обратно в pending. При старте
// процесса других исполнителей нет, поэтому ждать таймаут не нужно.
func RecoverRunningBroadcasts(now time.Time) ([]int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано")
	}

	rows, err := d.Query(
		`SELECT id FROM broadcasts
		 WHERE status = 'running' AND started_at IS NOT NULL AND started_at <> '' AND started_at < ?`,
		now.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	if len(ids) == 0 {
		return nil, nil
	}
	if _, err := d.Exec(
		`UPDATE broadcasts SET status = 'pending', started_at = NULL
		 WHERE status = 'running' AND started_at IS NOT NULL AND started_at <> '' AND started_at < ?`,
		now.UTC().Format(time.RFC3339)); err != nil {
		return nil, err
	}
	return ids, nil
}

// AppendMidsToUnic добавляет mid к существующей записи истории.
func AppendMidsToUnic(unicID int64, mids []string) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано")
	}
	if len(mids) == 0 {
		return nil
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, mid := range mids {
		if _, err := tx.Exec(
			`INSERT INTO all_messages(unic_id, self_id) VALUES(?, ?)`, unicID, mid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UpdateUserPassword обновляет хеш пароля пользователя по его ID.
func UpdateUserPassword(userID int64, newHash, currentToken string) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано")
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE users SET password_hash = ?, must_change_password = 0 WHERE id = ?`, newHash, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id = ? AND token != ?`, userID, currentToken); err != nil {
		return err
	}
	return tx.Commit()
}
