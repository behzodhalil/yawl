-- name: SetServiceRehearse :exec
UPDATE services SET rehearse = ? WHERE id = ?;
-- name: SetDeployRehearse :exec
UPDATE deploys SET rehearse = 1 WHERE id = ?;
-- name: QueuedRehearse :one
SELECT COUNT(*) FROM deploys WHERE service_id = ? AND state = 'queued' AND rehearse = 1 AND move_id = '' AND import_id = '' AND restore_from = '';
-- name: ReleasesSince :many
SELECT s.deploy_id, CAST(s.finished_at AS INTEGER) AS finished_at FROM deploy_steps s JOIN deploys d ON d.id = s.deploy_id
WHERE d.service_id = ? AND s.step = 'release' AND s.state = 'ok' AND s.finished_at > ? ORDER BY s.finished_at, s.deploy_id;
