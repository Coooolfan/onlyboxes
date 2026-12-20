-- name: CountAdminAccounts :one
SELECT COUNT(*)
FROM accounts
WHERE is_admin = 1;

-- name: CountAccounts :one
SELECT COUNT(*)
FROM accounts;

-- name: GetAccountByID :one
SELECT
    account_id,
    username,
    username_key,
    password_hash,
    hash_algo,
    is_admin,
    created_at_unix_ms,
    updated_at_unix_ms
FROM accounts
WHERE account_id = $1
LIMIT 1;

-- name: GetAccountByUsernameKey :one
SELECT
    account_id,
    username,
    username_key,
    password_hash,
    hash_algo,
    is_admin,
    created_at_unix_ms,
    updated_at_unix_ms
FROM accounts
WHERE username_key = $1
LIMIT 1;

-- name: GetFirstAdminAccount :one
SELECT
    account_id,
    username,
    username_key,
    password_hash,
    hash_algo,
    is_admin,
    created_at_unix_ms,
    updated_at_unix_ms
FROM accounts
WHERE is_admin = 1
ORDER BY created_at_unix_ms ASC, account_id ASC
LIMIT 1;

-- name: ListAccountsPage :many
SELECT
    account_id,
    username,
    is_admin,
    created_at_unix_ms,
    updated_at_unix_ms
FROM accounts
ORDER BY created_at_unix_ms DESC, account_id ASC
LIMIT sqlc.arg('limit')::bigint OFFSET sqlc.arg('offset')::bigint;

-- name: InsertAccount :exec
INSERT INTO accounts (
    account_id,
    username,
    username_key,
    password_hash,
    hash_algo,
    is_admin,
    created_at_unix_ms,
    updated_at_unix_ms
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: InsertAccountIfAbsent :execrows
INSERT INTO accounts (
    account_id,
    username,
    username_key,
    password_hash,
    hash_algo,
    is_admin,
    created_at_unix_ms,
    updated_at_unix_ms
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT DO NOTHING;

-- name: UpdateAccountPasswordByID :execrows
UPDATE accounts
SET password_hash = $1,
    hash_algo = $2,
    updated_at_unix_ms = $3
WHERE account_id = $4;

-- name: DeleteAccountByID :execrows
DELETE FROM accounts
WHERE account_id = $1;

-- name: DeleteNonAdminAccountByID :execrows
DELETE FROM accounts
WHERE account_id = $1
  AND is_admin = 0;
