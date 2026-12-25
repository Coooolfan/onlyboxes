-- +goose Up
-- +goose NO TRANSACTION
PRAGMA foreign_keys = OFF;
BEGIN IMMEDIATE;

DROP TABLE IF EXISTS dashboard_credentials;

CREATE TABLE access_credentials (
    credential_id TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('mcp_token', 'api_key')),
    account_id TEXT NOT NULL REFERENCES accounts(account_id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    name_key TEXT NOT NULL,
    secret_hash TEXT NOT NULL,
    secret_masked TEXT NOT NULL,
    generated INTEGER NOT NULL DEFAULT 1 CHECK (generated IN (0, 1)),
    created_at_unix_ms INTEGER NOT NULL,
    updated_at_unix_ms INTEGER NOT NULL,
    UNIQUE(kind, account_id, name_key),
    UNIQUE(kind, secret_hash)
);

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
)
SELECT
    t.token_id,
    'mcp_token',
    t.account_id,
    t.name,
    t.name_key,
    t.token_hash,
    t.token_masked,
    t.generated,
    t.created_at_unix_ms,
    t.updated_at_unix_ms
FROM trusted_tokens t
WHERE EXISTS (
    SELECT 1 FROM accounts a WHERE a.account_id = t.account_id
);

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
)
SELECT
    k.api_key_id,
    'api_key',
    k.account_id,
    k.name,
    k.name_key,
    k.key_hash,
    k.key_masked,
    1,
    k.created_at_unix_ms,
    k.updated_at_unix_ms
FROM api_keys k
WHERE EXISTS (
    SELECT 1 FROM accounts a WHERE a.account_id = k.account_id
);

DROP TABLE IF EXISTS trusted_tokens;
DROP TABLE IF EXISTS api_keys;

CREATE INDEX idx_access_credentials_account_kind_created
    ON access_credentials(account_id, kind, created_at_unix_ms);

CREATE TABLE worker_nodes_new (
    node_id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL DEFAULT '',
    provisioned INTEGER NOT NULL DEFAULT 0 CHECK (provisioned IN (0, 1)),
    owner_id TEXT REFERENCES accounts(account_id) ON DELETE CASCADE,
    worker_type TEXT NOT NULL DEFAULT '' CHECK (worker_type IN ('', 'normal', 'worker-sys')),
    node_name TEXT NOT NULL DEFAULT '',
    executor_kind TEXT NOT NULL DEFAULT '',
    version TEXT NOT NULL DEFAULT '',
    registered_at_unix_ms INTEGER NOT NULL,
    last_seen_at_unix_ms INTEGER NOT NULL
);

INSERT INTO worker_nodes_new (
    node_id,
    session_id,
    provisioned,
    owner_id,
    worker_type,
    node_name,
    executor_kind,
    version,
    registered_at_unix_ms,
    last_seen_at_unix_ms
)
SELECT
    wn.node_id,
    wn.session_id,
    wn.provisioned,
    NULLIF(TRIM(COALESCE(owner_lbl.label_value, '')), '') AS owner_id,
    CASE
        WHEN LOWER(TRIM(COALESCE(type_lbl.label_value, ''))) IN ('normal', 'worker-sys')
            THEN LOWER(TRIM(type_lbl.label_value))
        ELSE ''
    END AS worker_type,
    wn.node_name,
    wn.executor_kind,
    wn.version,
    wn.registered_at_unix_ms,
    wn.last_seen_at_unix_ms
FROM worker_nodes wn
LEFT JOIN worker_labels owner_lbl
    ON owner_lbl.node_id = wn.node_id
    AND owner_lbl.label_key = 'obx.owner_id'
LEFT JOIN worker_labels type_lbl
    ON type_lbl.node_id = wn.node_id
    AND type_lbl.label_key = 'obx.worker_type'
WHERE NULLIF(TRIM(COALESCE(owner_lbl.label_value, '')), '') IS NULL
   OR EXISTS (
       SELECT 1 FROM accounts a
       WHERE a.account_id = TRIM(owner_lbl.label_value)
   );

DROP TABLE worker_nodes;
ALTER TABLE worker_nodes_new RENAME TO worker_nodes;

CREATE INDEX idx_worker_nodes_last_seen
    ON worker_nodes(last_seen_at_unix_ms);
CREATE INDEX idx_worker_nodes_status_probe
    ON worker_nodes(session_id, last_seen_at_unix_ms);
CREATE INDEX idx_worker_nodes_owner_type
    ON worker_nodes(owner_id, worker_type)
    WHERE owner_id IS NOT NULL;

DELETE FROM worker_labels
WHERE label_key IN ('obx.owner_id', 'obx.worker_type')
   OR node_id NOT IN (SELECT node_id FROM worker_nodes);
DELETE FROM worker_capabilities
WHERE node_id NOT IN (SELECT node_id FROM worker_nodes);
DELETE FROM worker_credentials
WHERE node_id NOT IN (SELECT node_id FROM worker_nodes);

DROP INDEX IF EXISTS idx_worker_caps_lookup;
CREATE INDEX idx_worker_caps_lookup
    ON worker_capabilities(LOWER(capability_name), node_id);

CREATE TABLE terminal_session_routes_new (
    owner_id TEXT NOT NULL REFERENCES accounts(account_id) ON DELETE CASCADE,
    session_id TEXT NOT NULL,
    node_id TEXT NOT NULL REFERENCES worker_nodes(node_id) ON DELETE CASCADE,
    lease_expires_unix_ms INTEGER NOT NULL CHECK (lease_expires_unix_ms > 0),
    last_used_unix_ms INTEGER NOT NULL,
    created_at_unix_ms INTEGER NOT NULL,
    updated_at_unix_ms INTEGER NOT NULL,
    PRIMARY KEY (owner_id, session_id)
);

INSERT OR IGNORE INTO terminal_session_routes_new (
    owner_id,
    session_id,
    node_id,
    lease_expires_unix_ms,
    last_used_unix_ms,
    created_at_unix_ms,
    updated_at_unix_ms
)
SELECT
    substr(scoped_session_id, 5, instr(substr(scoped_session_id, 5), ':') - 1) AS owner_id,
    substr(scoped_session_id, 5 + instr(substr(scoped_session_id, 5), ':')) AS session_id,
    node_id,
    lease_expires_unix_ms,
    last_used_unix_ms,
    created_at_unix_ms,
    updated_at_unix_ms
FROM terminal_session_routes
WHERE scoped_session_id GLOB 'obx:*:*'
  AND lease_expires_unix_ms > 0
  AND instr(substr(scoped_session_id, 5), ':') > 1
  AND length(substr(scoped_session_id, 5 + instr(substr(scoped_session_id, 5), ':'))) > 0
  AND EXISTS (
      SELECT 1 FROM accounts a
      WHERE a.account_id = substr(scoped_session_id, 5, instr(substr(scoped_session_id, 5), ':') - 1)
  )
  AND EXISTS (
      SELECT 1 FROM worker_nodes wn
      WHERE wn.node_id = terminal_session_routes.node_id
  );

CREATE TABLE proxy_routes_new (
    route_key TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL,
    session_id TEXT NOT NULL,
    node_id TEXT NOT NULL,
    port INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    created_at_unix_ms INTEGER NOT NULL,
    expires_at_unix_ms INTEGER NOT NULL CHECK (expires_at_unix_ms > created_at_unix_ms),
    FOREIGN KEY (owner_id, session_id, node_id)
        REFERENCES terminal_session_routes(owner_id, session_id, node_id)
        ON DELETE CASCADE
);

INSERT INTO proxy_routes_new (
    route_key,
    owner_id,
    session_id,
    node_id,
    port,
    created_at_unix_ms,
    expires_at_unix_ms
)
SELECT
    pr.route_key,
    pr.owner_id,
    pr.session_id,
    pr.worker_id,
    pr.port,
    pr.created_at_unix_ms,
    pr.expires_at_unix_ms
FROM proxy_routes pr
WHERE pr.port BETWEEN 1 AND 65535
  AND pr.expires_at_unix_ms > pr.created_at_unix_ms
  AND EXISTS (
      SELECT 1 FROM terminal_session_routes_new tsr
      WHERE tsr.owner_id = pr.owner_id
        AND tsr.session_id = pr.session_id
        AND tsr.node_id = pr.worker_id
  );

DROP TABLE proxy_routes;
DROP TABLE terminal_session_routes;

ALTER TABLE terminal_session_routes_new RENAME TO terminal_session_routes;
ALTER TABLE proxy_routes_new RENAME TO proxy_routes;

CREATE UNIQUE INDEX idx_terminal_session_routes_owner_session_node
    ON terminal_session_routes(owner_id, session_id, node_id);
CREATE INDEX idx_terminal_session_routes_node
    ON terminal_session_routes(node_id);
CREATE INDEX idx_terminal_session_routes_lease
    ON terminal_session_routes(lease_expires_unix_ms);

CREATE INDEX idx_proxy_routes_owner_session
    ON proxy_routes(owner_id, session_id, expires_at_unix_ms);
CREATE INDEX idx_proxy_routes_owner_session_node
    ON proxy_routes(owner_id, session_id, node_id);
CREATE INDEX idx_proxy_routes_expires
    ON proxy_routes(expires_at_unix_ms);

CREATE TABLE tasks_new (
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
    created_at_unix_ms INTEGER NOT NULL,
    updated_at_unix_ms INTEGER NOT NULL,
    deadline_at_unix_ms INTEGER NOT NULL,
    completed_at_unix_ms INTEGER NOT NULL DEFAULT 0,
    expires_at_unix_ms INTEGER NOT NULL DEFAULT 0
);

INSERT INTO tasks_new (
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
)
SELECT
    t.task_id,
    t.owner_id,
    t.request_id,
    t.capability,
    t.input_json,
    t.status,
    t.command_id,
    t.result_json,
    t.error_code,
    t.error_message,
    t.created_at_unix_ms,
    t.updated_at_unix_ms,
    t.deadline_at_unix_ms,
    t.completed_at_unix_ms,
    t.expires_at_unix_ms
FROM tasks t
WHERE EXISTS (
    SELECT 1 FROM accounts a WHERE a.account_id = t.owner_id
);

DROP TABLE tasks;
ALTER TABLE tasks_new RENAME TO tasks;

CREATE INDEX idx_tasks_owner
    ON tasks(owner_id);
CREATE INDEX idx_tasks_status_expires
    ON tasks(status, expires_at_unix_ms);
CREATE UNIQUE INDEX idx_tasks_owner_request
    ON tasks(owner_id, request_id)
    WHERE request_id <> '';

CREATE TABLE persistent_volumes_new (
    owner_id TEXT NOT NULL REFERENCES accounts(account_id) ON DELETE RESTRICT,
    volume_id TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('creating', 'ready', 'deleting', 'recovery_required')),
    size_bytes INTEGER NOT NULL DEFAULT 0,
    backend TEXT NOT NULL DEFAULT '',
    created_at_unix_ms INTEGER NOT NULL,
    updated_at_unix_ms INTEGER NOT NULL,
    operation_node TEXT NOT NULL DEFAULT '',
    operation_until_unix_ms INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    mount_node TEXT NOT NULL DEFAULT '',
    mount_session TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (owner_id, volume_id)
);

INSERT INTO persistent_volumes_new (
    owner_id,
    volume_id,
    status,
    size_bytes,
    backend,
    created_at_unix_ms,
    updated_at_unix_ms,
    operation_node,
    operation_until_unix_ms,
    last_error,
    mount_node,
    mount_session
)
SELECT
    pv.owner_id,
    pv.volume_id,
    CASE
        WHEN pv.status IN ('creating', 'deleting') AND pv.last_error = 'volume_manual_recovery_required'
            THEN 'recovery_required'
        ELSE pv.status
    END AS status,
    pv.size_bytes,
    pv.backend,
    pv.created_at_unix_ms,
    pv.updated_at_unix_ms,
    pv.operation_node,
    pv.operation_until_unix_ms,
    pv.last_error,
    pv.mount_node,
    pv.mount_session
FROM persistent_volumes pv
WHERE EXISTS (
    SELECT 1 FROM accounts a WHERE a.account_id = pv.owner_id
);

DELETE FROM persistent_volume_mount_attempts
WHERE NOT EXISTS (
    SELECT 1 FROM persistent_volumes_new pv
    WHERE pv.owner_id = persistent_volume_mount_attempts.owner_id
      AND pv.volume_id = persistent_volume_mount_attempts.volume_id
);

DROP TABLE persistent_volumes;
ALTER TABLE persistent_volumes_new RENAME TO persistent_volumes;

CREATE INDEX idx_persistent_volumes_pending_ops
    ON persistent_volumes(status, operation_until_unix_ms)
    WHERE status IN ('creating', 'deleting');

COMMIT;
PRAGMA foreign_keys = ON;

-- +goose Down
-- +goose NO TRANSACTION
PRAGMA foreign_keys = OFF;
BEGIN IMMEDIATE;

CREATE TABLE dashboard_credentials (
    singleton_id INTEGER PRIMARY KEY CHECK (singleton_id = 1),
    username TEXT NOT NULL,
    password_hash TEXT NOT NULL,
    hash_algo TEXT NOT NULL,
    created_at_unix_ms INTEGER NOT NULL,
    updated_at_unix_ms INTEGER NOT NULL
);

CREATE TABLE trusted_tokens (
    token_id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts(account_id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    name_key TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    token_masked TEXT NOT NULL,
    generated INTEGER NOT NULL DEFAULT 1 CHECK (generated IN (0, 1)),
    created_at_unix_ms INTEGER NOT NULL,
    updated_at_unix_ms INTEGER NOT NULL,
    UNIQUE(account_id, name_key)
);

INSERT INTO trusted_tokens (
    token_id, account_id, name, name_key, token_hash, token_masked,
    generated, created_at_unix_ms, updated_at_unix_ms
)
SELECT
    credential_id, account_id, name, name_key, secret_hash, secret_masked,
    generated, created_at_unix_ms, updated_at_unix_ms
FROM access_credentials
WHERE kind = 'mcp_token';

CREATE INDEX idx_trusted_tokens_account_created
    ON trusted_tokens(account_id, created_at_unix_ms);

CREATE TABLE api_keys (
    api_key_id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts(account_id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    name_key TEXT NOT NULL,
    key_hash TEXT NOT NULL UNIQUE,
    key_masked TEXT NOT NULL,
    created_at_unix_ms INTEGER NOT NULL,
    updated_at_unix_ms INTEGER NOT NULL,
    UNIQUE(account_id, name_key)
);

INSERT INTO api_keys (
    api_key_id, account_id, name, name_key, key_hash, key_masked,
    created_at_unix_ms, updated_at_unix_ms
)
SELECT
    credential_id, account_id, name, name_key, secret_hash, secret_masked,
    created_at_unix_ms, updated_at_unix_ms
FROM access_credentials
WHERE kind = 'api_key';

CREATE INDEX idx_api_keys_account_created
    ON api_keys(account_id, created_at_unix_ms);

DROP TABLE IF EXISTS access_credentials;

INSERT OR REPLACE INTO worker_labels (node_id, label_key, label_value)
SELECT node_id, 'obx.owner_id', owner_id
FROM worker_nodes
WHERE owner_id IS NOT NULL AND owner_id <> '';

INSERT OR REPLACE INTO worker_labels (node_id, label_key, label_value)
SELECT node_id, 'obx.worker_type', worker_type
FROM worker_nodes
WHERE worker_type <> '';

CREATE TABLE worker_nodes_old (
    node_id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL DEFAULT '',
    provisioned INTEGER NOT NULL DEFAULT 0 CHECK (provisioned IN (0, 1)),
    node_name TEXT NOT NULL DEFAULT '',
    executor_kind TEXT NOT NULL DEFAULT '',
    version TEXT NOT NULL DEFAULT '',
    registered_at_unix_ms INTEGER NOT NULL,
    last_seen_at_unix_ms INTEGER NOT NULL
);

INSERT INTO worker_nodes_old (
    node_id, session_id, provisioned, node_name, executor_kind,
    version, registered_at_unix_ms, last_seen_at_unix_ms
)
SELECT
    node_id, session_id, provisioned, node_name, executor_kind,
    version, registered_at_unix_ms, last_seen_at_unix_ms
FROM worker_nodes;

DROP TABLE worker_nodes;
ALTER TABLE worker_nodes_old RENAME TO worker_nodes;

CREATE INDEX idx_worker_nodes_last_seen
    ON worker_nodes(last_seen_at_unix_ms);
CREATE INDEX idx_worker_nodes_status_probe
    ON worker_nodes(session_id, last_seen_at_unix_ms);

DROP INDEX IF EXISTS idx_worker_caps_lookup;
CREATE INDEX idx_worker_caps_lookup
    ON worker_capabilities(capability_name, node_id);

CREATE TABLE terminal_session_routes_old (
    scoped_session_id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL,
    lease_expires_unix_ms INTEGER NOT NULL CHECK (lease_expires_unix_ms > 0),
    last_used_unix_ms INTEGER NOT NULL,
    created_at_unix_ms INTEGER NOT NULL,
    updated_at_unix_ms INTEGER NOT NULL
);

INSERT INTO terminal_session_routes_old (
    scoped_session_id, node_id, lease_expires_unix_ms,
    last_used_unix_ms, created_at_unix_ms, updated_at_unix_ms
)
SELECT
    'obx:' || owner_id || ':' || session_id,
    node_id,
    lease_expires_unix_ms,
    last_used_unix_ms,
    created_at_unix_ms,
    updated_at_unix_ms
FROM terminal_session_routes;

CREATE TABLE proxy_routes_old (
    route_key TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL REFERENCES accounts(account_id) ON DELETE CASCADE,
    session_id TEXT NOT NULL,
    scoped_session_id TEXT NOT NULL,
    worker_id TEXT NOT NULL,
    port INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    created_at_unix_ms INTEGER NOT NULL,
    expires_at_unix_ms INTEGER NOT NULL CHECK (expires_at_unix_ms > created_at_unix_ms),
    FOREIGN KEY (scoped_session_id, worker_id)
        REFERENCES terminal_session_routes(scoped_session_id, node_id)
        ON DELETE CASCADE
);

INSERT INTO proxy_routes_old (
    route_key, owner_id, session_id, scoped_session_id,
    worker_id, port, created_at_unix_ms, expires_at_unix_ms
)
SELECT
    route_key,
    owner_id,
    session_id,
    'obx:' || owner_id || ':' || session_id,
    node_id,
    port,
    created_at_unix_ms,
    expires_at_unix_ms
FROM proxy_routes;

DROP TABLE proxy_routes;
DROP TABLE terminal_session_routes;

ALTER TABLE terminal_session_routes_old RENAME TO terminal_session_routes;
ALTER TABLE proxy_routes_old RENAME TO proxy_routes;

CREATE INDEX idx_terminal_session_routes_node
    ON terminal_session_routes(node_id);
CREATE INDEX idx_terminal_session_routes_lease
    ON terminal_session_routes(lease_expires_unix_ms);
CREATE UNIQUE INDEX idx_terminal_session_routes_scoped_node
    ON terminal_session_routes(scoped_session_id, node_id);

CREATE INDEX idx_proxy_routes_owner
    ON proxy_routes(owner_id);
CREATE INDEX idx_proxy_routes_owner_session
    ON proxy_routes(owner_id, session_id);
CREATE INDEX idx_proxy_routes_expires
    ON proxy_routes(expires_at_unix_ms);
CREATE INDEX idx_proxy_routes_scoped_session
    ON proxy_routes(scoped_session_id);

CREATE TABLE tasks_old (
    task_id TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL,
    request_id TEXT NOT NULL DEFAULT '',
    capability TEXT NOT NULL,
    input_json TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('queued', 'dispatched', 'running', 'succeeded', 'failed', 'timeout', 'canceled')),
    command_id TEXT NOT NULL DEFAULT '',
    result_json TEXT NOT NULL DEFAULT '',
    error_code TEXT NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    created_at_unix_ms INTEGER NOT NULL,
    updated_at_unix_ms INTEGER NOT NULL,
    deadline_at_unix_ms INTEGER NOT NULL,
    completed_at_unix_ms INTEGER NOT NULL DEFAULT 0,
    expires_at_unix_ms INTEGER NOT NULL DEFAULT 0
);

INSERT INTO tasks_old (
    task_id, owner_id, request_id, capability, input_json, status, command_id,
    result_json, error_code, error_message, created_at_unix_ms, updated_at_unix_ms,
    deadline_at_unix_ms, completed_at_unix_ms, expires_at_unix_ms
)
SELECT
    task_id, owner_id, request_id, capability, input_json, status, command_id,
    result_json, error_code, error_message, created_at_unix_ms, updated_at_unix_ms,
    deadline_at_unix_ms, completed_at_unix_ms, expires_at_unix_ms
FROM tasks;

DROP TABLE tasks;
ALTER TABLE tasks_old RENAME TO tasks;

CREATE INDEX idx_tasks_owner_created
    ON tasks(owner_id, created_at_unix_ms DESC);
CREATE INDEX idx_tasks_expires
    ON tasks(expires_at_unix_ms);
CREATE INDEX idx_tasks_status
    ON tasks(status);
CREATE UNIQUE INDEX idx_tasks_owner_request_unique
    ON tasks(owner_id, request_id)
    WHERE request_id <> '';

CREATE TABLE persistent_volumes_old (
    owner_id TEXT NOT NULL,
    volume_id TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('creating', 'ready', 'deleting')),
    size_bytes INTEGER NOT NULL DEFAULT 0,
    backend TEXT NOT NULL DEFAULT '',
    mount_node TEXT NOT NULL DEFAULT '',
    mount_session TEXT NOT NULL DEFAULT '',
    operation_node TEXT NOT NULL DEFAULT '',
    operation_until_unix_ms INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    created_at_unix_ms INTEGER NOT NULL,
    updated_at_unix_ms INTEGER NOT NULL,
    PRIMARY KEY (owner_id, volume_id)
);

INSERT INTO persistent_volumes_old (
    owner_id, volume_id, status, size_bytes, backend,
    mount_node, mount_session, operation_node, operation_until_unix_ms,
    last_error, created_at_unix_ms, updated_at_unix_ms
)
SELECT
    owner_id,
    volume_id,
    -- Volumes only enter 'deleting' after creation populated backend/size_bytes.
    CASE
        WHEN status = 'recovery_required' AND (backend <> '' OR size_bytes > 0) THEN 'deleting'
        WHEN status = 'recovery_required' THEN 'creating'
        ELSE status
    END,
    size_bytes,
    backend,
    mount_node,
    mount_session,
    operation_node,
    operation_until_unix_ms,
    last_error,
    created_at_unix_ms,
    updated_at_unix_ms
FROM persistent_volumes;

DROP TABLE persistent_volumes;
ALTER TABLE persistent_volumes_old RENAME TO persistent_volumes;

CREATE INDEX idx_persistent_volumes_operations
    ON persistent_volumes(status, operation_until_unix_ms, updated_at_unix_ms);

COMMIT;
PRAGMA foreign_keys = ON;
