-- 0005: ослабление CHECK для chats.id.
-- Раньше требовалось ровно 15 символов вида -12345678901234. Теперь БД
-- принимает любой непустой ID длиной до 64 символов, а понятная валидация
-- выполняется в Go (database.NormalizeChatID).
-- SQLite не умеет менять CHECK через ALTER, поэтому таблица пересоздаётся.

CREATE TABLE chats_new(
    id TEXT PRIMARY KEY CHECK (length(id) BETWEEN 1 AND 64),
    address TEXT,
    street TEXT,
    house TEXT,
    uk TEXT
);

INSERT INTO chats_new(id, address, street, house, uk)
SELECT id, address, street, house, uk FROM chats;

DROP TABLE chats;

ALTER TABLE chats_new RENAME TO chats;
