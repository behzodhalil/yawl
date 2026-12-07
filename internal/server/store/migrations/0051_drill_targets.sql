-- +goose Up
ALTER TABLE drills ADD COLUMN volume TEXT NOT NULL DEFAULT '';
CREATE INDEX drills_target ON drills(service_id, volume, created_at);
INSERT OR REPLACE INTO settings (key, value) VALUES ('drill.on_at', CAST(strftime('%s','now') AS INTEGER) * 1000);

-- +goose Down
DROP INDEX drills_target;
ALTER TABLE drills DROP COLUMN volume;
