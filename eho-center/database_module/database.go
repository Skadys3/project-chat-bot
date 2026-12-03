package database

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"eho-center/migrations"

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
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Token string `json:"token"`
	Type  string `json:"type"`
	Date  string `json:"date,omitempty"`
}

type NewAttachment struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Token string `json:"token"`
	Type  string `json:"type"`
}

// MessageOperation is a durable edit or delete request.
type MessageOperation struct {
	ID         int64  `json:"id"`
	UserID     int64  `json:"user_id"`
	Kind       string `json:"kind"`
	UnicID     int64  `json:"unic_id"`
	Payload    string `json:"-"`
	Status     string `json:"status"`
	CreatedAt  string `json:"created_at"`
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
	Total      int    `json:"total"`
	Current    int    `json:"current"`
	Failed     int    `json:"failed"`
}

type MessageOperationTarget struct {
	ID       int64  `json:"id"`
	Mid      string `json:"mid"`
	Status   string `json:"status"`
	Error    string `json:"error,omitempty"`
	Attempts int    `json:"attempts"`
}

type UnicMessage struct {
	UnicID      int64        `json:"unic_id"`
	Text        string       `json:"text"`
	Date        string       `json:"date"`
	Attachments []Attachment `json:"attachments"`
}

var defaultDB *DB

const UploadCacheTTL = 7 * 24 * time.Hour

// ErrNotADatabase означает, что файл существует, но SQLCipher не смог его
// расшифровать. Почти всегда это неверный DB_PASSWORD, а не повреждение:
// файл нельзя пересоздавать, пока не проверен прежний пароль.
var ErrNotADatabase = errors.New("database file cannot be decrypted")

// ErrOperationActive означает, что по этой записи уже выполняется операция.
var ErrOperationActive = errors.New("message operation already active")

// isNotADatabaseError распознаёт ответ SQLCipher на неверный ключ.
func isNotADatabaseError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "file is not a database")
}

// isActiveOperationError распознаёт нарушение уникального индекса активной
// операции по истории.
func isActiveOperationError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint failed") && strings.Contains(msg, "message_ops.unic_id")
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
	dsn := databaseDSN(cfg.Path, cfg.Password, cfg.CipherPageSize)

	sqlDB, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("storage: sql.Open: %w", err)
	}

	// SQLCipher и очередь рассылки требуют предсказуемого порядка записи.
	// WAL уже включён в DSN, но пул из одного соединения оставлен осознанно:
	// так исключены гонки между планировщиком, очередью и HTTP-обработчиками.
	// При необходимости масштабирования чтения значение можно поднять до 2–4.
	sqlDB.SetMaxOpenConns(1)

	if err := sqlDB.Ping(); err != nil {
		sqlDB.Close()
		if isNotADatabaseError(err) {
			// Оба %w: classifyDatabaseOpenError проверяет errors.Is по
			// ErrNotADatabase, а исходная ошибка sqlite остаётся в цепочке.
			return nil, fmt.Errorf("storage: ping: %w: %w", ErrNotADatabase, err)
		}
		return nil, fmt.Errorf("storage: ping: %w", err)
	}

	if err := applyMigrations(sqlDB); err != nil {
		sqlDB.Close()
		return nil, err
	}

	return &DB{DB: sqlDB, path: cfg.Path}, nil
}

func databaseDSN(path, password string, cipherPageSize int) string {
	fileURL := sqliteFileURL(path)
	query := url.Values{}
	query.Set("_pragma_key", password)
	query.Set("_pragma_cipher_page_size", strconv.Itoa(cipherPageSize))
	query.Set("_busy_timeout", "5000")
	query.Set("_foreign_keys", "on")
	query.Set("_journal_mode", "WAL")
	query.Set("_synchronous", "NORMAL")
	fileURL.RawQuery = query.Encode()
	return fileURL.String()
}

func readOnlyDatabaseDSN(path, password string) string {
	fileURL := sqliteFileURL(path)
	query := url.Values{}
	query.Set("mode", "ro")
	query.Set("_pragma_key", password)
	query.Set("_busy_timeout", "5000")
	fileURL.RawQuery = query.Encode()
	return fileURL.String()
}

func sqliteFileURL(path string) url.URL {
	path = filepath.ToSlash(path)
	if len(path) >= 3 && path[1] == ':' && path[2] == '/' {
		path = "/" + path
	}
	return url.URL{Scheme: "file", Path: path}
}

// applyMigrations применяет встроенные SQL-миграции, каждую в своей транзакции.
// Уже применённые версии фиксируются в schema_migrations.
func applyMigrations(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations(
		version    TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("storage: create schema_migrations: %w", err)
	}

	entries, err := migrations.FS.ReadDir(".")
	if err != nil {
		return fmt.Errorf("storage: read migrations: %w", err)
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)

	for _, name := range names {
		var applied int
		if err := db.QueryRow(
			`SELECT COUNT(1) FROM schema_migrations WHERE version = ?`, name,
		).Scan(&applied); err != nil {
			return fmt.Errorf("storage: check migration %s: %w", name, err)
		}
		if applied > 0 {
			continue
		}

		script, err := migrations.FS.ReadFile(name)
		if err != nil {
			return fmt.Errorf("storage: read migration %s: %w", name, err)
		}
		if err := runMigration(db, name, string(script)); err != nil {
			return err
		}
	}

	return migrateScheduledToUTC(db)
}

func runMigration(db *sql.DB, name, script string) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("storage: begin migration %s: %w", name, err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, stmt := range splitSQLStatements(script) {
		if table, column, ok := addColumnTarget(stmt); ok {
			exists, err := columnExists(tx, table, column)
			if err != nil {
				return err
			}
			if exists {
				continue
			}
		}
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("storage: migration %s: %w", name, err)
		}
	}

	if _, err := tx.Exec(
		`INSERT INTO schema_migrations(version, applied_at) VALUES(?, ?)`,
		name, time.Now().UTC().Format(time.RFC3339),
	); err != nil {
		return fmt.Errorf("storage: record migration %s: %w", name, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("storage: commit migration %s: %w", name, err)
	}
	return nil
}

// splitSQLStatements делит скрипт на отдельные выражения. Миграции не содержат
// "--" внутри строковых литералов, поэтому построчное удаление комментариев
// безопасно.
func splitSQLStatements(script string) []string {
	var cleaned strings.Builder
	for _, line := range strings.Split(script, "\n") {
		if idx := strings.Index(line, "--"); idx >= 0 {
			line = line[:idx]
		}
		cleaned.WriteString(line)
		cleaned.WriteString("\n")
	}

	var statements []string
	for _, chunk := range strings.Split(cleaned.String(), ";") {
		if stmt := strings.TrimSpace(chunk); stmt != "" {
			statements = append(statements, stmt)
		}
	}
	return statements
}

// addColumnTarget распознаёт ALTER TABLE ... ADD COLUMN, чтобы не выполнять
// его повторно на базе, где колонка уже существует.
func addColumnTarget(stmt string) (table, column string, ok bool) {
	fields := strings.Fields(stmt)
	if len(fields) < 6 {
		return "", "", false
	}
	if !strings.EqualFold(fields[0], "ALTER") ||
		!strings.EqualFold(fields[1], "TABLE") ||
		!strings.EqualFold(fields[3], "ADD") ||
		!strings.EqualFold(fields[4], "COLUMN") {
		return "", "", false
	}
	table = strings.Trim(fields[2], "\"`")
	column = strings.Trim(fields[5], "\"`")
	if table == "" || column == "" {
		return "", "", false
	}
	return table, column, true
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
// в RFC3339 UTC. Новые записи сразу пишутся в UTC. Функция идемпотентна.
func migrateScheduledToUTC(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("storage: begin scheduled timestamp migration: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.Query(`SELECT id, scheduled_at FROM scheduled_messages WHERE scheduled_at NOT LIKE '%T%'`)
	if err != nil {
		return fmt.Errorf("storage: inspect scheduled timestamps: %w", err)
	}
	defer rows.Close()

	type scheduledTimestamp struct {
		id    int64
		value string
	}
	var pending []scheduledTimestamp
	for rows.Next() {
		var item scheduledTimestamp
		if err := rows.Scan(&item.id, &item.value); err != nil {
			return fmt.Errorf("storage: inspect scheduled timestamps: %w", err)
		}
		pending = append(pending, item)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("storage: inspect scheduled timestamps: %w", err)
	}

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
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("storage: commit scheduled timestamp migration: %w", err)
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

// MaxChatIDLength — максимальная длина ID чата, которую принимает БД.
const MaxChatIDLength = 64

// NormalizeChatID обрезает пробелы и проверяет ID чата. Формат больше не
// фиксируется на 15 символах: важны непустота, длина до 64 символов и
// отсутствие пробелов/управляющих символов.
func NormalizeChatID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if id == "" {
		return "", errors.New("ID чата не может быть пустым")
	}
	if utf8.RuneCountInString(id) > MaxChatIDLength {
		return "", fmt.Errorf("ID чата длиннее %d символов", MaxChatIDLength)
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return "", errors.New("ID чата не должен содержать пробелы и управляющие символы")
		}
	}
	return id, nil
}

// escapeLike готовит шаблон LIKE с ESCAPE '\': спецсимволы %, _ и сам
// обратный слэш экранируются, чтобы поиск "50%" не превращался в маску.
func escapeLike(value string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(value)
	return "%" + escaped + "%"
}

// GetChatsPage возвращает страницу чатов и общее количество подходящих строк.
// address и street ищутся по одноимённым колонкам независимо друг от друга.
// limit <= 0 означает отсутствие ограничения (для внутренних вызовов).
func GetChatsPage(id, address, street, house, uk string, limit, offset int) ([]Chat, int, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, 0, fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}

	var conditions []string
	var params []interface{}

	if id != "" {
		conditions = append(conditions, "id = ?")
		params = append(params, id)
	}
	if address != "" {
		conditions = append(conditions, `address LIKE ? ESCAPE '\'`)
		params = append(params, escapeLike(address))
	}
	if street != "" {
		conditions = append(conditions, `street LIKE ? ESCAPE '\'`)
		params = append(params, escapeLike(street))
	}
	if house != "" {
		conditions = append(conditions, "house = ?")
		params = append(params, house)
	}
	if uk != "" {
		conditions = append(conditions, `uk LIKE ? ESCAPE '\'`)
		params = append(params, escapeLike(uk))
	}

	where := ""
	if len(conditions) > 0 {
		where = " WHERE " + strings.Join(conditions, " AND ")
	}

	var total int
	if err := d.QueryRow("SELECT COUNT(*) FROM chats"+where, params...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("ошибка при подсчёте чатов: %w", err)
	}

	query := "SELECT id, address, street, house, uk FROM chats" + where + " ORDER BY id"
	args := append([]interface{}{}, params...)
	if limit > 0 {
		query += " LIMIT ? OFFSET ?"
		args = append(args, limit, offset)
	}
	slog.Debug("database query", "query", query)

	rows, err := d.Query(query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("ошибка при поиске чатов: %w", err)
	}
	defer rows.Close()

	chats := []Chat{}
	for rows.Next() {
		var c Chat
		if err := rows.Scan(&c.ID, &c.Address, &c.Street, &c.House, &c.UK); err != nil {
			return nil, 0, err
		}
		chats = append(chats, c)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return chats, total, nil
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

// MissingChatIDs возвращает идентификаторы из ids, которых нет в таблице
// chats. Порядок входного списка сохраняется. Запросы идут порциями, чтобы
// не упереться в лимит параметров SQLite при большой рассылке.
func MissingChatIDs(ids []string) ([]string, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}
	if len(ids) == 0 {
		return nil, nil
	}

	known := make(map[string]struct{}, len(ids))
	const chunkSize = 400
	for start := 0; start < len(ids); start += chunkSize {
		end := start + chunkSize
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]interface{}, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			args[i] = id
		}
		err := func() error {
			rows, err := d.Query(`SELECT id FROM chats WHERE id IN (`+strings.Join(placeholders, ", ")+`)`, args...)
			if err != nil {
				return err
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					return err
				}
				known[id] = struct{}{}
			}
			return rows.Err()
		}()
		if err != nil {
			return nil, err
		}
	}

	missing := make([]string, 0)
	for _, id := range ids {
		if _, ok := known[id]; !ok {
			missing = append(missing, id)
		}
	}
	return missing, nil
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
	defer func() { _ = tx.Rollback() }()

	// Дату храним в UTC: retention сравнивает её с date('now'), которая в
	// SQLite всегда UTC. Иначе в не-UTC поясе запись могла бы удалиться на
	// день раньше срока.
	today := time.Now().UTC().Format("2006-01-02")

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
		// OR IGNORE: mid может быть уже записан при повторном
		// сохранении истории после отмены или рестарта.
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO all_messages(unic_id, self_id) VALUES(?, ?)`,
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

// GetMessagesPage возвращает страницу истории рассылок и общее количество
// сообщений с учётом фильтра по датам (формат YYYY-MM-DD). Вложения
// загружаются одним запросом, без N+1.
func GetMessagesPage(limit, offset int, dateFrom, dateTo string) ([]UnicMessage, int, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, 0, fmt.Errorf("database: соединение не инициализировано")
	}

	var conditions []string
	var params []interface{}
	if dateFrom != "" {
		conditions = append(conditions, "date >= ?")
		params = append(params, dateFrom)
	}
	if dateTo != "" {
		conditions = append(conditions, "date <= ?")
		params = append(params, dateTo)
	}
	where := ""
	if len(conditions) > 0 {
		where = " WHERE " + strings.Join(conditions, " AND ")
	}

	var total int
	if err := d.QueryRow("SELECT COUNT(*) FROM unic_messages"+where, params...).Scan(&total); err != nil {
		return nil, 0, err
	}

	query := "SELECT unic_id, text, attachments, date FROM unic_messages" + where +
		" ORDER BY unic_id DESC"
	args := append([]interface{}{}, params...)
	if limit > 0 {
		query += " LIMIT ? OFFSET ?"
		args = append(args, limit, offset)
	}

	rows, err := d.Query(query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	messages := []UnicMessage{}
	for rows.Next() {
		var (
			m    UnicMessage
			flag int
		)
		if err := rows.Scan(&m.UnicID, &m.Text, &flag, &m.Date); err != nil {
			return nil, 0, err
		}
		m.Attachments = []Attachment{}
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	if err := loadAttachments(d, messages); err != nil {
		return nil, 0, err
	}
	return messages, total, nil
}

// loadAttachments одним запросом подгружает вложения для набора сообщений.
func loadAttachments(d *DB, messages []UnicMessage) error {
	if len(messages) == 0 {
		return nil
	}

	placeholders := make([]string, len(messages))
	args := make([]interface{}, len(messages))
	positions := make(map[int64]int, len(messages))
	for i := range messages {
		placeholders[i] = "?"
		args[i] = messages[i].UnicID
		positions[messages[i].UnicID] = i
	}

	rows, err := d.Query(
		`SELECT unic_id, id, name, size, token, type, date FROM attachments WHERE unic_id IN (`+
			strings.Join(placeholders, ",")+`) ORDER BY unic_id, id`,
		args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			unicID int64
			a      Attachment
		)
		if err := rows.Scan(&unicID, &a.ID, &a.Name, &a.Size, &a.Token, &a.Type, &a.Date); err != nil {
			return err
		}
		if i, ok := positions[unicID]; ok {
			messages[i].Attachments = append(messages[i].Attachments, a)
		}
	}
	return rows.Err()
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
	defer func() { _ = tx.Rollback() }()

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

func HistoryExists(unicID int64) (bool, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return false, fmt.Errorf("database: not initialized")
	}
	var exists int
	err := d.QueryRow(`SELECT EXISTS(SELECT 1 FROM unic_messages WHERE unic_id=?)`, unicID).Scan(&exists)
	return exists == 1, err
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
	defer rows.Close()

	var oldIDs []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		oldIDs = append(oldIDs, id)
	}
	// Без проверки rows.Err ошибка чтения осталась бы незамеченной:
	// удаление продолжилось бы по неполному списку идентификаторов.
	if err := rows.Err(); err != nil {
		return nil, err
	}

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
	defer func() { _ = tx.Rollback() }()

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
	err := d.QueryRow(
		`SELECT token FROM temp_storage WHERE hash = ? AND created_at >= ? LIMIT 1`,
		hash, time.Now().UTC().Add(-UploadCacheTTL).Format(time.RFC3339),
	).Scan(&token)
	return token, err
}

// GetUploadsByHashes возвращает параметры ранее загруженных файлов по SHA-256
// в порядке переданных hash. Отсутствующие hash пропускаются: вызывающий код
// видит несовпадение длины и сообщает об устаревшем кеше загрузок.
func GetUploadsByHashes(hashes []string) ([]NewAttachment, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}
	if len(hashes) == 0 {
		return nil, nil
	}

	cutoff := time.Now().UTC().Add(-UploadCacheTTL).Format(time.RFC3339)
	uploads := make([]NewAttachment, 0, len(hashes))
	seen := make(map[string]struct{}, len(hashes))
	for _, hash := range hashes {
		if _, ok := seen[hash]; ok {
			continue
		}
		seen[hash] = struct{}{}
		var upload NewAttachment
		err := d.QueryRow(
			`SELECT name, size, token, type FROM temp_storage WHERE hash = ? AND created_at >= ? LIMIT 1`, hash, cutoff).
			Scan(&upload.Name, &upload.Size, &upload.Token, &upload.Type)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("ошибка при получении вложений по hash: %w", err)
		}
		uploads = append(uploads, upload)
	}
	return uploads, nil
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
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for _, hash := range hashes {
		if _, err := tx.Exec(`DELETE FROM temp_storage WHERE hash = ?`, hash); err != nil {
			return err
		}
	}
	return tx.Commit()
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

//================ ATTACHMENTS====================

func GetAttachmentsByIDs(ids []int64, unicID int64) ([]Attachment, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}
	attachments := make([]Attachment, 0, len(ids))
	seen := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		var attachment Attachment
		err := d.QueryRow(
			`SELECT id, name, size, token, type, date FROM attachments WHERE id = ? AND unic_id = ?`,
			id, unicID,
		).Scan(&attachment.ID, &attachment.Name, &attachment.Size, &attachment.Token, &attachment.Type, &attachment.Date)
		if err != nil {
			return nil, err
		}
		attachments = append(attachments, attachment)
	}
	return attachments, nil
}

func NotDeleteOldAttachments(oldTokens []string, unicID int64) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано (вызван ли database.Init?)")
	}

	if len(oldTokens) == 0 {
		_, err := d.Exec(`DELETE FROM attachments WHERE unic_id = ?`, unicID)
		return err
	}

	placeholders := make([]string, len(oldTokens))
	args := make([]interface{}, 0, len(oldTokens)+1)
	args = append(args, unicID)
	for i, token := range oldTokens {
		placeholders[i] = "?"
		args = append(args, token)
	}
	_, err := d.Exec(
		`DELETE FROM attachments
		 WHERE unic_id = ? AND token NOT IN (`+strings.Join(placeholders, ",")+`)`,
		args...)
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
	defer func() { _ = tx.Rollback() }()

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

func ReplaceAttachments(keepIDs []int64, uploads []NewAttachment, unicID int64) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано")
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if len(keepIDs) == 0 {
		if _, err := tx.Exec(`DELETE FROM attachments WHERE unic_id = ?`, unicID); err != nil {
			return err
		}
	} else {
		placeholders := make([]string, len(keepIDs))
		args := make([]any, 0, len(keepIDs)+1)
		args = append(args, unicID)
		for i, id := range keepIDs {
			placeholders[i] = "?"
			args = append(args, id)
		}
		if _, err := tx.Exec(`DELETE FROM attachments WHERE unic_id = ? AND id NOT IN (`+strings.Join(placeholders, ",")+")", args...); err != nil {
			return err
		}
	}
	var date string
	if err := tx.QueryRow(`SELECT date FROM unic_messages WHERE unic_id = ?`, unicID).Scan(&date); err != nil {
		return err
	}
	for _, upload := range uploads {
		if _, err := tx.Exec(
			`INSERT INTO attachments(name, size, token, type, unic_id, date) VALUES(?, ?, ?, ?, ?, ?)`,
			upload.Name, upload.Size, upload.Token, upload.Type, unicID, date,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// CreateMessageOperation persists the request and its targets before returning.
func CreateMessageOperation(userID int64, kind string, unicID int64, payload string, mids []string) (int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return 0, fmt.Errorf("database: not initialized")
	}
	if kind != "edit" && kind != "delete" {
		return 0, fmt.Errorf("invalid operation kind")
	}
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var exists int
	if err := tx.QueryRow(`SELECT 1 FROM unic_messages WHERE unic_id = ?`, unicID).Scan(&exists); err != nil {
		return 0, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := tx.Exec(`INSERT INTO message_ops(user_id, kind, unic_id, payload, status, created_at) VALUES(?, ?, ?, ?, 'pending', ?)`, userID, kind, unicID, payload, now)
	if err != nil {
		if isActiveOperationError(err) {
			return 0, fmt.Errorf("%w: %w", ErrOperationActive, err)
		}
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, mid := range mids {
		if _, err := tx.Exec(`INSERT INTO message_op_targets(op_id, mid, status, updated_at) VALUES(?, ?, 'pending', ?)`, id, mid, now); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

func GetMessageOperation(id, userID int64) (*MessageOperation, []MessageOperationTarget, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, nil, fmt.Errorf("database: not initialized")
	}
	var op MessageOperation
	err := d.QueryRow(`SELECT id,user_id,kind,unic_id,payload,status,created_at,COALESCE(started_at,''),COALESCE(finished_at,'') FROM message_ops WHERE id=? AND (?=0 OR user_id=?)`, id, userID, userID).
		Scan(&op.ID, &op.UserID, &op.Kind, &op.UnicID, &op.Payload, &op.Status, &op.CreatedAt, &op.StartedAt, &op.FinishedAt)
	if err != nil {
		return nil, nil, err
	}
	rows, err := d.Query(`SELECT id,mid,status,error,attempts FROM message_op_targets WHERE op_id=? ORDER BY id`, id)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var targets []MessageOperationTarget
	for rows.Next() {
		var t MessageOperationTarget
		if err := rows.Scan(&t.ID, &t.Mid, &t.Status, &t.Error, &t.Attempts); err != nil {
			return nil, nil, err
		}
		targets = append(targets, t)
		op.Total++
		if t.Status == "sent" {
			op.Current++
		}
		if t.Status == "error" {
			op.Failed++
		}
	}
	return &op, targets, rows.Err()
}

func GetMessageOperationInternal(id int64) (*MessageOperation, []MessageOperationTarget, error) {
	return GetMessageOperation(id, 0)
}

func GetPendingMessageOperations() ([]int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: not initialized")
	}
	rows, err := d.Query(`SELECT id FROM message_ops WHERE status='pending' ORDER BY id`)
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

func RecoverMessageOperations() ([]int64, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: not initialized")
	}
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.Exec(`UPDATE message_op_targets SET status='pending',error='',updated_at=? WHERE status='sending' AND op_id IN (SELECT id FROM message_ops WHERE status='running')`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(`UPDATE message_ops SET status='pending' WHERE status='running'`); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return GetPendingMessageOperations()
}

func MarkMessageOperationRunning(id int64) (bool, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return false, fmt.Errorf("database: not initialized")
	}
	res, err := d.Exec(`UPDATE message_ops SET status='running',started_at=COALESCE(started_at,?) WHERE id=? AND status='pending'`, time.Now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func GetPendingMessageOperationTargets(id int64) ([]MessageOperationTarget, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: not initialized")
	}
	rows, err := d.Query(`SELECT id,mid,status,error,attempts FROM message_op_targets WHERE op_id=? AND status='pending' ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MessageOperationTarget
	for rows.Next() {
		var t MessageOperationTarget
		if err := rows.Scan(&t.ID, &t.Mid, &t.Status, &t.Error, &t.Attempts); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// CountMessageOperationTargets возвращает общее число целей операции.
// Лёгкий запрос для прогресса: не загружает сами цели.
func CountMessageOperationTargets(id int64) (int, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return 0, fmt.Errorf("database: not initialized")
	}
	var total int
	err := d.QueryRow(`SELECT COUNT(*) FROM message_op_targets WHERE op_id=?`, id).Scan(&total)
	return total, err
}

func UpdateMessageOperationTarget(id int64, status, errText string, attempts int) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: not initialized")
	}
	_, err := d.Exec(`UPDATE message_op_targets SET status=?,error=?,attempts=?,updated_at=? WHERE id=?`, status, errText, attempts, time.Now().UTC().Format(time.RFC3339Nano), id)
	return err
}

// sentMessageIDs возвращает mid целей операции, которые уже отправлены.
// Используется при частичном удалении: неудавшиеся mid остаются в истории.
func sentMessageIDs(tx *sql.Tx, id int64) ([]string, error) {
	rows, err := tx.Query(`SELECT mid FROM message_op_targets WHERE op_id=? AND status='sent'`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var mids []string
	for rows.Next() {
		var mid string
		if err := rows.Scan(&mid); err != nil {
			return nil, err
		}
		mids = append(mids, mid)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return mids, nil
}

func CancelMessageOperation(id, userID int64) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: not initialized")
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := tx.Exec(`UPDATE message_ops SET status='cancelled',finished_at=? WHERE id=? AND user_id=? AND status IN ('pending','running')`, now, id, userID)
	if err != nil {
		return err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if changed == 0 {
		return fmt.Errorf("operation is not active")
	}
	if _, err = tx.Exec(`UPDATE message_op_targets SET status='cancelled',updated_at=? WHERE op_id=? AND status IN ('pending','sending')`, now, id); err != nil {
		return err
	}
	var kind string
	var unicID int64
	if err = tx.QueryRow(`SELECT kind,unic_id FROM message_ops WHERE id=? AND user_id=?`, id, userID).Scan(&kind, &unicID); err != nil {
		return err
	}
	if kind == "delete" {
		var sent, total int
		if err = tx.QueryRow(`SELECT COALESCE(SUM(status='sent'),0),COUNT(*) FROM message_op_targets WHERE op_id=?`, id).Scan(&sent, &total); err != nil {
			return err
		}
		if sent == total && total > 0 {
			if _, err = tx.Exec(`DELETE FROM all_messages WHERE unic_id=?`, unicID); err != nil {
				return err
			}
			if _, err = tx.Exec(`DELETE FROM attachments WHERE unic_id=?`, unicID); err != nil {
				return err
			}
			if _, err = tx.Exec(`DELETE FROM unic_messages WHERE unic_id=?`, unicID); err != nil {
				return err
			}
			return tx.Commit()
		}
		mids, e := sentMessageIDs(tx, id)
		if e != nil {
			return e
		}
		for _, mid := range mids {
			if _, err = tx.Exec(`DELETE FROM all_messages WHERE unic_id=? AND self_id=?`, unicID, mid); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func RetryMessageOperation(id, userID int64) (int, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return 0, fmt.Errorf("database: not initialized")
	}
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var status string
	if err = tx.QueryRow(`SELECT status FROM message_ops WHERE id=? AND user_id=?`, id, userID).Scan(&status); err != nil {
		return 0, err
	}
	if status != "partial" && status != "failed" {
		return 0, fmt.Errorf("operation cannot be retried")
	}
	res, err := tx.Exec(`UPDATE message_op_targets SET status='pending',error='',updated_at=? WHERE op_id=? AND status IN ('error','pending')`, time.Now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return int(n), err
	}
	_, err = tx.Exec(`UPDATE message_ops SET status='pending',finished_at=NULL WHERE id=?`, id)
	if err != nil {
		return 0, err
	}
	return int(n), tx.Commit()
}

// FinalizeMessageOperation applies history changes and closes the operation atomically.
func FinalizeMessageOperation(id int64, status string, text string, keepIDs []int64, uploads []NewAttachment) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: not initialized")
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var kind string
	var unicID int64
	var userID int64
	if err = tx.QueryRow(`SELECT kind,unic_id,user_id FROM message_ops WHERE id=?`, id).Scan(&kind, &unicID, &userID); err != nil {
		return err
	}
	var sent, total int
	if err = tx.QueryRow(`SELECT COALESCE(SUM(status='sent'),0),COUNT(*) FROM message_op_targets WHERE op_id=?`, id).Scan(&sent, &total); err != nil {
		return err
	}
	if kind == "edit" && status == "completed" {
		flag := 0
		if len(keepIDs)+len(uploads) > 0 {
			flag = 1
		}
		res, e := tx.Exec(`UPDATE unic_messages SET text=?,attachments=? WHERE unic_id=?`, text, flag, unicID)
		if e != nil {
			return e
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return fmt.Errorf("history record not found")
		}
		if len(keepIDs) == 0 {
			if _, e = tx.Exec(`DELETE FROM attachments WHERE unic_id=?`, unicID); e != nil {
				return e
			}
		} else {
			marks := make([]string, len(keepIDs))
			args := []any{unicID}
			for i, v := range keepIDs {
				marks[i] = "?"
				args = append(args, v)
			}
			if _, e = tx.Exec(`DELETE FROM attachments WHERE unic_id=? AND id NOT IN (`+strings.Join(marks, ",")+`)`, args...); e != nil {
				return e
			}
			var count int
			if e = tx.QueryRow(`SELECT COUNT(*) FROM attachments WHERE unic_id=? AND id IN (`+strings.Join(marks, ",")+`)`, args...).Scan(&count); e != nil {
				return e
			}
			if count != len(keepIDs) {
				return fmt.Errorf("selected attachment no longer belongs to history")
			}
		}
		var date string
		if e = tx.QueryRow(`SELECT date FROM unic_messages WHERE unic_id=?`, unicID).Scan(&date); e != nil {
			return e
		}
		for _, a := range uploads {
			if _, e = tx.Exec(`INSERT INTO attachments(name,size,token,type,unic_id,date) VALUES(?,?,?,?,?,?)`, a.Name, a.Size, a.Token, a.Type, unicID, date); e != nil {
				return e
			}
		}
	}
	if kind == "delete" && sent > 0 {
		if sent == total {
			if _, err = tx.Exec(`DELETE FROM all_messages WHERE unic_id=?`, unicID); err != nil {
				return err
			}
			if _, err = tx.Exec(`DELETE FROM attachments WHERE unic_id=?`, unicID); err != nil {
				return err
			}
			if _, err = tx.Exec(`DELETE FROM unic_messages WHERE unic_id=?`, unicID); err != nil {
				return err
			}
		} else {
			mids, e := sentMessageIDs(tx, id)
			if e != nil {
				return e
			}
			for _, mid := range mids {
				if _, err = tx.Exec(`DELETE FROM all_messages WHERE unic_id=? AND self_id=?`, unicID, mid); err != nil {
					return err
				}
			}
		}
	}
	_, err = tx.Exec(`UPDATE message_ops SET status=?,finished_at=? WHERE id=?`, status, time.Now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return err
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
	defer func() { _ = tx.Rollback() }()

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
	defer rows.Close()

	var candidates []ScheduledMessage
	for rows.Next() {
		var m ScheduledMessage
		if err := rows.Scan(&m.ID, &m.UserID, &m.ScheduledAt, &m.Payload, &m.Status,
			&m.CreatedAt, &m.SentAt, &m.BroadcastID, &m.StartedAt); err != nil {
			return nil, err
		}
		candidates = append(candidates, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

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
	defer func() { _ = tx.Rollback() }()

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

// GetSentTargetMids возвращает уникальные mid успешно отправленных
// сообщений задания. Это источник правды для истории: очередь может быть
// отменена или остановлена до вызова finalize, и тогда mid остались бы
// только в памяти процесса.
func GetSentTargetMids(broadcastID int64) ([]string, error) {
	d := defaultDB
	if d == nil || d.DB == nil {
		return nil, fmt.Errorf("database: соединение не инициализировано")
	}
	rows, err := d.Query(
		`SELECT DISTINCT mid FROM broadcast_targets
		 WHERE broadcast_id = ? AND status = 'sent' AND mid <> ''
		 ORDER BY id`, broadcastID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var mids []string
	for rows.Next() {
		var mid string
		if err := rows.Scan(&mid); err != nil {
			return nil, err
		}
		mids = append(mids, mid)
	}
	return mids, rows.Err()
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
// Обновляются только цели в статусе sending: отменённые пользователем или
// уже завершённые цели не должны менять статус задним числом.
func UpdateBroadcastTarget(targetID int64, status, mid, errMessage string, attempts int) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано")
	}
	_, err := d.Exec(
		`UPDATE broadcast_targets SET status = ?, mid = ?, error = ?, attempts = ?, updated_at = ?
		 WHERE id = ? AND status = 'sending'`,
		status, mid, errMessage, attempts, time.Now().UTC().Format(time.RFC3339), targetID)
	return err
}

// MarkBroadcastTargetSending фиксирует начало отправки в конкретный чат.
// Только pending → sending: уже отменённые пользователем цели не трогаем.
// Статус нужен, чтобы после падения процесса не отправить сообщение повторно.
func MarkBroadcastTargetSending(targetID int64) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано")
	}
	_, err := d.Exec(
		`UPDATE broadcast_targets SET status = 'sending', updated_at = ?
		 WHERE id = ? AND status = 'pending'`,
		time.Now().UTC().Format(time.RFC3339), targetID)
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
	defer func() { _ = tx.Rollback() }()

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
	defer func() { _ = tx.Rollback() }()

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
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if len(ids) == 0 {
		return nil, nil
	}

	// Цели, отправка которых началась перед падением процесса, могли быть
	// доставлены. Автоматически их не повторяем: результат неизвестен,
	// помечаем ошибкой — пользователь решит сам через повтор ошибок.
	const unknownResult = "результат отправки неизвестен после перезапуска сервиса"
	if _, err := d.Exec(
		`UPDATE broadcast_targets SET status = 'error', error = ?, updated_at = ?
		 WHERE status = 'sending' AND broadcast_id IN (
			SELECT id FROM broadcasts
			WHERE status = 'running' AND started_at IS NOT NULL AND started_at <> '' AND started_at < ?
		 )`,
		unknownResult, now.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339)); err != nil {
		return nil, err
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
	defer func() { _ = tx.Rollback() }()
	for _, mid := range mids {
		// OR IGNORE делает повторное сохранение истории идемпотентным:
		// mid уже мог быть записан при предыдущем запуске задания.
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO all_messages(unic_id, self_id) VALUES(?, ?)`, unicID, mid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// chmodFile отделён для тестов: на drvfs (/mnt/c) и некоторых ФС chmod
// возвращает EPERM/ENOTSUP, и это не должно ломать созданный бэкап.
var chmodFile = os.Chmod

// VacuumInto записывает согласованный шифрованный снимок базы в dest.
// Файл создаётся с правами 0600: бэкап содержит те же секреты, что и БД.
func VacuumInto(dest string) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано")
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return fmt.Errorf("create backup directory: %w", err)
	}
	escaped := strings.ReplaceAll(dest, "'", "''")
	if _, err := d.Exec(`VACUUM INTO '` + escaped + `'`); err != nil {
		return fmt.Errorf("vacuum into %s: %w", dest, err)
	}
	if err := chmodFile(dest, 0600); err != nil {
		if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.ENOTSUP) {
			slog.Warn("не удалось выставить права 0600 на файл бэкапа: ФС не поддерживает chmod",
				"path", dest, "error", err)
		} else {
			return fmt.Errorf("chmod backup: %w", err)
		}
	}
	return nil
}

// VerifyBackup открывает копию только для чтения и проверяет целостность и
// обязательные таблицы. Миграции не применяются: бэкап не изменяется.
func VerifyBackup(path, password string) error {
	dsn := readOnlyDatabaseDSN(path, password)
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)

	var integrity string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		return fmt.Errorf("integrity_check: %w", err)
	}
	if integrity != "ok" {
		return fmt.Errorf("integrity_check failed: %s", integrity)
	}

	var tables int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('users','chats','broadcasts','schema_migrations')`,
	).Scan(&tables); err != nil {
		return err
	}
	if tables != 4 {
		return fmt.Errorf("backup is missing required tables (found %d/4)", tables)
	}
	return nil
}

// ResetUserPassword задаёт новый хеш пароля, требует смену пароля при
// следующем входе и завершает все сессии пользователя.
func ResetUserPassword(userID int64, newHash string) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано")
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(
		`UPDATE users SET password_hash = ?, must_change_password = 1 WHERE id = ?`,
		newHash, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

// UpdateUserPassword обновляет хеш пароля пользователя по его ID.
// currentTokenHash — SHA-256 hex текущего cookie-токена: все остальные
// сессии пользователя завершаются.
func UpdateUserPassword(userID int64, newHash, currentTokenHash string) error {
	d := defaultDB
	if d == nil || d.DB == nil {
		return fmt.Errorf("database: соединение не инициализировано")
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE users SET password_hash = ?, must_change_password = 0 WHERE id = ?`, newHash, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id = ? AND token != ?`, userID, currentTokenHash); err != nil {
		return err
	}
	return tx.Commit()
}
