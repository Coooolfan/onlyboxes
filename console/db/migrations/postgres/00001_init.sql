-- +goose Up
CREATE TABLE worker_nodes (
    node_id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL DEFAULT '',
    provisioned SMALLINT NOT NULL DEFAULT 0 CHECK (provisioned IN (0, 1)),
    node_name TEXT NOT NULL DEFAULT '',
    executor_kind TEXT NOT NULL DEFAULT '',
    version TEXT NOT NULL DEFAULT '',
    registered_at_unix_ms BIGINT NOT NULL,
    last_seen_at_unix_ms BIGINT NOT NULL
);

CREATE INDEX idx_worker_nodes_last_seen
    ON worker_nodes(last_seen_at_unix_ms);

CREATE INDEX idx_worker_nodes_status_probe
    ON worker_nodes(session_id, last_seen_at_unix_ms);

CREATE TABLE worker_capabilities (
    node_id TEXT NOT NULL,
    capability_name TEXT NOT NULL,
    max_inflight INTEGER NOT NULL,
    PRIMARY KEY (node_id, capability_name),
    FOREIGN KEY (node_id) REFERENCES worker_nodes(node_id) ON DELETE CASCADE
);

CREATE INDEX idx_worker_caps_lookup
    ON worker_capabilities(capability_name, node_id);

CREATE TABLE worker_labels (
    node_id TEXT NOT NULL,
    label_key TEXT NOT NULL,
    label_value TEXT NOT NULL,
    PRIMARY KEY (node_id, label_key),
    FOREIGN KEY (node_id) REFERENCES worker_nodes(node_id) ON DELETE CASCADE
);

CREATE TABLE worker_credentials (
    node_id TEXT PRIMARY KEY,
    secret_hash TEXT NOT NULL,
    hash_algo TEXT NOT NULL,
    created_at_unix_ms BIGINT NOT NULL,
    updated_at_unix_ms BIGINT NOT NULL,
    FOREIGN KEY (node_id) REFERENCES worker_nodes(node_id) ON DELETE CASCADE
);

CREATE TABLE accounts (
    account_id TEXT PRIMARY KEY,
    username TEXT NOT NULL,
    username_key TEXT NOT NULL,
    password_hash TEXT NOT NULL,
    hash_algo TEXT NOT NULL,
    is_admin SMALLINT NOT NULL CHECK (is_admin IN (0, 1)),
    created_at_unix_ms BIGINT NOT NULL,
    updated_at_unix_ms BIGINT NOT NULL,
    UNIQUE (username_key)
);

CREATE INDEX idx_accounts_created
    ON accounts(created_at_unix_ms);

CREATE TABLE trusted_tokens (
    token_id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL,
    name TEXT NOT NULL,
    name_key TEXT NOT NULL,
    token_hash TEXT NOT NULL,
    token_masked TEXT NOT NULL,
    generated SMALLINT NOT NULL CHECK (generated IN (0, 1)),
    created_at_unix_ms BIGINT NOT NULL,
    updated_at_unix_ms BIGINT NOT NULL,
    UNIQUE (account_id, name_key),
    UNIQUE (token_hash),
    FOREIGN KEY (account_id) REFERENCES accounts(account_id) ON DELETE CASCADE
);

CREATE INDEX idx_trusted_tokens_account_created
    ON trusted_tokens(account_id, created_at_unix_ms);

CREATE TABLE api_keys (
    api_key_id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL,
    name TEXT NOT NULL,
    name_key TEXT NOT NULL,
    key_hash TEXT NOT NULL,
    key_masked TEXT NOT NULL,
    created_at_unix_ms BIGINT NOT NULL,
    updated_at_unix_ms BIGINT NOT NULL,
    UNIQUE (account_id, name_key),
    UNIQUE (key_hash),
    FOREIGN KEY (account_id) REFERENCES accounts(account_id) ON DELETE CASCADE
);

CREATE INDEX idx_api_keys_account_created
    ON api_keys(account_id, created_at_unix_ms);

CREATE TABLE tasks (
    task_id TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL,
    request_id TEXT NOT NULL DEFAULT '',
    capability TEXT NOT NULL,
    input_json TEXT NOT NULL,
    status TEXT NOT NULL CHECK (
        status IN ('queued', 'dispatched', 'running', 'succeeded', 'failed', 'timeout', 'canceled')
    ),
    command_id TEXT NOT NULL DEFAULT '',
    result_json TEXT NOT NULL DEFAULT '',
    error_code TEXT NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    created_at_unix_ms BIGINT NOT NULL,
    updated_at_unix_ms BIGINT NOT NULL,
    deadline_at_unix_ms BIGINT NOT NULL,
    completed_at_unix_ms BIGINT NOT NULL DEFAULT 0,
    expires_at_unix_ms BIGINT NOT NULL DEFAULT 0
);

CREATE UNIQUE INDEX idx_tasks_owner_request_unique
    ON tasks(owner_id, request_id)
    WHERE request_id <> '';

CREATE INDEX idx_tasks_owner_created
    ON tasks(owner_id, created_at_unix_ms DESC);

CREATE INDEX idx_tasks_expires
    ON tasks(expires_at_unix_ms);

CREATE INDEX idx_tasks_status
    ON tasks(status);

CREATE TABLE terminal_session_routes (
    scoped_session_id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL,
    lease_expires_unix_ms BIGINT NOT NULL CHECK (lease_expires_unix_ms > 0),
    last_used_unix_ms BIGINT NOT NULL,
    created_at_unix_ms BIGINT NOT NULL,
    updated_at_unix_ms BIGINT NOT NULL,
    CONSTRAINT idx_terminal_session_routes_scoped_node UNIQUE (scoped_session_id, node_id)
);

CREATE INDEX idx_terminal_session_routes_node
    ON terminal_session_routes(node_id);

CREATE INDEX idx_terminal_session_routes_lease
    ON terminal_session_routes(lease_expires_unix_ms);

CREATE TABLE proxy_routes (
    route_key TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL REFERENCES accounts(account_id) ON DELETE CASCADE,
    session_id TEXT NOT NULL,
    scoped_session_id TEXT NOT NULL,
    worker_id TEXT NOT NULL,
    port INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    created_at_unix_ms BIGINT NOT NULL,
    expires_at_unix_ms BIGINT NOT NULL CHECK (expires_at_unix_ms > created_at_unix_ms),
    FOREIGN KEY (scoped_session_id, worker_id)
        REFERENCES terminal_session_routes(scoped_session_id, node_id)
        ON DELETE CASCADE
);

CREATE INDEX idx_proxy_routes_owner
    ON proxy_routes(owner_id);

CREATE INDEX idx_proxy_routes_owner_session
    ON proxy_routes(owner_id, session_id);

CREATE INDEX idx_proxy_routes_expires
    ON proxy_routes(expires_at_unix_ms);

CREATE INDEX idx_proxy_routes_scoped_session
    ON proxy_routes(scoped_session_id);

CREATE TABLE persistent_volumes (
    owner_id TEXT NOT NULL,
    volume_id TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('creating', 'ready', 'deleting')),
    size_bytes BIGINT NOT NULL DEFAULT 0,
    backend TEXT NOT NULL DEFAULT '',
    created_at_unix_ms BIGINT NOT NULL,
    updated_at_unix_ms BIGINT NOT NULL,
    operation_node TEXT NOT NULL DEFAULT '',
    operation_until_unix_ms BIGINT NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    mount_node TEXT NOT NULL DEFAULT '',
    mount_session TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (owner_id, volume_id)
);

CREATE INDEX idx_persistent_volumes_operations
    ON persistent_volumes(status, operation_until_unix_ms, updated_at_unix_ms);

CREATE TABLE persistent_volume_mount_attempts (
    owner_id TEXT NOT NULL,
    volume_id TEXT NOT NULL,
    command_id TEXT PRIMARY KEY,
    expires_at_unix_ms BIGINT NOT NULL,
    FOREIGN KEY (owner_id, volume_id)
        REFERENCES persistent_volumes(owner_id, volume_id) ON DELETE CASCADE
);

CREATE INDEX idx_persistent_volume_mount_attempts_volume
    ON persistent_volume_mount_attempts(owner_id, volume_id, expires_at_unix_ms);

-- +goose Down
DROP TABLE IF EXISTS persistent_volume_mount_attempts;
DROP TABLE IF EXISTS persistent_volumes;
DROP TABLE IF EXISTS proxy_routes;
DROP TABLE IF EXISTS terminal_session_routes;
DROP TABLE IF EXISTS tasks;
DROP TABLE IF EXISTS api_keys;
DROP TABLE IF EXISTS trusted_tokens;
DROP TABLE IF EXISTS accounts;
DROP TABLE IF EXISTS worker_credentials;
DROP TABLE IF EXISTS worker_labels;
DROP TABLE IF EXISTS worker_capabilities;
DROP TABLE IF EXISTS worker_nodes;
