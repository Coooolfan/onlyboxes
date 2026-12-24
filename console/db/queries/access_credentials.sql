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
WHERE account_id = ? AND kind = ?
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
WHERE credential_id = ?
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
WHERE account_id = ? AND kind = ? AND name_key = ?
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
WHERE kind = ? AND secret_hash = ?
LIMIT 1;

-- name: InsertAccessCredential :exec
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
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: DeleteAccessCredentialByIDKindAndAccount :execrows
DELETE FROM access_credentials
WHERE credential_id = ? AND kind = ? AND account_id = ?;
