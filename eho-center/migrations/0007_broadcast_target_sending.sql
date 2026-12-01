-- 0007: статус sending у адресата рассылки.
-- Перед HTTP-запросом цель помечается sending. Если процесс упадёт между
-- запросом и записью результата, при следующем старте такая цель получает
-- error «результат неизвестен» и не отправляется повторно автоматически.
-- SQLite не позволяет изменить CHECK через ALTER TABLE, поэтому таблица
-- пересоздаётся: id, данные и внешний ключ на broadcasts сохраняются.

CREATE TABLE broadcast_targets_new(
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    broadcast_id INTEGER NOT NULL,
    chat_id TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','sending','sent','error','cancelled')),
    mid TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    attempts INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL DEFAULT '',
    FOREIGN KEY (broadcast_id) REFERENCES broadcasts(id) ON DELETE CASCADE
);

INSERT INTO broadcast_targets_new(id, broadcast_id, chat_id, status, mid, error, attempts, updated_at)
    SELECT id, broadcast_id, chat_id, status, mid, error, attempts, updated_at
    FROM broadcast_targets;

DROP TABLE broadcast_targets;

ALTER TABLE broadcast_targets_new RENAME TO broadcast_targets;

CREATE INDEX IF NOT EXISTS idx_broadcast_targets_broadcast ON broadcast_targets(broadcast_id, status);
