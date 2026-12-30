-- name: InsertDashboardSession :exec
INSERT INTO dashboard_sessions (
    session_id,
    account_id,
    expires_at_unix_ms,
    created_at_unix_ms
) VALUES ($1, $2, $3, $4);

-- name: GetDashboardSessionAccount :one
SELECT
    ds.session_id,
    ds.expires_at_unix_ms,
    a.account_id,
    a.username,
    a.is_admin
FROM dashboard_sessions ds
JOIN accounts a ON a.account_id = ds.account_id
WHERE ds.session_id = $1
LIMIT 1;

-- name: DeleteDashboardSessionByID :exec
DELETE FROM dashboard_sessions
WHERE session_id = $1;

-- name: DeleteDashboardSessionsByAccountID :exec
DELETE FROM dashboard_sessions
WHERE account_id = $1;

-- name: DeleteExpiredDashboardSessions :execrows
DELETE FROM dashboard_sessions
WHERE expires_at_unix_ms <= $1;
