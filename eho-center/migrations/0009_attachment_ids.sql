-- Give each history attachment a stable identifier for edit selections.
CREATE TABLE attachments_new(
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    size INTEGER NOT NULL,
    token TEXT NOT NULL,
    type TEXT NOT NULL,
    unic_id INTEGER,
    date TEXT NOT NULL CHECK (date = strftime('%Y-%m-%d', date))
);

INSERT INTO attachments_new(name, size, token, type, unic_id, date)
SELECT name, size, token, type, unic_id, date FROM attachments;

DROP TABLE attachments;
ALTER TABLE attachments_new RENAME TO attachments;

CREATE INDEX IF NOT EXISTS idx_attachments_unic_id ON attachments(unic_id);
CREATE INDEX IF NOT EXISTS idx_attachments_unic_id_token ON attachments(unic_id, token);
