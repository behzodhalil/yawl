-- name: SetBackupDrill :exec
UPDATE backups SET drill_key = ?, stats_json = ? WHERE id = ?;
-- name: LatestDrillableBackup :one
SELECT * FROM backups WHERE service_id = ? AND volume = ? AND state = 'ok' AND kind = 'dump' AND drill_key != '' ORDER BY created_at DESC, id DESC LIMIT 1;
-- name: InsertDrill :exec
INSERT INTO drills (id, service_id, volume, backup_id, server_id, state, created_at, updated_at) VALUES (?, ?, ?, ?, ?, 'queued', ?, ?);
-- name: GetDrill :one
SELECT * FROM drills WHERE id = ?;
-- name: ActiveDrill :one
SELECT * FROM drills WHERE service_id = ? AND volume = ? AND state IN ('queued', 'running') ORDER BY created_at DESC, id DESC LIMIT 1;
-- name: QueuedDrills :many
SELECT * FROM drills WHERE state = 'queued' ORDER BY created_at, id;
-- name: RunningDrills :many
SELECT * FROM drills WHERE state = 'running';
-- name: StartDrill :exec
UPDATE drills SET state = 'running', started_at = ?, updated_at = ? WHERE id = ?;
-- name: FinishDrill :exec
UPDATE drills SET state = ?, cause = ?, restore_ms = ?, tables_json = ?, finished_at = ?, updated_at = ? WHERE id = ?;
-- name: ListDrills :many
SELECT * FROM drills WHERE service_id = ? AND volume = ? ORDER BY created_at DESC, id DESC LIMIT ?;
-- name: LatestOKDrill :one
SELECT * FROM drills WHERE service_id = ? AND volume = ? AND state = 'ok' ORDER BY created_at DESC, id DESC LIMIT 1;
-- name: DrillsSince :one
SELECT COUNT(*) FROM drills WHERE service_id = ? AND volume = ? AND created_at >= ?;
-- name: DeleteDrillsBefore :exec
DELETE FROM drills WHERE created_at < ?;
-- name: SetServiceDrill :exec
UPDATE services SET drill = ? WHERE id = ?;
-- name: FirstBackupAt :one
SELECT created_at FROM backups WHERE service_id = ? AND volume = ? ORDER BY created_at, id LIMIT 1;
-- name: SetBackupRoles :exec
UPDATE backups SET roles_sha256 = ? WHERE id = ?;
