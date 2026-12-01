-- 0004: заполнение created_at у старых записей temp_storage.
-- Перевод scheduled_at из локального времени в UTC выполняется в Go
-- (см. migrateScheduledToUTC): SQLite не знает локальную таймзону процесса.

UPDATE temp_storage
SET created_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE created_at = '';
