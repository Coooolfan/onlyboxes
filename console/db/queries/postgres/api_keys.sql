-- name: ListAPIKeysByAccount :many
SELECT
    api_key_id,
    account_id,
    name,
    name_key,
    key_hash,
    key_masked,
    created_at_unix_ms,
    updated_at_unix_ms
FROM api_keys
WHERE account_id = $1
ORDER BY created_at_unix_ms ASC, api_key_id ASC;

-- name: GetAPIKeyByID :one
SELECT
    api_key_id,
    account_id,
    name,
    name_key,
    key_hash,
    key_masked,
    created_at_unix_ms,
    updated_at_unix_ms
FROM api_keys
WHERE api_key_id = $1
LIMIT 1;

-- name: GetAPIKeyByAccountAndNameKey :one
SELECT
    api_key_id,
    account_id,
    name,
    name_key,
    key_hash,
    key_masked,
    created_at_unix_ms,
    updated_at_unix_ms
FROM api_keys
WHERE account_id = $1 AND name_key = $2
LIMIT 1;

-- name: GetAPIKeyByHash :one
SELECT
    api_key_id,
    account_id,
    name,
    name_key,
    key_hash,
    key_masked,
    created_at_unix_ms,
    updated_at_unix_ms
FROM api_keys
WHERE key_hash = $1
LIMIT 1;

-- name: InsertAPIKey :exec
INSERT INTO api_keys (
    api_key_id,
    account_id,
    name,
    name_key,
    key_hash,
    key_masked,
    created_at_unix_ms,
    updated_at_unix_ms
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: InsertAPIKeyIfAbsent :execrows
INSERT INTO api_keys (
    api_key_id,
    account_id,
    name,
    name_key,
    key_hash,
    key_masked,
    created_at_unix_ms,
    updated_at_unix_ms
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT DO NOTHING;

-- name: DeleteAPIKeyByIDAndAccount :execrows
DELETE FROM api_keys
WHERE api_key_id = $1 AND account_id = $2;
