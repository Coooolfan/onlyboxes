-- name: ListTrustedTokensByAccount :many
SELECT
    token_id,
    account_id,
    name,
    name_key,
    token_hash,
    token_masked,
    generated,
    created_at_unix_ms,
    updated_at_unix_ms
FROM trusted_tokens
WHERE account_id = $1
ORDER BY created_at_unix_ms ASC, token_id ASC;

-- name: GetTrustedTokenByID :one
SELECT
    token_id,
    account_id,
    name,
    name_key,
    token_hash,
    token_masked,
    generated,
    created_at_unix_ms,
    updated_at_unix_ms
FROM trusted_tokens
WHERE token_id = $1
LIMIT 1;

-- name: GetTrustedTokenByAccountAndNameKey :one
SELECT
    token_id,
    account_id,
    name,
    name_key,
    token_hash,
    token_masked,
    generated,
    created_at_unix_ms,
    updated_at_unix_ms
FROM trusted_tokens
WHERE account_id = $1 AND name_key = $2
LIMIT 1;

-- name: GetTrustedTokenByHash :one
SELECT
    token_id,
    account_id,
    name,
    name_key,
    token_hash,
    token_masked,
    generated,
    created_at_unix_ms,
    updated_at_unix_ms
FROM trusted_tokens
WHERE token_hash = $1
LIMIT 1;

-- name: InsertTrustedToken :exec
INSERT INTO trusted_tokens (
    token_id,
    account_id,
    name,
    name_key,
    token_hash,
    token_masked,
    generated,
    created_at_unix_ms,
    updated_at_unix_ms
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: InsertTrustedTokenIfAbsent :execrows
INSERT INTO trusted_tokens (
    token_id,
    account_id,
    name,
    name_key,
    token_hash,
    token_masked,
    generated,
    created_at_unix_ms,
    updated_at_unix_ms
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT DO NOTHING;

-- name: DeleteTrustedTokenByIDAndAccount :execrows
DELETE FROM trusted_tokens
WHERE token_id = $1 AND account_id = $2;
