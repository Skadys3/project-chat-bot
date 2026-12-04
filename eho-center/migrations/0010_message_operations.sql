CREATE TABLE message_ops (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('edit', 'delete')),
    unic_id INTEGER NOT NULL,
    payload TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'running', 'completed', 'partial', 'failed', 'cancelled')),
    created_at TEXT NOT NULL,
    started_at TEXT,
    finished_at TEXT
);

CREATE TABLE message_op_targets (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    op_id INTEGER NOT NULL REFERENCES message_ops(id) ON DELETE CASCADE,
    mid TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sending', 'sent', 'error', 'cancelled')),
    error TEXT NOT NULL DEFAULT '',
    attempts INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL,
    UNIQUE(op_id, mid)
);

CREATE INDEX idx_message_ops_user_created ON message_ops(user_id, created_at DESC);
CREATE INDEX idx_message_ops_status ON message_ops(status);
CREATE UNIQUE INDEX idx_message_ops_active_history ON message_ops(unic_id)
    WHERE status IN ('pending', 'running');
CREATE INDEX idx_message_op_targets_op_status ON message_op_targets(op_id, status, id);
