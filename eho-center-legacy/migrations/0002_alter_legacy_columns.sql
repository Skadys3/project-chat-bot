-- 0002: колонки, добавленные в разных версиях приложения.
-- Раннер пропускает ALTER TABLE ... ADD COLUMN, если колонка уже существует,
-- поэтому миграция безопасна и для старых, и для новых баз.

ALTER TABLE users ADD COLUMN must_change_password INTEGER NOT NULL DEFAULT 0;
ALTER TABLE temp_storage ADD COLUMN hash TEXT NOT NULL DEFAULT '';
ALTER TABLE temp_storage ADD COLUMN created_at TEXT NOT NULL DEFAULT '';
ALTER TABLE scheduled_messages ADD COLUMN user_id INTEGER;
ALTER TABLE scheduled_messages ADD COLUMN broadcast_id INTEGER;
ALTER TABLE scheduled_messages ADD COLUMN started_at TEXT;
