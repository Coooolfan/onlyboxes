-- +goose Up
CREATE TABLE persistent_volumes (
    owner_id TEXT NOT NULL,
    volume_id TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('creating', 'ready', 'deleting')),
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

CREATE INDEX idx_persistent_volumes_operations
    ON persistent_volumes(status, operation_until_unix_ms, updated_at_unix_ms);

CREATE TABLE persistent_volume_mount_attempts (
    owner_id TEXT NOT NULL,
    volume_id TEXT NOT NULL,
    command_id TEXT PRIMARY KEY,
    expires_at_unix_ms INTEGER NOT NULL,
    FOREIGN KEY (owner_id, volume_id)
        REFERENCES persistent_volumes(owner_id, volume_id) ON DELETE CASCADE
);

CREATE INDEX idx_persistent_volume_mount_attempts_volume
    ON persistent_volume_mount_attempts(owner_id, volume_id, expires_at_unix_ms);

-- +goose Down
DROP TABLE IF EXISTS persistent_volume_mount_attempts;
DROP TABLE IF EXISTS persistent_volumes;
