-- name: UpsertTerminalSessionRoute :execrows
INSERT INTO terminal_session_routes (
    owner_id,
    session_id,
    node_id,
    lease_expires_unix_ms,
    last_used_unix_ms,
    created_at_unix_ms,
    updated_at_unix_ms
) VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT(owner_id, session_id) DO UPDATE SET
    lease_expires_unix_ms = CASE
        WHEN terminal_session_routes.lease_expires_unix_ms < excluded.lease_expires_unix_ms
        THEN excluded.lease_expires_unix_ms ELSE terminal_session_routes.lease_expires_unix_ms
    END,
    last_used_unix_ms = CASE
        WHEN terminal_session_routes.last_used_unix_ms < excluded.last_used_unix_ms
        THEN excluded.last_used_unix_ms ELSE terminal_session_routes.last_used_unix_ms
    END,
    updated_at_unix_ms = CASE
        WHEN terminal_session_routes.updated_at_unix_ms < excluded.updated_at_unix_ms
        THEN excluded.updated_at_unix_ms ELSE terminal_session_routes.updated_at_unix_ms
    END
WHERE terminal_session_routes.node_id = excluded.node_id;

-- name: DeleteTerminalSessionRouteBySessionAndNode :execrows
DELETE FROM terminal_session_routes
WHERE owner_id = $1 AND session_id = $2 AND node_id = $3;

-- name: DeleteTerminalSessionRoutesByNode :execrows
DELETE FROM terminal_session_routes
WHERE node_id = $1;

-- name: DeleteExpiredTerminalSessionRoutes :execrows
DELETE FROM terminal_session_routes
WHERE lease_expires_unix_ms <= $1;

-- name: ListActiveTerminalSessionRoutes :many
SELECT
    owner_id,
    session_id,
    node_id,
    lease_expires_unix_ms,
    last_used_unix_ms,
    created_at_unix_ms,
    updated_at_unix_ms
FROM terminal_session_routes
WHERE (owner_id = $1 OR $1 = '') AND lease_expires_unix_ms > $2
ORDER BY created_at_unix_ms DESC, owner_id ASC, session_id ASC;

-- name: GetTerminalSessionRouteByOwnerAndSession :one
SELECT
    owner_id,
    session_id,
    node_id,
    lease_expires_unix_ms,
    last_used_unix_ms,
    created_at_unix_ms,
    updated_at_unix_ms
FROM terminal_session_routes
WHERE owner_id = $1 AND session_id = $2
LIMIT 1;

-- name: ListActiveTerminalSessionRoutesByNode :many
SELECT
    owner_id,
    session_id,
    node_id,
    lease_expires_unix_ms,
    last_used_unix_ms,
    created_at_unix_ms,
    updated_at_unix_ms
FROM terminal_session_routes
WHERE node_id = $1 AND lease_expires_unix_ms > $2
ORDER BY owner_id ASC, session_id ASC;

-- name: TouchTerminalSessionRouteLastUsed :execrows
UPDATE terminal_session_routes
SET last_used_unix_ms = CASE
        WHEN last_used_unix_ms < CAST(sqlc.arg(last_used_unix_ms) AS BIGINT)
        THEN sqlc.arg(last_used_unix_ms) ELSE last_used_unix_ms
    END,
    updated_at_unix_ms = CASE
        WHEN updated_at_unix_ms < CAST(sqlc.arg(updated_at_unix_ms) AS BIGINT)
        THEN sqlc.arg(updated_at_unix_ms) ELSE updated_at_unix_ms
    END
WHERE owner_id = sqlc.arg(owner_id) AND session_id = sqlc.arg(session_id) AND node_id = sqlc.arg(node_id);

-- name: UpdateTerminalSessionRouteLease :execrows
UPDATE terminal_session_routes
SET lease_expires_unix_ms = CASE
        WHEN lease_expires_unix_ms < CAST(sqlc.arg(lease_expires_unix_ms) AS BIGINT)
        THEN sqlc.arg(lease_expires_unix_ms) ELSE lease_expires_unix_ms
    END,
    last_used_unix_ms = CASE
        WHEN last_used_unix_ms < CAST(sqlc.arg(last_used_unix_ms) AS BIGINT)
        THEN sqlc.arg(last_used_unix_ms) ELSE last_used_unix_ms
    END,
    updated_at_unix_ms = CASE
        WHEN updated_at_unix_ms < CAST(sqlc.arg(updated_at_unix_ms) AS BIGINT)
        THEN sqlc.arg(updated_at_unix_ms) ELSE updated_at_unix_ms
    END
WHERE owner_id = sqlc.arg(owner_id) AND session_id = sqlc.arg(session_id) AND node_id = sqlc.arg(node_id);
