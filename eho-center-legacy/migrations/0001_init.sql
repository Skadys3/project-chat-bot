-- 0001: базовая схема.
-- scheduled_messages.user_id здесь намеренно отсутствует: колонка добавляется
-- отдельной миграцией 0002 через ALTER TABLE (для уже существующих баз).

CREATE TABLE IF NOT EXISTS chats(
    id TEXT PRIMARY KEY CHECK (
        length(id) = 15 AND
        id GLOB '-[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]'
    ),
    address TEXT,
    street TEXT,
    house TEXT,
    uk TEXT
);

CREATE TABLE IF NOT EXISTS unic_messages(
    unic_id INTEGER PRIMARY KEY,
    text TEXT,
    attachments INTEGER NOT NULL CHECK (attachments IN (0, 1)),
    date TEXT NOT NULL CHECK (date = strftime('%Y-%m-%d', date))
);

CREATE TABLE IF NOT EXISTS all_messages(
    unic_id INTEGER,
    self_id TEXT
);

CREATE TABLE IF NOT EXISTS temp_storage(
    name TEXT NOT NULL,
    size INTEGER NOT NULL,
    token TEXT NOT NULL,
    type TEXT NOT NULL,
    hash TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS attachments(
    name TEXT NOT NULL,
    size INTEGER NOT NULL,
    token TEXT NOT NULL,
    type TEXT NOT NULL,
    unic_id INTEGER,
    date TEXT NOT NULL CHECK (date = strftime('%Y-%m-%d', date))
);

CREATE TABLE IF NOT EXISTS users(
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    username             TEXT NOT NULL UNIQUE,
    password_hash        TEXT NOT NULL,
    must_change_password INTEGER NOT NULL DEFAULT 0,
    created_at           TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE TABLE IF NOT EXISTS sessions(
    token      TEXT PRIMARY KEY,
    user_id    INTEGER NOT NULL,
    expires_at TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS scheduled_messages(
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    scheduled_at TEXT NOT NULL,
    payload TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','sending','sent','error')),
    created_at TEXT NOT NULL,
    sent_at TEXT,
    broadcast_id INTEGER,
    started_at TEXT
);

CREATE TABLE IF NOT EXISTS broadcasts(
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
);

CREATE TABLE IF NOT EXISTS broadcast_targets(
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    broadcast_id INTEGER NOT NULL,
    chat_id TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','sent','error','cancelled')),
    mid TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    attempts INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL DEFAULT '',
    FOREIGN KEY (broadcast_id) REFERENCES broadcasts(id) ON DELETE CASCADE
);
