-- 0006: уникальность mid в истории рассылок.
-- История теперь сохраняется из broadcast_targets и может записываться
-- повторно (после отмены, остановки сервиса или рестарта), поэтому один и
-- тот же mid не должен попадать в all_messages дважды.
-- Сначала удаляем дубликаты, оставляя самую раннюю запись, иначе создание
-- уникального индекса упадёт на существующих данных.

DELETE FROM all_messages
WHERE self_id <> ''
  AND rowid NOT IN (
      SELECT MIN(rowid) FROM all_messages
      WHERE self_id <> ''
      GROUP BY unic_id, self_id
  );

CREATE UNIQUE INDEX IF NOT EXISTS idx_all_messages_unic_mid
    ON all_messages(unic_id, self_id) WHERE self_id <> '';
