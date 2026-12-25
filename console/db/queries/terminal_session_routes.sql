-- name: UpsertTerminalSessionRoute :execrows
INSERT INTO terminal_session_routes (
    owner_id,
    session_id,
    node_id,
    lease_expires_unix_ms,
    last_used_unix_ms,
    created_at_unix_ms,
    updated_at_unix_ms
) VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(owner_id, session_id) DO UPDATE SET
    lease_expires_unix_ms = MAX(terminal_session_routes.lease_expires_unix_ms, excluded.lease_expires_unix_ms),
    last_used_unix_ms = MAX(terminal_session_routes.last_used_unix_ms, excluded.last_used_unix_ms),
    updated_at_unix_ms = MAX(terminal_session_routes.updated_at_unix_ms, excluded.updated_at_unix_ms)
WHERE terminal_session_routes.node_id = excluded.node_id;

-- name: DeleteTerminalSessionRouteBySessionAndNode :execrows
DELETE FROM terminal_session_routes
WHERE owner_id = ? AND session_id = ? AND node_id = ?;

-- name: DeleteTerminalSessionRoutesByNode :execrows
DELETE FROM terminal_session_routes
WHERE node_id = ?;

-- name: DeleteExpiredTerminalSessionRoutes :execrows
DELETE FROM terminal_session_routes
WHERE lease_expires_unix_ms <= ?;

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
WHERE lease_expires_unix_ms > ?
ORDER BY node_id ASC, owner_id ASC, session_id ASC;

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
WHERE owner_id = ? AND session_id = ?
LIMIT 1;

-- name: ListActiveTerminalSessionRoutesByOwner :many
SELECT
    owner_id,
    session_id,
    node_id,
    lease_expires_unix_ms,
    last_used_unix_ms,
    created_at_unix_ms,
    updated_at_unix_ms
FROM terminal_session_routes
WHERE owner_id = ? AND lease_expires_unix_ms > ?
ORDER BY created_at_unix_ms DESC, session_id ASC;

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
WHERE node_id = ? AND lease_expires_unix_ms > ?
ORDER BY owner_id ASC, session_id ASC;

-- name: TouchTerminalSessionRouteLastUsed :execrows
UPDATE terminal_session_routes
SET last_used_unix_ms = MAX(last_used_unix_ms, ?),
    updated_at_unix_ms = MAX(updated_at_unix_ms, ?)
WHERE owner_id = ? AND session_id = ? AND node_id = ?;

-- name: DeleteTerminalSessionRouteByOwnerAndSession :execrows
DELETE FROM terminal_session_routes
WHERE owner_id = ? AND session_id = ?;
