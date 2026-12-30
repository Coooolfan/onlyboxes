-- name: CreatePersistentVolume :exec
INSERT INTO persistent_volumes (owner_id, volume_id, status, created_at_unix_ms, updated_at_unix_ms)
VALUES ($1, $2, 'creating', $3, $4) ON CONFLICT (owner_id, volume_id) DO NOTHING;

-- name: GetPersistentVolume :one
SELECT * FROM persistent_volumes WHERE owner_id = $1 AND volume_id = $2;

-- name: ListPersistentVolumes :many
SELECT * FROM persistent_volumes WHERE owner_id = $1
ORDER BY volume_id LIMIT CAST(sqlc.arg('limit') AS BIGINT) OFFSET CAST(sqlc.arg('offset') AS BIGINT);

-- name: CountPersistentVolumes :one
SELECT count(*) FROM persistent_volumes WHERE owner_id = $1;

-- name: BeginPersistentVolumeDeletion :exec
UPDATE persistent_volumes
SET status = 'deleting', operation_node = '', updated_at_unix_ms = $1
WHERE owner_id = $2 AND volume_id = $3;

-- name: ListPendingVolumeOperations :many
SELECT * FROM persistent_volumes
WHERE status IN ('creating', 'deleting') AND operation_until_unix_ms <= $1
ORDER BY updated_at_unix_ms LIMIT 32;

-- name: UpdatePersistentVolumeOperation :exec
UPDATE persistent_volumes
SET operation_node = $1, operation_until_unix_ms = $2, updated_at_unix_ms = $3, last_error = $4
WHERE owner_id = $5 AND volume_id = $6;

-- name: MarkPersistentVolumeRecoveryRequired :exec
UPDATE persistent_volumes
SET status = 'recovery_required', updated_at_unix_ms = $1, last_error = $2
WHERE owner_id = $3 AND volume_id = $4;

-- name: CompletePersistentVolumeCreation :exec
UPDATE persistent_volumes
SET status = 'ready', size_bytes = $1, backend = $2, updated_at_unix_ms = $3,
    operation_node = '', operation_until_unix_ms = 0, last_error = ''
WHERE owner_id = $4 AND volume_id = $5;

-- name: CompletePersistentVolumeDeletion :exec
DELETE FROM persistent_volumes WHERE owner_id = $1 AND volume_id = $2;

-- name: SetPersistentVolumeMount :exec
UPDATE persistent_volumes SET mount_node = $1, mount_session = $2, updated_at_unix_ms = $3
WHERE owner_id = $4 AND volume_id = $5;

-- name: CreatePersistentVolumeMountAttempt :exec
INSERT INTO persistent_volume_mount_attempts (owner_id, volume_id, command_id, expires_at_unix_ms)
VALUES ($1, $2, $3, $4);

-- name: LatestPersistentVolumeMountDeadline :one
SELECT CAST(COALESCE(MAX(expires_at_unix_ms), 0) AS BIGINT)
FROM persistent_volume_mount_attempts WHERE owner_id = $1 AND volume_id = $2;

-- name: CompletePersistentVolumeMountAttempt :exec
DELETE FROM persistent_volume_mount_attempts WHERE command_id = $1;

-- name: ClearPersistentVolumeMountAttempts :exec
DELETE FROM persistent_volume_mount_attempts WHERE owner_id = $1 AND volume_id = $2;
