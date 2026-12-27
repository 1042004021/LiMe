-- 媒体删除通知队列：实时监控/扫描/手动移除删掉条目时写入删除前快照，
-- 通知 worker 异步聚合并发送 Telegram / Webhook；发送成功后才标记 notified_at。
CREATE TABLE IF NOT EXISTS deletion_events (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  library_id       TEXT NOT NULL DEFAULT '',
  library_name     TEXT NOT NULL DEFAULT '',
  item_id          TEXT NOT NULL DEFAULT '',
  item_type        TEXT NOT NULL DEFAULT '',
  series_id        TEXT NOT NULL DEFAULT '',
  series_name      TEXT NOT NULL DEFAULT '',
  series_year      INTEGER NOT NULL DEFAULT 0,
  season_number    INTEGER NOT NULL DEFAULT 0,
  episode_number   INTEGER NOT NULL DEFAULT 0,
  name             TEXT NOT NULL DEFAULT '',
  original_title   TEXT NOT NULL DEFAULT '',
  production_year  INTEGER NOT NULL DEFAULT 0,
  paths            TEXT NOT NULL DEFAULT '[]',
  source_count     INTEGER NOT NULL DEFAULT 0,
  deleted_at       INTEGER NOT NULL,
  notified_at      INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_deletion_events_pending
  ON deletion_events (notified_at, deleted_at, id);
