-- name: InsertTask :exec
INSERT INTO tasks (
    task_id,
    owner_id,
    request_id,
    capability,
    input_json,
    status,
    command_id,
    result_json,
    error_code,
    error_message,
    created_at_unix_ms,
    updated_at_unix_ms,
    deadline_at_unix_ms,
    completed_at_unix_ms,
    expires_at_unix_ms
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15);

-- name: GetTaskByID :one
SELECT
    task_id,
    owner_id,
    request_id,
    capability,
    input_json,
    status,
    command_id,
    result_json,
    error_code,
    error_message,
    created_at_unix_ms,
    updated_at_unix_ms,
    deadline_at_unix_ms,
    completed_at_unix_ms,
    expires_at_unix_ms
FROM tasks
WHERE task_id = $1
LIMIT 1;

-- name: GetTaskByOwnerAndRequest :one
SELECT
    task_id,
    owner_id,
    request_id,
    capability,
    input_json,
    status,
    command_id,
    result_json,
    error_code,
    error_message,
    created_at_unix_ms,
    updated_at_unix_ms,
    deadline_at_unix_ms,
    completed_at_unix_ms,
    expires_at_unix_ms
FROM tasks
WHERE owner_id = $1 AND request_id = $2
LIMIT 1;

-- name: MarkTaskDispatched :execrows
UPDATE tasks
SET status = 'dispatched',
    updated_at_unix_ms = $1
WHERE task_id = $2
  AND status IN ('queued', 'dispatched', 'running');

-- name: MarkTaskRunning :execrows
UPDATE tasks
SET status = 'running',
    command_id = $1,
    updated_at_unix_ms = $2
WHERE task_id = $3
  AND status IN ('queued', 'dispatched', 'running');

-- name: MarkTaskTerminal :execrows
UPDATE tasks
SET status = $1,
    result_json = $2,
    error_code = $3,
    error_message = $4,
    updated_at_unix_ms = $5,
    completed_at_unix_ms = $6,
    expires_at_unix_ms = $7
WHERE task_id = $8
  AND status IN ('queued', 'dispatched', 'running');

-- name: DeleteExpiredTerminalTasks :execrows
DELETE FROM tasks
WHERE status IN ('succeeded', 'failed', 'timeout', 'canceled')
  AND expires_at_unix_ms > 0
  AND expires_at_unix_ms <= $1;
