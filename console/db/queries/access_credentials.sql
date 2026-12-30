-- name: ListAccessCredentialsByAccountAndKind :many
SELECT
    credential_id,
    kind,
    account_id,
    name,
    name_key,
    secret_hash,
    secret_masked,
    generated,
    created_at_unix_ms,
    updated_at_unix_ms
FROM access_credentials
WHERE account_id = $1 AND kind = $2
ORDER BY created_at_unix_ms ASC, credential_id ASC;

-- name: GetAccessCredentialByID :one
SELECT
    credential_id,
    kind,
    account_id,
    name,
    name_key,
    secret_hash,
    secret_masked,
    generated,
    created_at_unix_ms,
    updated_at_unix_ms
FROM access_credentials
WHERE credential_id = $1
LIMIT 1;

-- name: GetAccessCredentialByAccountKindAndNameKey :one
SELECT
    credential_id,
    kind,
    account_id,
    name,
    name_key,
    secret_hash,
    secret_masked,
    generated,
    created_at_unix_ms,
    updated_at_unix_ms
FROM access_credentials
WHERE account_id = $1 AND kind = $2 AND name_key = $3
LIMIT 1;

-- name: GetAccessCredentialByKindAndHash :one
SELECT
    credential_id,
    kind,
    account_id,
    name,
    name_key,
    secret_hash,
    secret_masked,
    generated,
    created_at_unix_ms,
    updated_at_unix_ms
FROM access_credentials
WHERE kind = $1 AND secret_hash = $2
LIMIT 1;

-- name: InsertAccessCredential :execrows
INSERT INTO access_credentials (
    credential_id,
    kind,
    account_id,
    name,
    name_key,
    secret_hash,
    secret_masked,
    generated,
    created_at_unix_ms,
    updated_at_unix_ms
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT DO NOTHING;

-- name: DeleteAccessCredentialByIDKindAndAccount :execrows
DELETE FROM access_credentials
WHERE credential_id = $1 AND kind = $2 AND account_id = $3;
