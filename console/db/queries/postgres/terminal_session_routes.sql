-- name: UpsertTerminalSessionRoute :execrows
INSERT INTO terminal_session_routes (
    scoped_session_id,
    node_id,
    lease_expires_unix_ms,
    last_used_unix_ms,
    created_at_unix_ms,
    updated_at_unix_ms
) VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT(scoped_session_id) DO UPDATE SET
    lease_expires_unix_ms = GREATEST(terminal_session_routes.lease_expires_unix_ms, excluded.lease_expires_unix_ms),
    last_used_unix_ms = GREATEST(terminal_session_routes.last_used_unix_ms, excluded.last_used_unix_ms),
    updated_at_unix_ms = GREATEST(terminal_session_routes.updated_at_unix_ms, excluded.updated_at_unix_ms)
WHERE terminal_session_routes.node_id = excluded.node_id;

-- name: DeleteTerminalSessionRouteBySessionAndNode :execrows
DELETE FROM terminal_session_routes
WHERE scoped_session_id = $1 AND node_id = $2;

-- name: DeleteTerminalSessionRoutesByNode :execrows
DELETE FROM terminal_session_routes
WHERE node_id = $1;

-- name: DeleteExpiredTerminalSessionRoutes :execrows
DELETE FROM terminal_session_routes
WHERE lease_expires_unix_ms <= $1;

-- name: ListActiveTerminalSessionRoutes :many
SELECT
    scoped_session_id,
    node_id,
    lease_expires_unix_ms,
    last_used_unix_ms,
    created_at_unix_ms,
    updated_at_unix_ms
FROM terminal_session_routes
WHERE lease_expires_unix_ms > $1
ORDER BY node_id ASC, scoped_session_id ASC;

-- name: GetTerminalSessionRouteBySession :one
SELECT
    scoped_session_id,
    node_id,
    lease_expires_unix_ms,
    last_used_unix_ms,
    created_at_unix_ms,
    updated_at_unix_ms
FROM terminal_session_routes
WHERE scoped_session_id = $1
LIMIT 1;
