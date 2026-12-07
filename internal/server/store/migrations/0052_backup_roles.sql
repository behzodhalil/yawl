-- +goose Up
ALTER TABLE backups ADD COLUMN roles_sha256 TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE backups DROP COLUMN roles_sha256;
