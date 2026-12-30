-- name: GetWorkerNodeByID :one
SELECT
    node_id,
    provisioned,
    owner_id,
    worker_type,
    node_name,
    executor_kind,
    version,
    registered_at_unix_ms,
    last_seen_at_unix_ms
FROM worker_nodes
WHERE node_id = $1
LIMIT 1;

-- name: ListWorkerNodesOrdered :many
SELECT
    node_id,
    provisioned,
    owner_id,
    worker_type,
    node_name,
    executor_kind,
    version,
    registered_at_unix_ms,
    last_seen_at_unix_ms
FROM worker_nodes
ORDER BY registered_at_unix_ms ASC, node_id ASC;

-- name: UpdateWorkerRegistration :execrows
UPDATE worker_nodes
SET node_name = COALESCE(NULLIF(CAST(sqlc.arg(node_name) AS TEXT), ''), node_name),
    executor_kind = sqlc.arg(executor_kind),
    version = sqlc.arg(version),
    registered_at_unix_ms = sqlc.arg(registered_at_unix_ms),
    last_seen_at_unix_ms = sqlc.arg(last_seen_at_unix_ms)
WHERE worker_nodes.node_id = sqlc.arg(node_id)
  AND EXISTS (
      SELECT 1 FROM worker_credentials c
      WHERE c.node_id = worker_nodes.node_id
        AND TRIM(c.secret_hash) <> ''
        AND (CAST(sqlc.arg(expected_hash) AS TEXT) = '' OR TRIM(c.secret_hash) = sqlc.arg(expected_hash))
  );

-- name: InsertProvisionedWorkerNodeIfAbsent :execrows
INSERT INTO worker_nodes (
    node_id,
    provisioned,
    owner_id,
    worker_type,
    node_name,
    executor_kind,
    version,
    registered_at_unix_ms,
    last_seen_at_unix_ms
) VALUES ($1, 1, $2, $3, $4, '', '', $5, $6)
ON CONFLICT(node_id) DO NOTHING;

-- name: DeleteWorkerNodeByID :execrows
DELETE FROM worker_nodes
WHERE node_id = $1;

-- name: UpdateWorkerLastSeen :execrows
UPDATE worker_nodes
SET last_seen_at_unix_ms = $1
WHERE node_id = $2;

-- name: ListWorkerCapabilitiesAll :many
SELECT
    node_id,
    capability_name,
    max_inflight
FROM worker_capabilities
ORDER BY node_id ASC, capability_name ASC;

-- name: ListWorkerCapabilitiesByNode :many
SELECT
    capability_name,
    max_inflight
FROM worker_capabilities
WHERE node_id = $1
ORDER BY capability_name ASC;

-- name: DeleteWorkerCapabilitiesByNode :exec
DELETE FROM worker_capabilities
WHERE node_id = $1;

-- name: InsertWorkerCapability :exec
INSERT INTO worker_capabilities (
    node_id,
    capability_name,
    max_inflight
) VALUES ($1, $2, $3)
ON CONFLICT(node_id, capability_name) DO UPDATE SET
    max_inflight = excluded.max_inflight;

-- name: ListWorkerLabelsAll :many
SELECT
    node_id,
    label_key,
    label_value
FROM worker_labels
ORDER BY node_id ASC, label_key ASC;

-- name: ListWorkerLabelsByNode :many
SELECT
    label_key,
    label_value
FROM worker_labels
WHERE node_id = $1
ORDER BY label_key ASC;

-- name: DeleteWorkerLabelsByNode :exec
DELETE FROM worker_labels
WHERE node_id = $1;

-- name: InsertWorkerLabel :exec
INSERT INTO worker_labels (
    node_id,
    label_key,
    label_value
) VALUES ($1, $2, $3)
ON CONFLICT(node_id, label_key) DO UPDATE SET
    label_value = excluded.label_value;

-- name: ListWorkerNodeIDsByOwnerAndType :many
SELECT node_id
FROM worker_nodes
WHERE owner_id = CAST(sqlc.arg(owner_id) AS TEXT)
  AND worker_type = sqlc.arg(worker_type)
ORDER BY node_id ASC;

-- name: DeleteOfflineRuntimeWorkers :execrows
DELETE FROM worker_nodes
WHERE provisioned = 0
  AND last_seen_at_unix_ms < $1
  AND NOT EXISTS (
      SELECT 1
      FROM terminal_session_routes t
      WHERE t.node_id = worker_nodes.node_id
  );

-- name: GetWorkerCredentialByNode :one
SELECT
    node_id,
    secret_hash,
    hash_algo,
    created_at_unix_ms,
    updated_at_unix_ms
FROM worker_credentials
WHERE node_id = $1
LIMIT 1;

-- name: InsertWorkerCredentialIfAbsent :execrows
INSERT INTO worker_credentials (
    node_id,
    secret_hash,
    hash_algo,
    created_at_unix_ms,
    updated_at_unix_ms
) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT(node_id) DO NOTHING;

-- name: DeleteWorkerCredentialByNode :execrows
DELETE FROM worker_credentials
WHERE node_id = $1;
