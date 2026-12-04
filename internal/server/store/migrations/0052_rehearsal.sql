-- +goose Up
ALTER TABLE services ADD COLUMN rehearse INTEGER NOT NULL DEFAULT 1;
ALTER TABLE deploys ADD COLUMN rehearse INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE deploys DROP COLUMN rehearse;
ALTER TABLE services DROP COLUMN rehearse;
