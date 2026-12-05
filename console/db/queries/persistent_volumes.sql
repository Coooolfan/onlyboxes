-- name: CreatePersistentVolume :exec
INSERT INTO persistent_volumes (owner_id, volume_id, status, created_at_unix_ms, updated_at_unix_ms)
VALUES (?, ?, 'creating', ?, ?) ON CONFLICT (owner_id, volume_id) DO NOTHING;

-- name: GetPersistentVolume :one
SELECT * FROM persistent_volumes WHERE owner_id = ? AND volume_id = ?;

-- name: ListPersistentVolumes :many
SELECT * FROM persistent_volumes WHERE owner_id = ?1
ORDER BY volume_id LIMIT ?2 OFFSET ?3;

-- name: CountPersistentVolumes :one
SELECT count(*) FROM persistent_volumes WHERE owner_id = ?;

-- name: BeginPersistentVolumeDeletion :exec
UPDATE persistent_volumes
SET status = 'deleting', operation_node = '', updated_at_unix_ms = ?
WHERE owner_id = ? AND volume_id = ?;

-- name: ListPendingVolumeOperations :many
SELECT * FROM persistent_volumes
WHERE status IN ('creating', 'deleting') AND operation_until_unix_ms <= ?
  AND last_error <> 'volume_manual_recovery_required'
ORDER BY updated_at_unix_ms LIMIT 32;

-- name: BeginPersistentVolumeOperation :exec
UPDATE persistent_volumes SET operation_node = ?, operation_until_unix_ms = ?, updated_at_unix_ms = ?
WHERE owner_id = ? AND volume_id = ?;

-- name: RetryPersistentVolumeOperation :exec
UPDATE persistent_volumes SET operation_until_unix_ms = ?, updated_at_unix_ms = ?, last_error = ?, operation_node = ?
WHERE owner_id = ? AND volume_id = ?;

-- name: CompletePersistentVolumeCreation :exec
UPDATE persistent_volumes
SET status = 'ready', size_bytes = ?, backend = ?, updated_at_unix_ms = ?,
    operation_node = '', operation_until_unix_ms = 0, last_error = ''
WHERE owner_id = ? AND volume_id = ?;

-- name: CompletePersistentVolumeDeletion :exec
DELETE FROM persistent_volumes WHERE owner_id = ? AND volume_id = ?;

-- name: SetPersistentVolumeMount :exec
UPDATE persistent_volumes SET mount_node = ?, mount_session = ?
WHERE owner_id = ? AND volume_id = ?;

-- name: CreatePersistentVolumeMountAttempt :exec
INSERT INTO persistent_volume_mount_attempts (owner_id, volume_id, command_id, expires_at_unix_ms)
VALUES (?, ?, ?, ?);

-- name: LatestPersistentVolumeMountDeadline :one
SELECT CAST(COALESCE(MAX(expires_at_unix_ms), 0) AS INTEGER)
FROM persistent_volume_mount_attempts WHERE owner_id = ? AND volume_id = ?;

-- name: CompletePersistentVolumeMountAttempt :exec
DELETE FROM persistent_volume_mount_attempts WHERE command_id = ?;

-- name: ClearPersistentVolumeMountAttempts :exec
DELETE FROM persistent_volume_mount_attempts WHERE owner_id = ? AND volume_id = ?;
