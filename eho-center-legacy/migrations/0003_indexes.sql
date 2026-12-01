-- 0003: индексы для запросов истории, вложений, сессий и планировщика.

CREATE INDEX IF NOT EXISTS idx_all_messages_unic_id ON all_messages(unic_id);
CREATE INDEX IF NOT EXISTS idx_attachments_unic_id ON attachments(unic_id);
CREATE INDEX IF NOT EXISTS idx_attachments_unic_id_token ON attachments(unic_id, token);
CREATE INDEX IF NOT EXISTS idx_scheduled_status_time ON scheduled_messages(status, scheduled_at);
CREATE INDEX IF NOT EXISTS idx_sessions_user_id ON sessions(user_id);
CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions(expires_at);

-- Пустые hash остаются у legacy-записей: для новых загрузок hash всегда
-- непустой SHA-256, поэтому частичный UNIQUE полностью покрывает дедупликацию.
CREATE UNIQUE INDEX IF NOT EXISTS idx_temp_storage_hash ON temp_storage(hash) WHERE hash <> '';

CREATE INDEX IF NOT EXISTS idx_broadcasts_status ON broadcasts(status, created_at);
CREATE INDEX IF NOT EXISTS idx_broadcast_targets_broadcast ON broadcast_targets(broadcast_id, status);
