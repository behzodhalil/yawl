-- +goose Up
ALTER TABLE backups ADD COLUMN drill_key TEXT NOT NULL DEFAULT '';
ALTER TABLE backups ADD COLUMN stats_json TEXT NOT NULL DEFAULT '';
ALTER TABLE services ADD COLUMN drill INTEGER NOT NULL DEFAULT 1;
CREATE TABLE drills (
  id TEXT PRIMARY KEY, service_id TEXT NOT NULL REFERENCES services(id), backup_id TEXT NOT NULL, server_id TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT 'queued', cause TEXT NOT NULL DEFAULT '', restore_ms BIGINT NOT NULL DEFAULT 0, tables_json TEXT NOT NULL DEFAULT '',
  started_at BIGINT, finished_at BIGINT, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL);
CREATE INDEX drills_service ON drills(service_id, created_at);
INSERT OR IGNORE INTO settings (key, value) VALUES ('drill.on_at', CAST(strftime('%s','now') AS INTEGER) * 1000);

-- +goose Down
DELETE FROM settings WHERE key = 'drill.on_at';
DROP TABLE drills;
ALTER TABLE services DROP COLUMN drill;
ALTER TABLE backups DROP COLUMN stats_json;
ALTER TABLE backups DROP COLUMN drill_key;
