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
	UserID      int64  `json:"user_id"` // <-- ДОБАВИЛИ
	ScheduledAt string `json:"scheduled_at"`
	Payload     string `json:"payload"`
	Status      string `json:"status"`
	CreatedAt   string `json:"created_at"`
	SentAt      string `json:"sent_at,omitempty"`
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
		type TEXT NOT NULL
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
		user_id INTEGER, -- <-- ДОБАВИЛИ ЭТО
		scheduled_at TEXT NOT NULL,
		payload TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','sending','sent','error')),
		created_at TEXT NOT NULL,
		sent_at TEXT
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

// applySchema создаёт все таблицы в одной транзакции.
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

	rows, err := tx.Query(`PRAGMA table_info(users)`)
	if err != nil {
		return fmt.Errorf("storage: inspect users schema: %w", err)
	}
	hasMustChangePassword := false
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			rows.Close()
			return fmt.Errorf("storage: inspect users schema: %w", err)
		}
		if name == "must_change_password" {
			hasMustChangePassword = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("storage: inspect users schema: %w", err)
	}
	rows.Close()
	if !hasMustChangePassword {
		if _, err := tx.Exec(`ALTER TABLE users ADD COLUMN must_change_password INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("storage: migrate users.must_change_password: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("storage: commit: %w", err)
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

func AddTempStorage(name string, size int64, token, typeStr string) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}
	_, err := d.Exec(
		`INSERT INTO temp_storage(name, size, token, type) VALUES(?, ?, ?, ?)`,
		name, size, token, typeStr)
	return err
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

	for i, _ := range tokens {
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
func AddScheduledMessage(userID int64, scheduledAt, payload string) (int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return 0, fmt.Errorf("database: соединение не инициализировано")
	}

	today := time.Now().Format("2006-01-02 15:04:05")
	res, err := d.Exec(
		`INSERT INTO scheduled_messages(user_id, scheduled_at, payload, status, created_at) VALUES(?, ?, ?, 'pending', ?)`,
		userID, scheduledAt, payload, today)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// GetDueScheduledMessages возвращает все pending-задачи, время которых уже наступило.
func GetDueScheduledMessages() ([]ScheduledMessage, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано")
	}

	rows, err := d.Query(
		`SELECT id, user_id, scheduled_at, payload, status, created_at, COALESCE(sent_at, '')
		 FROM scheduled_messages
		 WHERE status = 'pending' AND scheduled_at <= datetime('now','localtime')
		 ORDER BY scheduled_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []ScheduledMessage
	for rows.Next() {
		var m ScheduledMessage
		if err := rows.Scan(&m.ID, &m.UserID, &m.ScheduledAt, &m.Payload, &m.Status, &m.CreatedAt, &m.SentAt); err != nil {
			return nil, err
		}
		result = append(result, m)
	}
	return result, rows.Err()
}

// GetScheduledMessages возвращает все запланированные рассылки (для UI).
func GetScheduledMessages(userID int64) ([]ScheduledMessage, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано")
	}

	rows, err := d.Query(
		`SELECT id, user_id, scheduled_at, payload, status, created_at, COALESCE(sent_at, '')
		 FROM scheduled_messages WHERE user_id = ?
		 ORDER BY scheduled_at ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []ScheduledMessage
	for rows.Next() {
		var m ScheduledMessage
		if err := rows.Scan(&m.ID, &m.UserID, &m.ScheduledAt, &m.Payload, &m.Status, &m.CreatedAt, &m.SentAt); err != nil {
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
			`UPDATE scheduled_messages SET status = ?, sent_at = datetime('now','localtime') WHERE id = ?`,
			status, id)
		return err
	}
	_, err := d.Exec(`UPDATE scheduled_messages SET status = ? WHERE id = ?`, status, id)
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
