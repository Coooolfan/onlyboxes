-- name: InsertProxyRoute :execrows
INSERT INTO proxy_routes (
    route_key,
    owner_id,
    session_id,
    node_id,
    port,
    created_at_unix_ms,
    expires_at_unix_ms
) VALUES ($1, $2, $3, $4, $5, $6, $7)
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
WHERE route_key = $1 AND expires_at_unix_ms > $2
LIMIT 1;

-- name: CountActiveProxyRoutesByOwner :one
SELECT COUNT(*)
FROM proxy_routes
WHERE owner_id = $1 AND expires_at_unix_ms > $2;

-- name: CountActiveProxyRoutesByOwnerAndSession :one
SELECT COUNT(*)
FROM proxy_routes
WHERE owner_id = $1 AND session_id = $2 AND expires_at_unix_ms > $3;

-- name: DeleteActiveProxyRouteByKeyAndOwner :execrows
DELETE FROM proxy_routes
WHERE route_key = $1 AND owner_id = $2 AND expires_at_unix_ms > $3;

-- name: DeleteExpiredProxyRoutes :execrows
DELETE FROM proxy_routes
WHERE expires_at_unix_ms <= $1;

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
WHERE (owner_id = $1 OR $1 = '') AND expires_at_unix_ms > $2
ORDER BY created_at_unix_ms DESC, route_key ASC;
