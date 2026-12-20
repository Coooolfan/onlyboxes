-- name: InsertProxyRoute :execrows
INSERT INTO proxy_routes (
    route_key,
    owner_id,
    session_id,
    scoped_session_id,
    worker_id,
    port,
    created_at_unix_ms,
    expires_at_unix_ms
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT(route_key) DO NOTHING;

-- name: DeleteProxyRouteByKeyAndOwner :execrows
DELETE FROM proxy_routes
WHERE route_key = $1 AND owner_id = $2;

-- name: DeleteExpiredProxyRoutes :execrows
DELETE FROM proxy_routes
WHERE expires_at_unix_ms <= $1;

-- name: ListActiveProxyRoutes :many
SELECT
    route_key,
    owner_id,
    session_id,
    scoped_session_id,
    worker_id,
    port,
    created_at_unix_ms,
    expires_at_unix_ms
FROM proxy_routes
WHERE expires_at_unix_ms > $1
ORDER BY created_at_unix_ms ASC, route_key ASC;
