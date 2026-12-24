-- name: InsertProxyRoute :execrows
INSERT INTO proxy_routes (
    route_key,
    owner_id,
    session_id,
    node_id,
    port,
    created_at_unix_ms,
    expires_at_unix_ms
) VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(route_key) DO NOTHING;

-- name: GetActiveProxyRouteByKey :one
SELECT
    route_key,
    owner_id,
    session_id,
    node_id,
    port,
    created_at_unix_ms,
    expires_at_unix_ms
FROM proxy_routes
WHERE route_key = ? AND expires_at_unix_ms > ?
LIMIT 1;

-- name: CountActiveProxyRoutesByOwner :one
SELECT COUNT(*)
FROM proxy_routes
WHERE owner_id = ? AND expires_at_unix_ms > ?;

-- name: CountActiveProxyRoutesByOwnerAndSession :one
SELECT COUNT(*)
FROM proxy_routes
WHERE owner_id = ? AND session_id = ? AND expires_at_unix_ms > ?;

-- name: DeleteActiveProxyRouteByKeyAndOwner :execrows
DELETE FROM proxy_routes
WHERE route_key = ? AND owner_id = ? AND expires_at_unix_ms > ?;

-- name: DeleteExpiredProxyRoutes :execrows
DELETE FROM proxy_routes
WHERE expires_at_unix_ms <= ?;

-- name: ListActiveProxyRoutes :many
SELECT
    route_key,
    owner_id,
    session_id,
    node_id,
    port,
    created_at_unix_ms,
    expires_at_unix_ms
FROM proxy_routes
WHERE expires_at_unix_ms > ?
ORDER BY created_at_unix_ms DESC, route_key ASC;

-- name: ListActiveProxyRoutesByOwner :many
SELECT
    route_key,
    owner_id,
    session_id,
    node_id,
    port,
    created_at_unix_ms,
    expires_at_unix_ms
FROM proxy_routes
WHERE owner_id = ? AND expires_at_unix_ms > ?
ORDER BY created_at_unix_ms DESC, route_key ASC;
