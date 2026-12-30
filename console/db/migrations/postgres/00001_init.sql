-- +goose Up

CREATE TABLE accounts (
    account_id TEXT PRIMARY KEY,
    username TEXT NOT NULL,
    username_key TEXT NOT NULL,
    password_hash TEXT NOT NULL,
    hash_algo TEXT NOT NULL,
    is_admin BIGINT NOT NULL CHECK (is_admin IN (0, 1)),
    created_at_unix_ms BIGINT NOT NULL,
    updated_at_unix_ms BIGINT NOT NULL,
    UNIQUE (username_key)
);

CREATE INDEX idx_accounts_created
    ON accounts(created_at_unix_ms);

CREATE TABLE access_credentials (
    credential_id TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('mcp_token', 'api_key')),
    account_id TEXT NOT NULL REFERENCES accounts(account_id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    name_key TEXT NOT NULL,
    secret_hash TEXT NOT NULL,
    secret_masked TEXT NOT NULL,
    generated BIGINT NOT NULL DEFAULT 1 CHECK (generated IN (0, 1)),
    created_at_unix_ms BIGINT NOT NULL,
    updated_at_unix_ms BIGINT NOT NULL,
    UNIQUE(kind, account_id, name_key),
    UNIQUE(kind, secret_hash)
);

CREATE INDEX idx_access_credentials_account_kind_created
    ON access_credentials(account_id, kind, created_at_unix_ms);

CREATE TABLE dashboard_sessions (
    session_id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts(account_id) ON DELETE CASCADE,
    expires_at_unix_ms BIGINT NOT NULL,
    created_at_unix_ms BIGINT NOT NULL
);

CREATE INDEX idx_dashboard_sessions_account
    ON dashboard_sessions(account_id);

CREATE INDEX idx_dashboard_sessions_expires
    ON dashboard_sessions(expires_at_unix_ms);

CREATE TABLE worker_nodes (
    node_id TEXT PRIMARY KEY,
    provisioned BIGINT NOT NULL DEFAULT 0 CHECK (provisioned IN (0, 1)),
    owner_id TEXT REFERENCES accounts(account_id) ON DELETE CASCADE,
    worker_type TEXT NOT NULL DEFAULT '' CHECK (worker_type IN ('', 'normal', 'worker-sys')),
    node_name TEXT NOT NULL DEFAULT '',
    executor_kind TEXT NOT NULL DEFAULT '',
    version TEXT NOT NULL DEFAULT '',
    registered_at_unix_ms BIGINT NOT NULL,
    last_seen_at_unix_ms BIGINT NOT NULL
);

CREATE INDEX idx_worker_nodes_last_seen
    ON worker_nodes(last_seen_at_unix_ms);

CREATE INDEX idx_worker_nodes_owner_type
    ON worker_nodes(owner_id, worker_type)
    WHERE owner_id IS NOT NULL;

CREATE TABLE worker_labels (
    node_id TEXT NOT NULL,
    label_key TEXT NOT NULL,
    label_value TEXT NOT NULL,
    PRIMARY KEY (node_id, label_key),
    FOREIGN KEY (node_id) REFERENCES worker_nodes(node_id) ON DELETE CASCADE
);

CREATE TABLE worker_capabilities (
    node_id TEXT NOT NULL,
    capability_name TEXT NOT NULL,
    max_inflight BIGINT NOT NULL,
    PRIMARY KEY (node_id, capability_name),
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

CREATE TABLE tasks (
    task_id TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL REFERENCES accounts(account_id) ON DELETE CASCADE,
    request_id TEXT NOT NULL DEFAULT '',
    capability TEXT NOT NULL,
    input_json TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('queued', 'dispatched', 'running', 'succeeded', 'failed', 'timeout', 'canceled')),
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

CREATE INDEX idx_tasks_owner
    ON tasks(owner_id);

CREATE INDEX idx_tasks_status_expires
    ON tasks(status, expires_at_unix_ms);

CREATE UNIQUE INDEX idx_tasks_owner_request
    ON tasks(owner_id, request_id)
    WHERE request_id <> '';

CREATE TABLE terminal_session_routes (
    owner_id TEXT NOT NULL REFERENCES accounts(account_id) ON DELETE CASCADE,
    session_id TEXT NOT NULL,
    node_id TEXT NOT NULL REFERENCES worker_nodes(node_id) ON DELETE CASCADE,
    lease_expires_unix_ms BIGINT NOT NULL CHECK (lease_expires_unix_ms > 0),
    last_used_unix_ms BIGINT NOT NULL,
    created_at_unix_ms BIGINT NOT NULL,
    updated_at_unix_ms BIGINT NOT NULL,
    PRIMARY KEY (owner_id, session_id)
);

CREATE UNIQUE INDEX idx_terminal_session_routes_owner_session_node
    ON terminal_session_routes(owner_id, session_id, node_id);

CREATE INDEX idx_terminal_session_routes_node
    ON terminal_session_routes(node_id);

CREATE INDEX idx_terminal_session_routes_lease
    ON terminal_session_routes(lease_expires_unix_ms);

CREATE TABLE proxy_routes (
    route_key TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL,
    session_id TEXT NOT NULL,
    node_id TEXT NOT NULL,
    port BIGINT NOT NULL CHECK (port BETWEEN 1 AND 65535),
    created_at_unix_ms BIGINT NOT NULL,
    expires_at_unix_ms BIGINT NOT NULL CHECK (expires_at_unix_ms > created_at_unix_ms),
    FOREIGN KEY (owner_id, session_id, node_id)
        REFERENCES terminal_session_routes(owner_id, session_id, node_id)
        ON DELETE CASCADE
);

CREATE INDEX idx_proxy_routes_owner_session
    ON proxy_routes(owner_id, session_id, expires_at_unix_ms);

CREATE INDEX idx_proxy_routes_owner_session_node
    ON proxy_routes(owner_id, session_id, node_id);

CREATE INDEX idx_proxy_routes_expires
    ON proxy_routes(expires_at_unix_ms);

CREATE TABLE persistent_volumes (
    owner_id TEXT NOT NULL REFERENCES accounts(account_id) ON DELETE RESTRICT,
    volume_id TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('creating', 'ready', 'deleting', 'recovery_required')),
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

CREATE INDEX idx_persistent_volumes_pending_ops
    ON persistent_volumes(status, operation_until_unix_ms)
    WHERE status IN ('creating', 'deleting');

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
DROP TABLE persistent_volume_mount_attempts;
DROP TABLE persistent_volumes;
DROP TABLE proxy_routes;
DROP TABLE terminal_session_routes;
DROP TABLE tasks;
DROP TABLE worker_credentials;
DROP TABLE worker_capabilities;
DROP TABLE worker_labels;
DROP TABLE worker_nodes;
DROP TABLE dashboard_sessions;
DROP TABLE access_credentials;
DROP TABLE accounts;
