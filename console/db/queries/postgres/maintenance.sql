-- name: MarkNonTerminalTasksFailedOnStartup :execrows
UPDATE tasks
SET status = 'failed',
    error_code = 'console_restarted',
    error_message = 'task interrupted by console restart',
    updated_at_unix_ms = $1,
    completed_at_unix_ms = $2,
    expires_at_unix_ms = $3
WHERE status IN ('queued', 'dispatched', 'running');
