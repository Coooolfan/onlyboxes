use std::collections::{HashMap, HashSet};
use std::future::Future;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicU32, Ordering};
use std::sync::{Arc, OnceLock};
use std::time::{Duration, SystemTime};

use base64::Engine;
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use tokio::sync::{watch, Mutex, Notify};
use tokio_util::io::ReaderStream;
use tokio_util::sync::CancellationToken;
use uuid::Uuid;

use crate::boxlite_runtime::{self, BoxliteCommandError, CollectedExecOutput};
use crate::config::Config;
use crate::proto::registryv1::{
    terminal_session_recovery_result, TerminalSessionRecoveryCandidate,
    TerminalSessionRecoveryResult,
};

pub(crate) const TERMINAL_EXEC_JANITOR_INTERVAL: Duration = Duration::from_secs(5);
#[cfg(not(test))]
const TERMINAL_CREATION_SHUTDOWN_TIMEOUT: Duration = Duration::from_secs(5);
#[cfg(test)]
const TERMINAL_CREATION_SHUTDOWN_TIMEOUT: Duration = Duration::from_millis(100);
const TERMINAL_MANAGER_CLOSED_MESSAGE: &str = "terminal session manager is closed";
pub(crate) const TERMINAL_EXEC_NO_SESSION_MESSAGE: &str = "session not found";
pub(crate) const TERMINAL_EXEC_BUSY_MESSAGE: &str = "session is busy";
pub(crate) const TERMINAL_EXEC_CAPACITY_MESSAGE: &str = "terminal session capacity exceeded";
pub(crate) const TERMINAL_EXEC_CODE_SESSION_NOT_FOUND: &str = "session_not_found";
pub(crate) const TERMINAL_EXEC_CODE_SESSION_BUSY: &str = "session_busy";
pub(crate) const TERMINAL_EXEC_CODE_SESSION_CAPACITY_EXCEEDED: &str = "session_capacity_exceeded";
pub(crate) const TERMINAL_EXEC_CODE_INVALID_PAYLOAD: &str = "invalid_payload";
pub(crate) const TERMINAL_RESOURCE_ACTION_VALIDATE: &str = "validate";
pub(crate) const TERMINAL_RESOURCE_ACTION_READ: &str = "read";
pub(crate) const TERMINAL_RESOURCE_ACTION_EXPORT: &str = "export";
pub(crate) const TERMINAL_RESOURCE_CODE_FILE_NOT_FOUND: &str = "file_not_found";
pub(crate) const TERMINAL_RESOURCE_CODE_PATH_IS_DIR: &str = "path_is_directory";
pub(crate) const TERMINAL_RESOURCE_CODE_PATH_NOT_ALLOWED: &str = "path_not_allowed";
pub(crate) const TERMINAL_RESOURCE_CODE_FILE_TOO_LARGE: &str = "file_too_large";

pub(crate) const TERMINAL_RESOURCE_PROBE_SCRIPT: &str = r#"
import argparse
import base64
import json
import mimetypes
import os
import sys

parser = argparse.ArgumentParser()
parser.add_argument("--action", choices=["validate", "read"], default="validate")
parser.add_argument("--file-path", required=True)
parser.add_argument("--max-read-bytes", type=int, required=True)
args = parser.parse_args()

target = args.file_path
if not os.path.exists(target):
    print(json.dumps({"error": "file_not_found", "message": "file not found"}))
    sys.exit(10)
if os.path.isdir(target):
    print(json.dumps({"error": "path_is_directory", "message": "path is directory"}))
    sys.exit(11)

size_bytes = os.path.getsize(target)
mime_type, _ = mimetypes.guess_type(target)
if not mime_type:
    mime_type = "application/octet-stream"

if args.action == "validate":
    print(json.dumps({"mime_type": mime_type, "size_bytes": size_bytes}))
    sys.exit(0)

limit = args.max_read_bytes
if size_bytes > limit:
    print(json.dumps({
        "error": "file_too_large",
        "message": "file exceeds read limit",
        "mime_type": mime_type,
        "size_bytes": size_bytes,
    }))
    sys.exit(12)

with open(target, "rb") as fh:
    content = fh.read(limit + 1)
if len(content) > limit:
    print(json.dumps({
        "error": "file_too_large",
        "message": "file exceeds read limit",
        "mime_type": mime_type,
        "size_bytes": len(content),
    }))
    sys.exit(12)

print(json.dumps({
    "mime_type": mime_type,
    "size_bytes": len(content),
    "blob": base64.b64encode(content).decode("ascii"),
}))
"#;

static TERMINAL_SESSION_MANAGER: OnceLock<Arc<TerminalSessionManager>> = OnceLock::new();

#[derive(Debug, Clone, Default, Deserialize)]
pub(crate) struct TerminalExecRequest {
    #[serde(default)]
    pub volume_key: String,
    #[serde(default)]
    pub volume_backend: String,
    pub command: String,
    #[serde(default)]
    pub session_id: String,
    #[serde(default)]
    pub create_if_missing: bool,
    #[serde(default)]
    pub lease_ttl_sec: Option<i32>,
    #[serde(skip)]
    pub deadline_unix_ms: i64,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub(crate) struct TerminalExecRunResult {
    pub session_id: String,
    pub created: bool,
    pub stdout: String,
    pub stderr: String,
    pub exit_code: i32,
    pub stdout_truncated: bool,
    pub stderr_truncated: bool,
    pub lease_expires_unix_ms: i64,
}

#[derive(Debug, Deserialize)]
pub(crate) struct TerminalLeaseRenewRequest {
    pub session_id: String,
    pub lease_ttl_sec: i32,
}

#[derive(Debug, Deserialize, Serialize)]
pub(crate) struct TerminalLeaseRenewResult {
    pub session_id: String,
    pub lease_expires_unix_ms: i64,
}

#[derive(Debug, Clone, Deserialize)]
#[cfg_attr(test, derive(Default))]
pub(crate) struct TerminalResourceRequest {
    pub session_id: String,
    pub file_path: String,
    #[serde(default)]
    pub action: String,
    #[serde(default)]
    pub signed_url: String,
    #[serde(default)]
    pub headers: HashMap<String, String>,
    #[serde(skip)]
    pub deadline_unix_ms: i64,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[cfg_attr(test, derive(Deserialize))]
pub(crate) struct TerminalResourceRunResult {
    pub session_id: String,
    pub file_path: String,
    pub mime_type: String,
    pub size_bytes: i64,
    #[serde(
        default,
        skip_serializing_if = "Vec::is_empty",
        serialize_with = "serialize_resource_blob"
    )]
    #[cfg_attr(test, serde(deserialize_with = "deserialize_resource_blob"))]
    pub blob: Vec<u8>,
}

#[derive(Debug, Deserialize)]
struct TerminalResourceProbeResult {
    #[serde(default)]
    error: String,
    #[serde(default)]
    message: String,
    #[serde(default)]
    mime_type: String,
    #[serde(default)]
    size_bytes: i64,
    #[serde(default)]
    blob: String,
}

#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
#[error("{message}")]
pub(crate) struct TerminalExecError {
    code: String,
    message: String,
}

impl TerminalExecError {
    pub(crate) fn new(code: impl Into<String>, message: impl Into<String>) -> Self {
        Self {
            code: code.into(),
            message: message.into(),
        }
    }

    fn invalid_payload(message: impl Into<String>) -> Self {
        Self::new(TERMINAL_EXEC_CODE_INVALID_PAYLOAD, message)
    }

    fn session_not_found() -> Self {
        Self::new(
            TERMINAL_EXEC_CODE_SESSION_NOT_FOUND,
            TERMINAL_EXEC_NO_SESSION_MESSAGE,
        )
    }

    fn session_busy(message: impl Into<String>) -> Self {
        Self::new(TERMINAL_EXEC_CODE_SESSION_BUSY, message)
    }

    fn capacity_exceeded() -> Self {
        Self::new(
            TERMINAL_EXEC_CODE_SESSION_CAPACITY_EXCEEDED,
            TERMINAL_EXEC_CAPACITY_MESSAGE,
        )
    }

    pub(crate) fn code(&self) -> &str {
        &self.code
    }
}

#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub(crate) enum TerminalOperationError {
    #[error("command deadline exceeded")]
    DeadlineExceeded,
    #[error(transparent)]
    Terminal(#[from] TerminalExecError),
    #[error("{0}")]
    ExecutionFailed(String),
}

/// Separates a missing session from a guest port outside the proxy allowlist so the
/// sandbox proxy can answer with the right status code instead of a blanket 404.
#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub(crate) enum ProxyTargetError {
    #[error("sandbox session not found")]
    SessionNotFound,
    #[error("{}", port_not_enabled_message(*requested_port, enabled_ports))]
    PortNotEnabled {
        requested_port: u16,
        enabled_ports: Vec<u16>,
    },
}

fn port_not_enabled_message(requested_port: u16, enabled_ports: &[u16]) -> String {
    if enabled_ports.is_empty() {
        return format!(
            "sandbox port {requested_port} is not enabled for proxy access; this sandbox has no proxied ports"
        );
    }
    let ports = enabled_ports
        .iter()
        .map(u16::to_string)
        .collect::<Vec<_>>()
        .join(", ");
    format!("sandbox port {requested_port} is not enabled for proxy access; enabled ports: {ports}")
}

pub(crate) struct CreatedBox {
    pub box_id: String,
    pub volume_lease: String,
}

pub(crate) struct BoxCreateError {
    pub error: TerminalOperationError,
    pub box_id: String,
    pub volume_lease: String,
}

impl From<TerminalOperationError> for BoxCreateError {
    fn from(error: TerminalOperationError) -> Self {
        Self {
            error,
            box_id: String::new(),
            volume_lease: String::new(),
        }
    }
}

pub(crate) trait TerminalBackend: Send + Sync + 'static {
    fn create_session_box(
        &self,
        session_id: &str,
        volume_key: &str,
        shutdown: CancellationToken,
        deadline_unix_ms: i64,
    ) -> impl Future<Output = Result<CreatedBox, BoxCreateError>> + Send;
    fn recover_session_box(
        &self,
        _session_id: &str,
    ) -> impl Future<Output = Result<Option<(String, String, String)>, TerminalOperationError>> + Send
    {
        async { Ok(None) }
    }
    fn release_unused_volumes(
        &self,
        _managed_sessions: &HashSet<String>,
    ) -> impl Future<Output = ()> + Send {
        async {}
    }
    fn cleanup_orphan_session_boxes(
        &self,
        _expected_names: &HashSet<String>,
    ) -> impl Future<Output = usize> + Send {
        async { 0 }
    }
    fn exec_shell_command(
        &self,
        box_id: &str,
        command: &str,
        deadline_unix_ms: i64,
    ) -> impl Future<Output = Result<CollectedExecOutput, BoxliteCommandError>> + Send;
    fn exec_resource_probe(
        &self,
        box_id: &str,
        action: &str,
        file_path: &str,
        max_read_bytes: usize,
        deadline_unix_ms: i64,
    ) -> impl Future<Output = Result<CollectedExecOutput, BoxliteCommandError>> + Send;
    fn copy_out_file(
        &self,
        box_id: &str,
        container_src: &str,
        host_dst: &Path,
        deadline_unix_ms: i64,
    ) -> impl Future<Output = Result<(), BoxliteCommandError>> + Send;
    fn remove_box(&self, box_id: &str) -> impl Future<Output = bool> + Send;
    fn evict_cached_session_box(&self, _box_id: &str) {}
    fn release_volume(&self, _lease_id: &str) -> impl Future<Output = bool> + Send {
        async { true }
    }
    /// Guest ports allowed for direct BoxLite tunnels, used for authorization and diagnostics.
    fn proxy_ports(&self) -> Vec<u16> {
        Vec::new()
    }
}

/// Publishes the outcome of box creation to callers waiting on a session.
#[derive(Clone, Debug, PartialEq, Eq)]
enum SessionReadyState {
    Pending,
    Ready(String),
    Failed(TerminalOperationError),
}

#[derive(Debug)]
struct TerminalSession {
    volume_key: String,
    volume_lease: String,
    box_id: String,
    lease_expires_at: SystemTime,
    /// Commands currently executing against this session. A session is idle,
    /// and therefore reclaimable, only at zero.
    inflight: u32,
    /// Stops the session accepting new commands. The box is removed by whichever
    /// caller drops inflight to zero.
    destroying: bool,
    /// Gates command execution on box creation. boxlite inserts sessions with an
    /// empty box_id before the microVM exists, so concurrent callers must wait
    /// here rather than exec against an empty id.
    ready_tx: watch::Sender<SessionReadyState>,
}

#[derive(Debug)]
struct RetiringVolume {
    box_id: String,
    volume_lease: String,
    cleaning: Arc<AtomicBool>,
}

#[derive(Clone)]
pub(crate) struct TerminalSessionManagerConfig {
    pub lease_min_sec: u32,
    pub lease_max_sec: u32,
    pub lease_default_sec: u32,
    pub output_limit_bytes: usize,
    pub export_max_bytes: usize,
    pub session_max_inflight: u32,
    /// Caps terminal sandbox reservations across all sessions. Zero is unlimited.
    pub max_active_sessions: u32,
}

impl From<&Config> for TerminalSessionManagerConfig {
    fn from(cfg: &Config) -> Self {
        Self {
            lease_min_sec: cfg.terminal_lease_min_sec,
            lease_max_sec: cfg.terminal_lease_max_sec,
            lease_default_sec: cfg.terminal_lease_default_sec,
            output_limit_bytes: cfg.terminal_output_limit_bytes,
            export_max_bytes: cfg.terminal_export_max_bytes,
            session_max_inflight: cfg.terminal_session_max_inflight,
            max_active_sessions: cfg.terminal_max_active_sessions,
        }
    }
}

pub(crate) struct TerminalSessionManager<B: TerminalBackend = BoxliteTerminalBackend> {
    backend: Arc<B>,
    sessions: Mutex<HashMap<String, TerminalSession>>,
    retiring_volumes: Mutex<HashMap<String, RetiringVolume>>,
    recovery_lock: Mutex<()>,
    cfg: TerminalSessionManagerConfig,
    active_session_reservations: AtomicU32,
    pending_creations: AtomicU32,
    cleanup_done: Notify,
    pending_cleanups: AtomicU32,
    creation_done: Notify,
    janitor_done: Notify,
    shutdown: CancellationToken,
    closed: AtomicBool,
}

pub(crate) fn shared_terminal_session_manager(cfg: &Config) -> Arc<TerminalSessionManager> {
    TERMINAL_SESSION_MANAGER
        .get_or_init(|| {
            TerminalSessionManager::new(
                TerminalSessionManagerConfig::from(cfg),
                Arc::new(BoxliteTerminalBackend::new(cfg.clone())),
            )
        })
        .clone()
}

pub(crate) async fn shutdown_shared_terminal_sessions() {
    if let Some(manager) = TERMINAL_SESSION_MANAGER.get() {
        manager.close().await;
    }
}

pub(crate) async fn shared_active_session_count() -> i32 {
    match TERMINAL_SESSION_MANAGER.get() {
        Some(manager) => manager.active_session_count().await,
        None => 0,
    }
}

pub(crate) async fn shared_recover_terminal_sessions(
    cfg: &Config,
    candidates: &[TerminalSessionRecoveryCandidate],
) -> Vec<TerminalSessionRecoveryResult> {
    shared_terminal_session_manager(cfg)
        .recover_sessions(candidates)
        .await
}

enum RetiredSession {
    Ephemeral {
        box_id: String,
    },
    Volume {
        session_id: String,
        cleaning: Arc<AtomicBool>,
    },
}

struct PendingCreationGuard<'a, B: TerminalBackend> {
    manager: &'a TerminalSessionManager<B>,
}

impl<B: TerminalBackend> Drop for PendingCreationGuard<'_, B> {
    fn drop(&mut self) {
        decrement_atomic(
            &self.manager.pending_creations,
            "pending terminal creation counter underflow",
        );
        self.manager.creation_done.notify_one();
    }
}

struct RetiredCleanupGuard<'a, B: TerminalBackend> {
    manager: &'a TerminalSessionManager<B>,
    cleaning: Option<Arc<AtomicBool>>,
}

impl<B: TerminalBackend> Drop for RetiredCleanupGuard<'_, B> {
    fn drop(&mut self) {
        match &self.cleaning {
            Some(cleaning) => cleaning.store(false, Ordering::SeqCst),
            None => self.manager.release_capacity_reservation(),
        }
        self.manager.finish_tracked_cleanup();
    }
}

fn decrement_atomic(counter: &AtomicU32, label: &str) {
    let released = counter.fetch_update(Ordering::SeqCst, Ordering::SeqCst, |c| c.checked_sub(1));
    debug_assert!(released.is_ok(), "{label}");
}

async fn wait_for_zero(counter: &AtomicU32, notify: &Notify) {
    while counter.load(Ordering::SeqCst) != 0 {
        notify.notified().await;
    }
}

impl<B: TerminalBackend> TerminalSessionManager<B> {
    pub(crate) fn new(cfg: TerminalSessionManagerConfig, backend: Arc<B>) -> Arc<Self> {
        let manager = Arc::new(Self {
            backend,
            sessions: Mutex::new(HashMap::new()),
            retiring_volumes: Mutex::new(HashMap::new()),
            recovery_lock: Mutex::new(()),
            cfg,
            active_session_reservations: AtomicU32::new(0),
            pending_creations: AtomicU32::new(0),
            cleanup_done: Notify::new(),
            pending_cleanups: AtomicU32::new(0),
            creation_done: Notify::new(),
            janitor_done: Notify::new(),
            shutdown: CancellationToken::new(),
            closed: AtomicBool::new(false),
        });

        let janitor = manager.clone();
        tokio::spawn(async move {
            janitor.janitor_loop().await;
        });

        manager
    }

    pub(crate) async fn execute(
        &self,
        req: TerminalExecRequest,
    ) -> Result<TerminalExecRunResult, TerminalOperationError> {
        let command = req.command.trim().to_owned();
        if command.is_empty() {
            return Err(TerminalExecError::invalid_payload("command is required").into());
        }

        let lease_duration = self.resolve_lease_duration(req.lease_ttl_sec)?;
        let lease_target = add_duration(SystemTime::now(), lease_duration);
        let session_id = req.session_id.trim().to_owned();

        if !req.volume_key.is_empty() && !crate::volume::is_valid_key(&req.volume_key) {
            return Err(TerminalExecError::invalid_payload("invalid volume_key").into());
        }
        let claimed = self
            .claim_session_for_exec(
                session_id,
                req.create_if_missing,
                lease_target,
                &req.volume_key,
            )
            .await?;

        let box_id = if claimed.created {
            let _creation_guard = PendingCreationGuard { manager: self };
            match self
                .backend
                .create_session_box(
                    &claimed.session_id,
                    &req.volume_key,
                    self.shutdown.clone(),
                    req.deadline_unix_ms,
                )
                .await
            {
                Ok(created) => {
                    if !self
                        .publish_session_outcome(
                            &claimed.session_id,
                            created.box_id.clone(),
                            created.volume_lease.clone(),
                            SessionReadyState::Ready(created.box_id.clone()),
                        )
                        .await
                    {
                        // close() may have retired a creation that ignored the
                        // shutdown token. Clean up if it returns later.
                        self.cleanup_untracked_creation(&created.box_id, &created.volume_lease)
                            .await;
                        return Err(TerminalOperationError::ExecutionFailed(
                            TERMINAL_MANAGER_CLOSED_MESSAGE.to_owned(),
                        ));
                    }
                    created.box_id
                }
                Err(failure) => {
                    if !self
                        .publish_session_outcome(
                            &claimed.session_id,
                            failure.box_id.clone(),
                            failure.volume_lease.clone(),
                            SessionReadyState::Failed(failure.error.clone()),
                        )
                        .await
                    {
                        self.cleanup_untracked_creation(&failure.box_id, &failure.volume_lease)
                            .await;
                    }
                    self.release_and_destroy_session(&claimed.session_id).await;
                    return Err(failure.error);
                }
            }
        } else {
            match self
                .await_session_ready(&claimed, req.deadline_unix_ms)
                .await
            {
                Ok(box_id) => box_id,
                Err(err) => {
                    self.release_session(&claimed.session_id).await;
                    return Err(err);
                }
            }
        };

        let exec_result = self
            .backend
            .exec_shell_command(&box_id, &command, req.deadline_unix_ms)
            .await;

        match exec_result {
            Ok(output) => {
                let (stdout, stdout_limit_truncated) =
                    truncate_by_bytes(&output.stdout, self.cfg.output_limit_bytes);
                let (stderr, stderr_limit_truncated) =
                    truncate_by_bytes(&output.stderr, self.cfg.output_limit_bytes);
                let lease_expires_at = self
                    .release_session(&claimed.session_id)
                    .await
                    .ok_or_else(TerminalExecError::session_not_found)?;

                Ok(TerminalExecRunResult {
                    session_id: claimed.session_id,
                    created: claimed.created,
                    stdout,
                    stderr,
                    exit_code: output.exit_code,
                    stdout_truncated: output.stdout_truncated || stdout_limit_truncated,
                    stderr_truncated: output.stderr_truncated || stderr_limit_truncated,
                    lease_expires_unix_ms: boxlite_runtime::system_time_to_unix_ms(
                        lease_expires_at,
                    ),
                })
            }
            Err(err) => {
                let failure = SessionCommandFailure::from_boxlite(err);
                self.release_session_inner(&claimed.session_id, failure.destroy)
                    .await;
                Err(failure.error)
            }
        }
    }

    pub(crate) async fn renew_lease(
        &self,
        req: TerminalLeaseRenewRequest,
    ) -> Result<TerminalLeaseRenewResult, TerminalOperationError> {
        let session_id = req.session_id.trim().to_owned();
        if session_id.is_empty() {
            return Err(TerminalExecError::invalid_payload("session_id is required").into());
        }
        let lease_duration = self.resolve_lease_duration(Some(req.lease_ttl_sec))?;
        let now = SystemTime::now();
        let lease_target = add_duration(now, lease_duration);
        let mut sessions = self.sessions.lock().await;
        if self.closed.load(Ordering::SeqCst) {
            return Err(TerminalOperationError::ExecutionFailed(
                TERMINAL_MANAGER_CLOSED_MESSAGE.to_owned(),
            ));
        }
        let Some(session) = sessions
            .get_mut(&session_id)
            .filter(|s| !s.destroying && s.lease_expires_at > now)
        else {
            return Err(TerminalExecError::session_not_found().into());
        };
        if session.lease_expires_at < lease_target {
            session.lease_expires_at = lease_target;
        }
        Ok(TerminalLeaseRenewResult {
            session_id,
            lease_expires_unix_ms: boxlite_runtime::system_time_to_unix_ms(
                session.lease_expires_at,
            ),
        })
    }

    pub(crate) async fn resolve_proxy_target(
        &self,
        session_id: &str,
        guest_port: u16,
        now: SystemTime,
    ) -> Result<String, ProxyTargetError> {
        let sessions = self.sessions.lock().await;
        let Some(session) = sessions
            .get(session_id.trim())
            .filter(|s| !s.destroying && !s.box_id.trim().is_empty() && s.lease_expires_at > now)
        else {
            return Err(ProxyTargetError::SessionNotFound);
        };
        let enabled_ports = self.backend.proxy_ports();
        if !enabled_ports.contains(&guest_port) {
            return Err(ProxyTargetError::PortNotEnabled {
                requested_port: guest_port,
                enabled_ports,
            });
        }
        Ok(session.box_id.clone())
    }

    pub(crate) async fn proxy_session_active(&self, session_id: &str, now: SystemTime) -> bool {
        let sessions = self.sessions.lock().await;
        sessions.get(session_id.trim()).is_some_and(|session| {
            !session.destroying
                && !session.box_id.trim().is_empty()
                && session.lease_expires_at > now
        })
    }

    pub(crate) async fn resolve_resource(
        &self,
        req: TerminalResourceRequest,
    ) -> Result<TerminalResourceRunResult, TerminalOperationError> {
        let session_id = req.session_id.trim().to_owned();
        let file_path = req.file_path.trim().to_owned();
        if session_id.is_empty() || file_path.is_empty() {
            return Err(TerminalExecError::invalid_payload(
                "session_id and file_path are required",
            )
            .into());
        }

        let action = normalize_terminal_resource_action(&req.action).ok_or_else(|| {
            TerminalExecError::invalid_payload("action must be validate, read, or export")
        })?;
        let signed_url = req.signed_url.trim().to_owned();
        if action == TERMINAL_RESOURCE_ACTION_EXPORT && signed_url.is_empty() {
            return Err(
                TerminalExecError::invalid_payload("signed_url is required for export").into(),
            );
        }
        if action == TERMINAL_RESOURCE_ACTION_EXPORT
            && is_terminal_resource_export_path_disallowed(&file_path)
        {
            return Err(TerminalExecError::new(
                TERMINAL_RESOURCE_CODE_PATH_NOT_ALLOWED,
                "paths under /tmp are not allowed for export",
            )
            .into());
        }

        let claimed = self.claim_existing_session(&session_id).await?;
        let box_id = match self
            .await_session_ready(&claimed, req.deadline_unix_ms)
            .await
        {
            Ok(box_id) => box_id,
            Err(err) => {
                self.release_session(&session_id).await;
                return Err(err);
            }
        };

        // The slot is released exactly once, here, so the inflight count stays
        // correct no matter which path the resource operation takes.
        match self
            .resolve_resource_in_session(
                &box_id,
                &session_id,
                &file_path,
                action,
                &signed_url,
                &req,
            )
            .await
        {
            Ok(result) => {
                self.release_session(&session_id).await;
                Ok(result)
            }
            Err(failure) => {
                self.release_session_inner(&session_id, failure.destroy)
                    .await;
                Err(failure.error)
            }
        }
    }

    async fn resolve_resource_in_session(
        &self,
        box_id: &str,
        session_id: &str,
        file_path: &str,
        action: &str,
        signed_url: &str,
        req: &TerminalResourceRequest,
    ) -> Result<TerminalResourceRunResult, SessionCommandFailure> {
        let probe_action = if action == TERMINAL_RESOURCE_ACTION_EXPORT {
            TERMINAL_RESOURCE_ACTION_VALIDATE
        } else {
            action
        };

        let output = self
            .backend
            .exec_resource_probe(
                box_id,
                probe_action,
                file_path,
                self.cfg.output_limit_bytes,
                req.deadline_unix_ms,
            )
            .await
            .map_err(SessionCommandFailure::from_boxlite)?;

        let probe = decode_terminal_resource_probe_output(&output.stdout).map_err(|err| {
            SessionCommandFailure::retain(TerminalOperationError::ExecutionFailed(format!(
                "invalid terminalResource result: {err}"
            )))
        })?;
        if !probe.error.trim().is_empty() {
            return Err(SessionCommandFailure::retain(
                TerminalExecError::new(
                    probe.error.trim(),
                    terminal_resource_error_message(&probe.error, &probe.message),
                )
                .into(),
            ));
        }
        if output.exit_code != 0 {
            return Err(SessionCommandFailure::retain(
                TerminalOperationError::ExecutionFailed(format!(
                    "terminalResource probe failed: exit_code={} stderr={}",
                    output.exit_code,
                    output.stderr.trim()
                )),
            ));
        }

        let mime_type = if probe.mime_type.trim().is_empty() {
            "application/octet-stream".to_owned()
        } else {
            probe.mime_type.trim().to_owned()
        };

        let result = TerminalResourceRunResult {
            session_id: session_id.to_owned(),
            file_path: file_path.to_owned(),
            mime_type,
            size_bytes: probe.size_bytes,
            blob: Vec::new(),
        };

        if action == TERMINAL_RESOURCE_ACTION_EXPORT {
            if self.cfg.export_max_bytes > 0 && probe.size_bytes > self.cfg.export_max_bytes as i64
            {
                return Err(SessionCommandFailure::retain(
                    TerminalExecError::new(
                        TERMINAL_RESOURCE_CODE_FILE_TOO_LARGE,
                        "file exceeds export limit",
                    )
                    .into(),
                ));
            }

            let temp_path = build_export_temp_path();
            let _temp_path_guard = TempPathGuard(temp_path.clone());
            self.backend
                .copy_out_file(box_id, &result.file_path, &temp_path, req.deadline_unix_ms)
                .await
                .map_err(SessionCommandFailure::from_boxlite)?;
            put_file_to_signed_url(signed_url, &temp_path, &req.headers)
                .await
                .map_err(|err| {
                    SessionCommandFailure::retain(TerminalOperationError::ExecutionFailed(err))
                })?;
            return Ok(result);
        }

        let blob = if action == TERMINAL_RESOURCE_ACTION_READ {
            let encoded = probe.blob.trim();
            if encoded.is_empty() {
                Vec::new()
            } else {
                base64::engine::general_purpose::STANDARD
                    .decode(encoded)
                    .map_err(|err| {
                        SessionCommandFailure::retain(TerminalOperationError::ExecutionFailed(
                            format!("decode resource blob: {err}"),
                        ))
                    })?
            }
        } else {
            Vec::new()
        };

        Ok(TerminalResourceRunResult { blob, ..result })
    }

    pub(crate) async fn close(&self) {
        if self.closed.swap(true, Ordering::SeqCst) {
            return;
        }

        self.shutdown.cancel();
        self.janitor_done.notified().await;
        drop(self.sessions.lock().await);
        if tokio::time::timeout(
            TERMINAL_CREATION_SHUTDOWN_TIMEOUT,
            wait_for_zero(&self.pending_creations, &self.creation_done),
        )
        .await
        .is_err()
        {
            tracing::warn!(
                pending_creations = self.pending_creations.load(Ordering::SeqCst),
                "timed out waiting for terminal Box creation during shutdown"
            );
        }

        {
            let mut sessions = self.sessions.lock().await;
            for _ in sessions.drain() {
                self.release_capacity_reservation();
            }
        }

        wait_for_zero(&self.pending_cleanups, &self.cleanup_done).await;
        for _ in self.retiring_volumes.lock().await.drain() {
            self.release_capacity_reservation();
        }
    }

    pub(crate) async fn active_session_count(&self) -> i32 {
        self.active_session_reservations
            .load(Ordering::SeqCst)
            .min(i32::MAX as u32) as i32
    }

    pub(crate) async fn recover_sessions(
        &self,
        candidates: &[TerminalSessionRecoveryCandidate],
    ) -> Vec<TerminalSessionRecoveryResult> {
        let _recovery_guard = self.recovery_lock.lock().await;
        let started_at = std::time::Instant::now();
        let now = SystemTime::now();
        let mut results = Vec::with_capacity(candidates.len());
        let mut recovered_names = HashSet::with_capacity(candidates.len());
        let (mut missing, mut invalid) = (0_usize, 0_usize);

        if self.closed.load(Ordering::SeqCst) {
            for candidate in candidates {
                results.push(TerminalSessionRecoveryResult {
                    session_id: candidate.session_id.clone(),
                    status: terminal_session_recovery_result::Status::Invalid as i32,
                });
            }
            return results;
        }

        for candidate in candidates {
            let session_id = candidate.session_id.trim();
            let status = match system_time_from_unix_millis(candidate.lease_expires_unix_ms)
                .filter(|&lease| !session_id.is_empty() && lease > now)
            {
                None => {
                    invalid += 1;
                    terminal_session_recovery_result::Status::Invalid
                }
                Some(lease_expires_at) => {
                    match self.recover_one_session(session_id, lease_expires_at).await {
                        Ok(true) => {
                            recovered_names.insert(terminal_session_resource_name(session_id));
                            terminal_session_recovery_result::Status::Recovered
                        }
                        Ok(false) => {
                            missing += 1;
                            terminal_session_recovery_result::Status::Missing
                        }
                        Err(err) => {
                            invalid += 1;
                            tracing::warn!(
                                session_id_hash = %terminal_session_id_hash(session_id),
                                error = %err,
                                "terminal Box recovery failed"
                            );
                            terminal_session_recovery_result::Status::Invalid
                        }
                    }
                }
            };
            results.push(TerminalSessionRecoveryResult {
                session_id: candidate.session_id.clone(),
                status: status as i32,
            });
        }

        if self.closed.load(Ordering::SeqCst) {
            return results;
        }

        let (expected_names, retired_orphans) = {
            let mut sessions = self.sessions.lock().await;
            let mut retiring = self.retiring_volumes.lock().await;

            let orphan_ids: Vec<String> = sessions
                .iter()
                .filter(|(id, session)| {
                    !recovered_names.contains(&terminal_session_resource_name(id))
                        && session.inflight == 0
                        && !session.destroying
                        && !session.box_id.trim().is_empty()
                })
                .map(|(id, _)| id.clone())
                .collect();

            let mut retired_orphans = Vec::new();
            for id in orphan_ids {
                if let Some(session) = sessions.remove(&id) {
                    self.backend.evict_cached_session_box(&session.box_id);
                    if !session.volume_key.is_empty() {
                        retired_orphans.push(self.retire_session_locked(
                            &mut retiring,
                            id,
                            session,
                        ));
                    } else {
                        self.release_capacity_reservation();
                    }
                }
            }

            let mut expected_names = recovered_names.clone();
            for id in sessions.keys() {
                expected_names.insert(terminal_session_resource_name(id));
            }
            for id in retiring.keys() {
                expected_names.insert(terminal_session_resource_name(id));
            }
            (expected_names, retired_orphans)
        };

        let orphan_cleaned = self
            .backend
            .cleanup_orphan_session_boxes(&expected_names)
            .await;
        for retired in retired_orphans {
            self.cleanup_retired_session(retired).await;
        }
        tracing::info!(
            executor_kind = crate::config::EXECUTOR_KIND,
            discovered = recovered_names.len() + orphan_cleaned,
            candidate = candidates.len(),
            recovered = recovered_names.len(),
            missing,
            invalid,
            orphan_cleaned,
            duration_ms = started_at.elapsed().as_millis(),
            recovery_failures = invalid,
            "terminal session recovery completed"
        );
        results
    }

    async fn recover_one_session(
        &self,
        session_id: &str,
        lease_expires_at: SystemTime,
    ) -> Result<bool, TerminalOperationError> {
        {
            let sessions = self.sessions.lock().await;
            if self.closed.load(Ordering::SeqCst) {
                return Err(TerminalOperationError::ExecutionFailed(
                    TERMINAL_MANAGER_CLOSED_MESSAGE.to_owned(),
                ));
            }
            if let Some(session) = sessions.get(session_id) {
                if session.destroying || session.box_id.trim().is_empty() {
                    return Err(TerminalOperationError::ExecutionFailed(
                        "terminal session is not recoverable".to_owned(),
                    ));
                }
            } else if self.retiring_volumes.lock().await.contains_key(session_id) {
                return Err(TerminalOperationError::ExecutionFailed(
                    "terminal session is not recoverable".to_owned(),
                ));
            }
        }

        let Some((box_id, volume_key, volume_lease)) =
            self.backend.recover_session_box(session_id).await?
        else {
            let retired = {
                let mut sessions = self.sessions.lock().await;
                if self.closed.load(Ordering::SeqCst) {
                    return Err(TerminalOperationError::ExecutionFailed(
                        TERMINAL_MANAGER_CLOSED_MESSAGE.to_owned(),
                    ));
                }
                if let Some(session) = sessions.get(session_id) {
                    if session.inflight > 0
                        || session.destroying
                        || session.box_id.trim().is_empty()
                    {
                        return Err(TerminalOperationError::ExecutionFailed(
                            "terminal session is not recoverable".to_owned(),
                        ));
                    }
                    let session = sessions.remove(session_id).expect("checked present");
                    self.backend.evict_cached_session_box(&session.box_id);
                    if !session.volume_key.is_empty() {
                        let mut retiring = self.retiring_volumes.lock().await;
                        Some(self.retire_session_locked(
                            &mut retiring,
                            session_id.to_owned(),
                            session,
                        ))
                    } else {
                        self.release_capacity_reservation();
                        None
                    }
                } else if self.retiring_volumes.lock().await.contains_key(session_id) {
                    return Err(TerminalOperationError::ExecutionFailed(
                        "terminal session is not recoverable".to_owned(),
                    ));
                } else {
                    None
                }
            };
            if let Some(retired) = retired {
                self.cleanup_retired_session(retired).await;
            }
            return Ok(false);
        };

        let mut sessions = self.sessions.lock().await;
        if self.closed.load(Ordering::SeqCst) {
            return Err(TerminalOperationError::ExecutionFailed(
                TERMINAL_MANAGER_CLOSED_MESSAGE.to_owned(),
            ));
        }
        if let Some(session) = sessions.get_mut(session_id) {
            if session.destroying
                || session.box_id.trim().is_empty()
                || session.box_id != box_id
                || session.volume_key != volume_key
                || session.volume_lease != volume_lease
            {
                return Err(TerminalOperationError::ExecutionFailed(
                    "recovered Box or volume changed".into(),
                ));
            }
            session.lease_expires_at = lease_expires_at;
            return Ok(true);
        }
        if self.retiring_volumes.lock().await.contains_key(session_id) {
            return Err(TerminalOperationError::ExecutionFailed(
                "terminal session is not recoverable".to_owned(),
            ));
        }

        let (ready_tx, _) = watch::channel(SessionReadyState::Ready(box_id.clone()));
        sessions.insert(
            session_id.to_owned(),
            TerminalSession {
                box_id,
                volume_key,
                volume_lease,
                lease_expires_at,
                inflight: 0,
                destroying: false,
                ready_tx,
            },
        );
        self.active_session_reservations
            .fetch_add(1, Ordering::SeqCst);
        Ok(true)
    }

    fn retire_session_locked(
        &self,
        retiring_volumes: &mut HashMap<String, RetiringVolume>,
        session_id: String,
        session: TerminalSession,
    ) -> RetiredSession {
        self.pending_cleanups.fetch_add(1, Ordering::SeqCst);
        if session.volume_key.is_empty()
            || (session.box_id.trim().is_empty() && session.volume_lease.trim().is_empty())
        {
            return RetiredSession::Ephemeral {
                box_id: session.box_id,
            };
        }
        let cleaning = Arc::new(AtomicBool::new(true));
        retiring_volumes.insert(
            session_id.clone(),
            RetiringVolume {
                box_id: session.box_id,
                volume_lease: session.volume_lease,
                cleaning: cleaning.clone(),
            },
        );
        RetiredSession::Volume {
            session_id,
            cleaning,
        }
    }

    pub(crate) async fn cleanup_expired_sessions(&self) {
        let now = SystemTime::now();
        let expired = {
            let mut sessions = self.sessions.lock().await;
            let expired_ids = sessions
                .iter()
                .filter(|(_, session)| {
                    session.inflight == 0 && !session.destroying && session.lease_expires_at <= now
                })
                .map(|(session_id, _)| session_id.clone())
                .collect::<Vec<_>>();

            let mut retiring = self.retiring_volumes.lock().await;
            expired_ids
                .into_iter()
                .filter_map(|session_id| {
                    let session = sessions.remove(&session_id)?;
                    Some(self.retire_session_locked(&mut retiring, session_id, session))
                })
                .collect::<Vec<_>>()
        };

        for session in expired {
            self.cleanup_retired_session(session).await;
        }
    }

    fn release_capacity_reservation(&self) {
        decrement_atomic(
            &self.active_session_reservations,
            "terminal capacity reservation underflow",
        );
    }

    fn finish_tracked_cleanup(&self) {
        decrement_atomic(
            &self.pending_cleanups,
            "pending terminal cleanup counter underflow",
        );
        self.cleanup_done.notify_one();
    }

    async fn cleanup_retired_session(&self, session: RetiredSession) {
        match session {
            RetiredSession::Ephemeral { box_id } => {
                // Drop releases local capacity even if this async cleanup is cancelled.
                // The backend attempt is no longer in progress once the future is dropped.
                let _cleanup_guard = RetiredCleanupGuard {
                    manager: self,
                    cleaning: None,
                };
                if !box_id.trim().is_empty() {
                    let _ = self.backend.remove_box(&box_id).await;
                }
            }
            RetiredSession::Volume {
                session_id,
                cleaning,
            } => {
                self.cleanup_retiring_volume(&session_id, cleaning).await;
            }
        }
    }

    async fn cleanup_retiring_volume(&self, session_id: &str, cleaning: Arc<AtomicBool>) {
        let _guard = RetiredCleanupGuard {
            manager: self,
            cleaning: Some(cleaning),
        };
        let (box_id, volume_lease) = {
            let retiring = self.retiring_volumes.lock().await;
            let Some(entry) = retiring.get(session_id) else {
                return;
            };
            (entry.box_id.clone(), entry.volume_lease.clone())
        };
        if !box_id.trim().is_empty() {
            if !self.backend.remove_box(&box_id).await {
                return;
            }
            if let Some(entry) = self.retiring_volumes.lock().await.get_mut(session_id) {
                entry.box_id.clear();
            }
        }
        if !volume_lease.trim().is_empty() && !self.backend.release_volume(&volume_lease).await {
            return;
        }
        if self
            .retiring_volumes
            .lock()
            .await
            .remove(session_id)
            .is_some()
        {
            self.release_capacity_reservation();
        }
    }

    pub(crate) async fn retry_retiring_volumes(&self) {
        let pending = {
            let retiring = self.retiring_volumes.lock().await;
            let mut tasks = Vec::new();
            for (session_id, entry) in retiring.iter() {
                if !entry.cleaning.swap(true, Ordering::SeqCst) {
                    self.pending_cleanups.fetch_add(1, Ordering::SeqCst);
                    tasks.push((session_id.clone(), entry.cleaning.clone()));
                }
            }
            tasks
        };
        for (session_id, cleaning) in pending {
            self.cleanup_retiring_volume(&session_id, cleaning).await;
        }
    }

    async fn managed_volume_session_names(&self) -> HashSet<String> {
        let sessions = self.sessions.lock().await;
        let retiring = self.retiring_volumes.lock().await;
        let mut names = HashSet::with_capacity(sessions.len() + retiring.len());
        for (session_id, session) in sessions.iter() {
            if !session.volume_key.is_empty() {
                names.insert(terminal_session_resource_name(session_id));
            }
        }
        for session_id in retiring.keys() {
            names.insert(terminal_session_resource_name(session_id));
        }
        names
    }

    async fn janitor_loop(self: Arc<Self>) {
        loop {
            tokio::select! {
                _ = self.shutdown.cancelled() => break,
                _ = tokio::time::sleep(TERMINAL_EXEC_JANITOR_INTERVAL) => {
                    self.cleanup_expired_sessions().await;
                    self.retry_retiring_volumes().await;
                    let managed = self.managed_volume_session_names().await;
                    self.backend.release_unused_volumes(&managed).await;
                }
            }
        }
        self.janitor_done.notify_one();
    }

    fn resolve_lease_duration(
        &self,
        lease_ttl_sec: Option<i32>,
    ) -> Result<Duration, TerminalOperationError> {
        let lease_sec = lease_ttl_sec.unwrap_or(self.cfg.lease_default_sec as i32);
        if lease_sec < self.cfg.lease_min_sec as i32 || lease_sec > self.cfg.lease_max_sec as i32 {
            return Err(TerminalExecError::invalid_payload(format!(
                "lease_ttl_sec must be between {} and {}",
                self.cfg.lease_min_sec, self.cfg.lease_max_sec
            ))
            .into());
        }
        Ok(Duration::from_secs(lease_sec as u64))
    }

    fn claim_active_session_locked(
        &self,
        session_id: &str,
        session: &mut TerminalSession,
        lease_target: Option<SystemTime>,
        volume_key: &str,
    ) -> Result<ClaimedSession, TerminalOperationError> {
        if !volume_key.is_empty() && session.volume_key != volume_key {
            return Err(TerminalExecError::invalid_payload("session volume mismatch").into());
        }
        if session.inflight >= self.cfg.session_max_inflight {
            return Err(TerminalExecError::session_busy(TERMINAL_EXEC_BUSY_MESSAGE).into());
        }
        session.inflight += 1;
        if let Some(target) = lease_target {
            if session.lease_expires_at < target {
                session.lease_expires_at = target;
            }
        }
        Ok(ClaimedSession {
            session_id: session_id.to_owned(),
            ready_rx: session.ready_tx.subscribe(),
            created: false,
        })
    }

    /// Reserves one inflight slot, creating the session when needed. An empty
    /// session_id always allocates a new session.
    async fn claim_session_for_exec(
        &self,
        session_id: String,
        create_if_missing: bool,
        lease_target: SystemTime,
        volume_key: &str,
    ) -> Result<ClaimedSession, TerminalOperationError> {
        let mut sessions = self.sessions.lock().await;
        if self.closed.load(Ordering::SeqCst) {
            return Err(TerminalOperationError::ExecutionFailed(
                TERMINAL_MANAGER_CLOSED_MESSAGE.to_owned(),
            ));
        }
        if session_id.is_empty() {
            return self.insert_pending_session(
                &mut sessions,
                Uuid::new_v4().to_string(),
                lease_target,
                volume_key,
            );
        }

        match sessions.get_mut(&session_id) {
            Some(session) if !session.destroying => self.claim_active_session_locked(
                &session_id,
                session,
                Some(lease_target),
                volume_key,
            ),
            // A session pending destruction still owns its id, so it is reported
            // as missing rather than being silently replaced.
            Some(_) => Err(TerminalExecError::session_not_found().into()),
            None => {
                if self.retiring_volumes.lock().await.contains_key(&session_id) {
                    return Err(TerminalExecError::session_busy("volume release pending").into());
                }
                if !create_if_missing {
                    return Err(TerminalExecError::session_not_found().into());
                }
                self.insert_pending_session(&mut sessions, session_id, lease_target, volume_key)
            }
        }
    }

    fn insert_pending_session(
        &self,
        sessions: &mut HashMap<String, TerminalSession>,
        session_id: String,
        lease_target: SystemTime,
        volume_key: &str,
    ) -> Result<ClaimedSession, TerminalOperationError> {
        if self.cfg.max_active_sessions > 0
            && self.active_session_reservations.load(Ordering::SeqCst)
                >= self.cfg.max_active_sessions
        {
            return Err(TerminalExecError::capacity_exceeded().into());
        }

        let (ready_tx, ready_rx) = watch::channel(SessionReadyState::Pending);
        sessions.insert(
            session_id.clone(),
            TerminalSession {
                volume_key: volume_key.to_owned(),
                volume_lease: String::new(),
                box_id: String::new(),
                lease_expires_at: lease_target,
                inflight: 1,
                destroying: false,
                ready_tx,
            },
        );
        self.active_session_reservations
            .fetch_add(1, Ordering::SeqCst);
        self.pending_creations.fetch_add(1, Ordering::SeqCst);
        Ok(ClaimedSession {
            session_id,
            ready_rx,
            created: true,
        })
    }

    async fn claim_existing_session(
        &self,
        session_id: &str,
    ) -> Result<ClaimedSession, TerminalOperationError> {
        let mut sessions = self.sessions.lock().await;
        if self.closed.load(Ordering::SeqCst) {
            return Err(TerminalOperationError::ExecutionFailed(
                TERMINAL_MANAGER_CLOSED_MESSAGE.to_owned(),
            ));
        }
        match sessions.get_mut(session_id) {
            Some(session) if !session.destroying => {
                self.claim_active_session_locked(session_id, session, None, "")
            }
            _ => Err(TerminalExecError::session_not_found().into()),
        }
    }

    async fn publish_session_outcome(
        &self,
        session_id: &str,
        box_id: String,
        volume_lease: String,
        state: SessionReadyState,
    ) -> bool {
        let mut sessions = self.sessions.lock().await;
        let Some(session) = sessions.get_mut(session_id) else {
            return false;
        };
        session.box_id = box_id;
        session.volume_lease = volume_lease;
        let _ = session.ready_tx.send(state);
        true
    }

    async fn cleanup_untracked_creation(&self, box_id: &str, volume_lease: &str) {
        let removed = box_id.is_empty() || self.backend.remove_box(box_id).await;
        if removed && !volume_lease.is_empty() {
            self.backend.release_volume(volume_lease).await;
        }
    }

    /// Blocks until the session's box exists, then yields its id.
    async fn await_session_ready(
        &self,
        claimed: &ClaimedSession,
        deadline_unix_ms: i64,
    ) -> Result<String, TerminalOperationError> {
        let mut ready_rx = claimed.ready_rx.clone();
        let state = boxlite_runtime::run_with_deadline(
            deadline_unix_ms,
            ready_rx.wait_for(|state| !matches!(state, SessionReadyState::Pending)),
        )
        .await
        .map_err(|()| TerminalOperationError::DeadlineExceeded)?
        .map(|state| state.clone());

        match state {
            Ok(SessionReadyState::Ready(box_id)) => Ok(box_id),
            Ok(SessionReadyState::Failed(error)) => Err(error),
            // Pending is excluded by the predicate; a receive error means the
            // session was dropped while we waited.
            Ok(SessionReadyState::Pending) | Err(_) => {
                Err(TerminalExecError::session_not_found().into())
            }
        }
    }

    /// Gives back one inflight slot and reports the current lease. A command
    /// that already produced a result still reports success here, even if the
    /// session is being torn down: the work completed and its output is valid.
    async fn release_session(&self, session_id: &str) -> Option<SystemTime> {
        self.release_session_inner(session_id, false).await
    }

    /// Retires the caller's slot and marks the session for destruction. The box
    /// survives until the last concurrent command drains, so one command's
    /// timeout cannot kill its siblings.
    async fn release_and_destroy_session(&self, session_id: &str) {
        let _ = self.release_session_inner(session_id, true).await;
    }

    async fn release_session_inner(&self, session_id: &str, destroy: bool) -> Option<SystemTime> {
        let (lease, retired) = {
            let mut sessions = self.sessions.lock().await;
            let session = sessions.get_mut(session_id)?;
            if destroy {
                session.destroying = true;
            }
            session.inflight = session.inflight.saturating_sub(1);
            let lease = session.lease_expires_at;
            let retired = if session.destroying && session.inflight == 0 {
                let mut retiring = self.retiring_volumes.lock().await;
                sessions.remove(session_id).map(|session| {
                    self.retire_session_locked(&mut retiring, session_id.to_owned(), session)
                })
            } else {
                None
            };
            (lease, retired)
        };

        if let Some(retired) = retired {
            self.cleanup_retired_session(retired).await;
        }
        Some(lease)
    }

    #[cfg(test)]
    async fn insert_test_session(
        &self,
        session_id: &str,
        box_id: &str,
        lease_expires_at: SystemTime,
        inflight: u32,
    ) {
        let mut sessions = self.sessions.lock().await;
        let (ready_tx, _) = watch::channel(SessionReadyState::Ready(box_id.to_owned()));
        let existed = sessions
            .insert(
                session_id.to_owned(),
                TerminalSession {
                    box_id: box_id.to_owned(),
                    volume_key: String::new(),
                    volume_lease: String::new(),
                    lease_expires_at,
                    inflight,
                    destroying: false,
                    ready_tx,
                },
            )
            .is_some();
        if !existed {
            self.active_session_reservations
                .fetch_add(1, Ordering::SeqCst);
        }
    }

    #[cfg(test)]
    async fn seed_session(&self, session_id: &str, box_id: &str) {
        self.insert_test_session(
            session_id,
            box_id,
            add_duration(SystemTime::now(), Duration::from_secs(60)),
            0,
        )
        .await;
    }

    #[cfg(test)]
    async fn get_test_session(&self, session_id: &str) -> Option<(String, SystemTime, u32)> {
        let sessions = self.sessions.lock().await;
        sessions.get(session_id).map(|session| {
            (
                session.box_id.clone(),
                session.lease_expires_at,
                session.inflight,
            )
        })
    }
}

struct ClaimedSession {
    session_id: String,
    ready_rx: watch::Receiver<SessionReadyState>,
    created: bool,
}

/// A session command failure plus whether it should tear the session down.
struct SessionCommandFailure {
    error: TerminalOperationError,
    destroy: bool,
}

impl SessionCommandFailure {
    /// The session stays usable; only this operation failed.
    fn retain(error: TerminalOperationError) -> Self {
        Self {
            error,
            destroy: false,
        }
    }

    fn from_boxlite(err: BoxliteCommandError) -> Self {
        match err {
            BoxliteCommandError::DeadlineExceeded => Self {
                error: TerminalOperationError::DeadlineExceeded,
                destroy: true,
            },
            BoxliteCommandError::MissingBox => Self {
                error: TerminalExecError::session_not_found().into(),
                destroy: true,
            },
            BoxliteCommandError::ExecutionFailed(message) => Self {
                error: TerminalOperationError::ExecutionFailed(message),
                destroy: false,
            },
        }
    }
}

pub(crate) struct BoxliteTerminalBackend {
    cfg: Config,
}

impl BoxliteTerminalBackend {
    fn new(cfg: Config) -> Self {
        Self { cfg }
    }
}

impl TerminalBackend for BoxliteTerminalBackend {
    async fn create_session_box(
        &self,
        session_id: &str,
        volume_key: &str,
        shutdown: CancellationToken,
        deadline_unix_ms: i64,
    ) -> Result<CreatedBox, BoxCreateError> {
        let name = terminal_session_resource_name(session_id);
        if volume_key.is_empty() {
            let box_id = boxlite_runtime::create_terminal_session_box(
                &self.cfg,
                &name,
                None,
                shutdown,
                deadline_unix_ms,
            )
            .await
            .map_err(|(err, _)| map_boxlite_terminal_error(err))?;
            return Ok(CreatedBox {
                box_id,
                volume_lease: String::new(),
            });
        }

        let (_guard, lease) = boxlite_runtime::await_with_shutdown_and_deadline(
            async {
                let guard = crate::volume::LIFECYCLE.read().await;
                let lease = crate::volume::attach(&self.cfg, &name, volume_key, deadline_unix_ms)
                    .await
                    .map_err(|error| {
                        tracing::warn!(%error, "persistent volume attach failed");
                        TerminalOperationError::from(TerminalExecError::new(
                            "volume_unavailable",
                            "persistent volume could not be acquired",
                        ))
                    })?;
                Ok((guard, lease))
            },
            &shutdown,
            deadline_unix_ms,
            || TerminalOperationError::ExecutionFailed(TERMINAL_MANAGER_CLOSED_MESSAGE.into()),
            || TerminalOperationError::DeadlineExceeded,
        )
        .await?;
        match boxlite_runtime::create_terminal_session_box(
            &self.cfg,
            &lease.box_name(),
            Some(&lease),
            shutdown,
            deadline_unix_ms,
        )
        .await
        {
            Ok(box_id) => Ok(CreatedBox {
                box_id,
                volume_lease: lease.id,
            }),
            Err((err, surviving_box_id)) => Err(BoxCreateError {
                error: map_boxlite_terminal_error(err),
                box_id: surviving_box_id,
                volume_lease: lease.id,
            }),
        }
    }

    async fn recover_session_box(
        &self,
        session_id: &str,
    ) -> Result<Option<(String, String, String)>, TerminalOperationError> {
        boxlite_runtime::recover_terminal_session_box(
            &self.cfg,
            &terminal_session_resource_name(session_id),
        )
        .await
        .map_err(map_boxlite_terminal_error)
    }

    async fn release_unused_volumes(&self, managed_sessions: &HashSet<String>) {
        boxlite_runtime::release_unused_volumes(&self.cfg, managed_sessions).await;
    }

    async fn cleanup_orphan_session_boxes(&self, expected_names: &HashSet<String>) -> usize {
        boxlite_runtime::cleanup_orphan_terminal_session_boxes(&self.cfg, expected_names).await
    }

    async fn exec_shell_command(
        &self,
        box_id: &str,
        command: &str,
        deadline_unix_ms: i64,
    ) -> Result<CollectedExecOutput, BoxliteCommandError> {
        boxlite_runtime::exec_terminal_shell(&self.cfg, box_id, command, deadline_unix_ms).await
    }

    async fn exec_resource_probe(
        &self,
        box_id: &str,
        action: &str,
        file_path: &str,
        max_read_bytes: usize,
        deadline_unix_ms: i64,
    ) -> Result<CollectedExecOutput, BoxliteCommandError> {
        boxlite_runtime::exec_terminal_resource_probe(
            &self.cfg,
            box_id,
            action,
            file_path,
            max_read_bytes,
            deadline_unix_ms,
        )
        .await
    }

    async fn copy_out_file(
        &self,
        box_id: &str,
        container_src: &str,
        host_dst: &Path,
        deadline_unix_ms: i64,
    ) -> Result<(), BoxliteCommandError> {
        boxlite_runtime::copy_out_terminal_file(
            &self.cfg,
            box_id,
            container_src,
            host_dst,
            deadline_unix_ms,
        )
        .await
    }

    async fn remove_box(&self, box_id: &str) -> bool {
        boxlite_runtime::remove_box(&self.cfg, box_id).await
    }

    fn evict_cached_session_box(&self, box_id: &str) {
        boxlite_runtime::evict_terminal_session_box(box_id);
    }

    async fn release_volume(&self, lease_id: &str) -> bool {
        match crate::volume::release(lease_id).await {
            Ok(()) => true,
            Err(error) => {
                tracing::warn!(%error, lease = %lease_id, "volume release pending");
                false
            }
        }
    }

    fn proxy_ports(&self) -> Vec<u16> {
        self.cfg.proxy_sandbox_ports.clone()
    }
}

fn map_boxlite_terminal_error(err: BoxliteCommandError) -> TerminalOperationError {
    match err {
        BoxliteCommandError::DeadlineExceeded => TerminalOperationError::DeadlineExceeded,
        BoxliteCommandError::MissingBox => {
            TerminalOperationError::ExecutionFailed("terminalExec box not found".to_owned())
        }
        BoxliteCommandError::ExecutionFailed(message) => {
            TerminalOperationError::ExecutionFailed(message)
        }
    }
}

fn terminal_session_id_hash(session_id: &str) -> String {
    format!("{:x}", Sha256::digest(session_id.as_bytes()))
}

fn terminal_session_resource_name(session_id: &str) -> String {
    format!(
        "{}{}",
        boxlite_runtime::TERMINAL_SESSION_BOX_PREFIX,
        terminal_session_id_hash(session_id)
    )
}

fn truncate_by_bytes(value: &str, max_bytes: usize) -> (String, bool) {
    if max_bytes == 0 || value.len() <= max_bytes {
        return (value.to_owned(), false);
    }

    let boundary = value.floor_char_boundary(max_bytes);
    (value[..boundary].to_owned(), true)
}

pub(crate) fn normalize_terminal_resource_action(action: &str) -> Option<&'static str> {
    match action.trim().to_ascii_lowercase().as_str() {
        "" | TERMINAL_RESOURCE_ACTION_VALIDATE => Some(TERMINAL_RESOURCE_ACTION_VALIDATE),
        TERMINAL_RESOURCE_ACTION_READ => Some(TERMINAL_RESOURCE_ACTION_READ),
        TERMINAL_RESOURCE_ACTION_EXPORT => Some(TERMINAL_RESOURCE_ACTION_EXPORT),
        _ => None,
    }
}

fn decode_terminal_resource_probe_output(
    stdout: &str,
) -> Result<TerminalResourceProbeResult, String> {
    let trimmed = stdout.trim();
    if trimmed.is_empty() {
        return Err("empty output".to_owned());
    }
    serde_json::from_str(trimmed).map_err(|err| err.to_string())
}

fn terminal_resource_error_message(code: &str, fallback: &str) -> String {
    if !fallback.trim().is_empty() {
        return fallback.trim().to_owned();
    }
    match code.trim() {
        TERMINAL_RESOURCE_CODE_FILE_NOT_FOUND => "file not found".to_owned(),
        TERMINAL_RESOURCE_CODE_PATH_IS_DIR => "path is directory".to_owned(),
        TERMINAL_RESOURCE_CODE_PATH_NOT_ALLOWED => "file path is not allowed".to_owned(),
        TERMINAL_RESOURCE_CODE_FILE_TOO_LARGE => "file exceeds read limit".to_owned(),
        _ => "terminal resource operation failed".to_owned(),
    }
}

fn is_terminal_resource_export_path_disallowed(file_path: &str) -> bool {
    let trimmed = file_path.trim();
    trimmed == "/tmp" || trimmed.starts_with("/tmp/")
}

fn add_duration(time: SystemTime, duration: Duration) -> SystemTime {
    time.checked_add(duration).unwrap_or(time)
}

fn build_export_temp_path() -> PathBuf {
    std::env::temp_dir().join(format!("onlyboxes-export-{}", Uuid::new_v4()))
}

async fn put_file_to_signed_url(
    signed_url: &str,
    file_path: &Path,
    headers: &HashMap<String, String>,
) -> Result<(), String> {
    let file = tokio::fs::File::open(file_path)
        .await
        .map_err(|err| format!("open export file: {err}"))?;
    let file_size = file
        .metadata()
        .await
        .map_err(|err| format!("stat export file: {err}"))?
        .len();
    let payload = reqwest::Body::wrap_stream(ReaderStream::new(file));
    let mut request = reqwest::Client::new()
        .put(signed_url)
        .header(reqwest::header::CONTENT_LENGTH, file_size.to_string());
    for (key, value) in headers {
        let trimmed_key = key.trim();
        if !trimmed_key.is_empty() {
            request = request.header(trimmed_key, value);
        }
    }
    let response = request
        .body(payload)
        .send()
        .await
        .map_err(|err| format!("upload export file: {err}"))?;
    if response.status().is_success() {
        return Ok(());
    }

    let status = response.status();
    let body = response
        .text()
        .await
        .map_err(|err| format!("read export upload error body: {err}"))?;
    let message = if body.trim().is_empty() {
        status
            .canonical_reason()
            .unwrap_or(status.as_str())
            .to_owned()
    } else {
        body.trim().to_owned()
    };
    Err(format!("upload export file failed: {message}"))
}

fn system_time_from_unix_millis(value: i64) -> Option<SystemTime> {
    (value > 0)
        .then(|| SystemTime::UNIX_EPOCH.checked_add(Duration::from_millis(value as u64)))
        .flatten()
}

fn serialize_resource_blob<S>(blob: &[u8], serializer: S) -> Result<S::Ok, S::Error>
where
    S: serde::Serializer,
{
    serializer.serialize_str(&base64::engine::general_purpose::STANDARD.encode(blob))
}

#[cfg(test)]
fn deserialize_resource_blob<'de, D>(deserializer: D) -> Result<Vec<u8>, D::Error>
where
    D: serde::Deserializer<'de>,
{
    let encoded = String::deserialize(deserializer)?;
    if encoded.trim().is_empty() {
        return Ok(Vec::new());
    }
    base64::engine::general_purpose::STANDARD
        .decode(encoded.trim())
        .map_err(serde::de::Error::custom)
}

struct TempPathGuard(PathBuf);

impl Drop for TempPathGuard {
    fn drop(&mut self) {
        let _ = std::fs::remove_file(&self.0);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    use tokio::net::TcpListener;

    impl Default for TerminalSessionManagerConfig {
        fn default() -> Self {
            Self {
                lease_min_sec: 60,
                lease_max_sec: 1800,
                lease_default_sec: 60,
                output_limit_bytes: 1024,
                export_max_bytes: 0,
                session_max_inflight: 1,
                max_active_sessions: 0,
            }
        }
    }

    /// A gate that never loses a wakeup, unlike `Notify::notify_waiters`.
    struct Gate {
        tx: watch::Sender<bool>,
    }

    impl Gate {
        fn new() -> Self {
            Self {
                tx: watch::channel(false).0,
            }
        }

        async fn wait(&self) {
            let mut rx = self.tx.subscribe();
            let _ = rx.wait_for(|open| *open).await;
        }

        fn open(&self) {
            let _ = self.tx.send_replace(true);
        }
    }

    enum CreateBehavior {
        Sequential,
        Fixed(String),
        Volume,
        Deadline,
        FixedResult(Result<String, TerminalOperationError>),
    }

    enum ExecBehavior {
        Stateful,
        Timeout,
        BlockOn(&'static str),
        BlockAll,
        Sibling,
    }

    enum ResourceBehavior {
        Default,
        Empty,
        Timeout,
        BlockAll,
        Domain { stdout: String, exit_code: i32 },
    }

    type RecoveryOutcome = Result<Option<(String, String, String)>, TerminalOperationError>;

    struct MockBackend {
        create_behavior: CreateBehavior,
        exec_behavior: ExecBehavior,
        resource_behavior: ResourceBehavior,
        copy_timeout: bool,
        proxy_ports: Vec<u16>,

        create_blocked: AtomicBool,
        ignore_shutdown: AtomicBool,
        fail_next_create: AtomicBool,
        fail_create_after_attach: AtomicBool,
        remove_blocked: AtomicBool,
        remove_box_ok: AtomicBool,
        release_volume_ok: AtomicBool,
        recovery_blocked: AtomicBool,
        recovery_active: AtomicU32,
        recovery_max_concurrent: AtomicU32,
        cleanup_orphan_calls: AtomicU32,

        create_started: Gate,
        create_gate: Gate,
        remove_started: Gate,
        remove_gate: Gate,
        exec_started: Gate,
        exec_gate: Gate,
        resource_started: Gate,
        resource_gate: Gate,
        recovery_started: Gate,
        recovery_gate: Gate,

        next_box: Mutex<u32>,
        persisted: Mutex<HashMap<String, String>>,
        removed: Mutex<Vec<String>>,
        evicted_boxes: std::sync::Mutex<Vec<String>>,
        released_leases: Mutex<Vec<String>>,
        exec_box_ids: Mutex<Vec<String>>,
        started_execs: Mutex<u32>,
        recovery_boxes: Mutex<HashMap<String, String>>,
        recovery_outcomes: Mutex<HashMap<String, RecoveryOutcome>>,
        expected_names: Mutex<HashSet<String>>,
    }

    impl Default for MockBackend {
        fn default() -> Self {
            Self {
                create_behavior: CreateBehavior::Sequential,
                exec_behavior: ExecBehavior::Stateful,
                resource_behavior: ResourceBehavior::Default,
                copy_timeout: false,
                proxy_ports: vec![8080],
                create_blocked: AtomicBool::new(false),
                ignore_shutdown: AtomicBool::new(false),
                fail_next_create: AtomicBool::new(false),
                fail_create_after_attach: AtomicBool::new(false),
                remove_blocked: AtomicBool::new(false),
                remove_box_ok: AtomicBool::new(true),
                release_volume_ok: AtomicBool::new(true),
                recovery_blocked: AtomicBool::new(false),
                recovery_active: AtomicU32::new(0),
                recovery_max_concurrent: AtomicU32::new(0),
                cleanup_orphan_calls: AtomicU32::new(0),
                create_started: Gate::new(),
                create_gate: Gate::new(),
                remove_started: Gate::new(),
                remove_gate: Gate::new(),
                exec_started: Gate::new(),
                exec_gate: Gate::new(),
                resource_started: Gate::new(),
                resource_gate: Gate::new(),
                recovery_started: Gate::new(),
                recovery_gate: Gate::new(),
                next_box: Mutex::new(0),
                persisted: Mutex::new(HashMap::new()),
                removed: Mutex::new(Vec::new()),
                evicted_boxes: std::sync::Mutex::new(Vec::new()),
                released_leases: Mutex::new(Vec::new()),
                exec_box_ids: Mutex::new(Vec::new()),
                started_execs: Mutex::new(0),
                recovery_boxes: Mutex::new(HashMap::new()),
                recovery_outcomes: Mutex::new(HashMap::new()),
                expected_names: Mutex::new(HashSet::new()),
            }
        }
    }

    impl MockBackend {
        fn new() -> Arc<Self> {
            Arc::new(Self::default())
        }

        fn with(f: impl FnOnce(&mut Self)) -> Arc<Self> {
            let mut backend = Self::default();
            f(&mut backend);
            Arc::new(backend)
        }

        fn recovery(session_id: &str, box_id: &str) -> Arc<Self> {
            Self::with(|b| {
                b.create_behavior = CreateBehavior::FixedResult(Err(
                    TerminalOperationError::ExecutionFailed("unexpected create".to_owned()),
                ));
                b.recovery_boxes =
                    Mutex::new(HashMap::from([(session_id.to_owned(), box_id.to_owned())]));
            })
        }

        async fn started_count(&self) -> u32 {
            *self.started_execs.lock().await
        }
    }

    fn ok_output(stdout: impl Into<String>) -> CollectedExecOutput {
        CollectedExecOutput {
            stdout: stdout.into(),
            stderr: String::new(),
            exit_code: 0,
            stdout_truncated: false,
            stderr_truncated: false,
        }
    }

    impl TerminalBackend for MockBackend {
        async fn create_session_box(
            &self,
            session_id: &str,
            volume_key: &str,
            shutdown: CancellationToken,
            deadline_unix_ms: i64,
        ) -> Result<CreatedBox, BoxCreateError> {
            if self.fail_next_create.swap(false, Ordering::SeqCst) {
                return Err(TerminalOperationError::ExecutionFailed("create failed".into()).into());
            }
            if self.create_blocked.load(Ordering::SeqCst) {
                self.create_started.open();
                if self.ignore_shutdown.load(Ordering::SeqCst) {
                    self.create_gate.wait().await;
                } else {
                    tokio::select! {
                        _ = self.create_gate.wait() => {}
                        _ = shutdown.cancelled() => {
                            return Err(TerminalOperationError::ExecutionFailed(
                                TERMINAL_MANAGER_CLOSED_MESSAGE.to_owned(),
                            ).into());
                        }
                    }
                }
            }
            match &self.create_behavior {
                CreateBehavior::Sequential => {
                    let mut next = self.next_box.lock().await;
                    *next += 1;
                    Ok(CreatedBox {
                        box_id: format!("box-{next}"),
                        volume_lease: String::new(),
                    })
                }
                CreateBehavior::Fixed(id) => Ok(CreatedBox {
                    box_id: id.clone(),
                    volume_lease: String::new(),
                }),
                CreateBehavior::Volume => {
                    if volume_key.is_empty() {
                        return Ok(CreatedBox {
                            box_id: format!("ephemeral-{session_id}"),
                            volume_lease: String::new(),
                        });
                    }
                    let box_id = format!("vol-box-{session_id}");
                    let volume_lease = format!("lease-{session_id}");
                    if self.fail_create_after_attach.load(Ordering::SeqCst) {
                        return Err(BoxCreateError {
                            error: TerminalOperationError::ExecutionFailed("start failed".into()),
                            box_id,
                            volume_lease,
                        });
                    }
                    Ok(CreatedBox {
                        box_id,
                        volume_lease,
                    })
                }
                CreateBehavior::Deadline => {
                    self.create_started.open();
                    let Some(remaining) =
                        boxlite_runtime::remaining_until_deadline(deadline_unix_ms)
                    else {
                        return Err(TerminalOperationError::ExecutionFailed(
                            "test creation deadline is required".into(),
                        )
                        .into());
                    };
                    if remaining.is_zero() {
                        return Err(TerminalOperationError::DeadlineExceeded.into());
                    }
                    tokio::select! {
                        _ = shutdown.cancelled() => Err(TerminalOperationError::ExecutionFailed(
                            TERMINAL_MANAGER_CLOSED_MESSAGE.to_owned(),
                        ).into()),
                        _ = tokio::time::sleep(remaining) => Err(TerminalOperationError::DeadlineExceeded.into()),
                    }
                }
                CreateBehavior::FixedResult(result) => match result {
                    Ok(box_id) => Ok(CreatedBox {
                        box_id: box_id.clone(),
                        volume_lease: String::new(),
                    }),
                    Err(err) => Err(err.clone().into()),
                },
            }
        }

        async fn recover_session_box(
            &self,
            session_id: &str,
        ) -> Result<Option<(String, String, String)>, TerminalOperationError> {
            let active = self.recovery_active.fetch_add(1, Ordering::SeqCst) + 1;
            self.recovery_max_concurrent
                .fetch_max(active, Ordering::SeqCst);
            if self.recovery_blocked.load(Ordering::SeqCst) {
                self.recovery_started.open();
                self.recovery_gate.wait().await;
            }
            let result = if let Some(outcome) =
                self.recovery_outcomes.lock().await.get(session_id).cloned()
            {
                outcome
            } else {
                Ok(self
                    .recovery_boxes
                    .lock()
                    .await
                    .get(session_id)
                    .cloned()
                    .map(|id| (id, String::new(), String::new())))
            };
            self.recovery_active.fetch_sub(1, Ordering::SeqCst);
            result
        }

        async fn cleanup_orphan_session_boxes(&self, expected_names: &HashSet<String>) -> usize {
            self.cleanup_orphan_calls.fetch_add(1, Ordering::SeqCst);
            *self.expected_names.lock().await = expected_names.clone();
            0
        }

        async fn exec_shell_command(
            &self,
            box_id: &str,
            command: &str,
            _deadline_unix_ms: i64,
        ) -> Result<CollectedExecOutput, BoxliteCommandError> {
            self.exec_box_ids.lock().await.push(box_id.to_owned());
            match self.exec_behavior {
                ExecBehavior::Stateful => {
                    let mut persisted = self.persisted.lock().await;
                    match command {
                        "set-persist-value" => {
                            persisted.insert(box_id.to_owned(), "persisted\n".to_owned());
                            Ok(ok_output(""))
                        }
                        "get-persist-value" => Ok(ok_output(
                            persisted.get(box_id).cloned().unwrap_or_default(),
                        )),
                        "big-output" => Ok(CollectedExecOutput {
                            stdout: "1234567890".to_owned(),
                            stderr: "abcdefghij".to_owned(),
                            exit_code: 0,
                            stdout_truncated: false,
                            stderr_truncated: false,
                        }),
                        "pre-truncated" => Ok(CollectedExecOutput {
                            stdout: "short".to_owned(),
                            stderr: "err".to_owned(),
                            exit_code: 0,
                            stdout_truncated: true,
                            stderr_truncated: true,
                        }),
                        other => Ok(ok_output(other)),
                    }
                }
                ExecBehavior::Timeout => Err(BoxliteCommandError::DeadlineExceeded),
                ExecBehavior::BlockOn(trigger) => {
                    if command == trigger {
                        *self.started_execs.lock().await += 1;
                        self.exec_started.open();
                        self.exec_gate.wait().await;
                    }
                    Ok(ok_output(""))
                }
                ExecBehavior::BlockAll => {
                    self.exec_started.open();
                    self.exec_gate.wait().await;
                    Ok(ok_output(""))
                }
                ExecBehavior::Sibling => match command {
                    "sibling" => {
                        self.exec_started.open();
                        self.exec_gate.wait().await;
                        Ok(ok_output("sibling-ok"))
                    }
                    "doomed" => Err(BoxliteCommandError::DeadlineExceeded),
                    _ => Ok(ok_output("")),
                },
            }
        }

        async fn exec_resource_probe(
            &self,
            _box_id: &str,
            action: &str,
            _file_path: &str,
            _max_read_bytes: usize,
            _deadline_unix_ms: i64,
        ) -> Result<CollectedExecOutput, BoxliteCommandError> {
            match &self.resource_behavior {
                ResourceBehavior::Default => {
                    let stdout = match action {
                        TERMINAL_RESOURCE_ACTION_VALIDATE => {
                            r#"{"mime_type":"text/plain","size_bytes":5}"#
                        }
                        TERMINAL_RESOURCE_ACTION_READ => {
                            r#"{"mime_type":"text/plain","size_bytes":5,"blob":"aGVsbG8="}"#
                        }
                        _ => "",
                    };
                    Ok(ok_output(stdout))
                }
                ResourceBehavior::Empty => Ok(ok_output("   ")),
                ResourceBehavior::Timeout => Err(BoxliteCommandError::DeadlineExceeded),
                ResourceBehavior::BlockAll => {
                    self.resource_started.open();
                    self.resource_gate.wait().await;
                    Ok(ok_output(r#"{"mime_type":"text/plain","size_bytes":1}"#))
                }
                ResourceBehavior::Domain { stdout, exit_code } => Ok(CollectedExecOutput {
                    stdout: stdout.clone(),
                    stderr: String::new(),
                    exit_code: *exit_code,
                    stdout_truncated: false,
                    stderr_truncated: false,
                }),
            }
        }

        async fn copy_out_file(
            &self,
            _box_id: &str,
            _container_src: &str,
            host_dst: &Path,
            _deadline_unix_ms: i64,
        ) -> Result<(), BoxliteCommandError> {
            if self.copy_timeout {
                return Err(BoxliteCommandError::DeadlineExceeded);
            }
            std::fs::write(host_dst, b"hello")
                .map_err(|err| BoxliteCommandError::ExecutionFailed(err.to_string()))
        }

        async fn remove_box(&self, box_id: &str) -> bool {
            if self.remove_blocked.load(Ordering::SeqCst) {
                self.remove_started.open();
                self.remove_gate.wait().await;
            }
            self.removed.lock().await.push(box_id.to_owned());
            self.remove_box_ok.load(Ordering::SeqCst)
        }

        fn evict_cached_session_box(&self, box_id: &str) {
            self.evicted_boxes.lock().unwrap().push(box_id.to_owned());
        }

        async fn release_volume(&self, lease_id: &str) -> bool {
            self.released_leases.lock().await.push(lease_id.to_owned());
            self.release_volume_ok.load(Ordering::SeqCst)
        }

        fn proxy_ports(&self) -> Vec<u16> {
            self.proxy_ports.clone()
        }
    }

    #[derive(Debug)]
    struct PutRequestCapture {
        headers: String,
        body: Vec<u8>,
    }

    async fn spawn_put_server(
        status_line: &str,
    ) -> (String, tokio::sync::oneshot::Receiver<PutRequestCapture>) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let address = listener.local_addr().unwrap();
        let (body_tx, body_rx) = tokio::sync::oneshot::channel();
        let status = status_line.to_owned();

        tokio::spawn(async move {
            let (mut stream, _) = listener.accept().await.unwrap();
            let mut header_buf = Vec::new();
            let mut chunk = [0u8; 1024];
            loop {
                let read = stream.read(&mut chunk).await.unwrap();
                if read == 0 {
                    break;
                }
                header_buf.extend_from_slice(&chunk[..read]);
                if header_buf.windows(4).any(|window| window == b"\r\n\r\n") {
                    break;
                }
            }

            let header_end = header_buf
                .windows(4)
                .position(|window| window == b"\r\n\r\n")
                .map(|index| index + 4)
                .unwrap();
            let headers = String::from_utf8_lossy(&header_buf[..header_end]);
            let content_length = headers
                .lines()
                .find_map(|line| {
                    let (name, value) = line.split_once(':')?;
                    name.eq_ignore_ascii_case("content-length")
                        .then(|| value.trim().parse::<usize>().ok())
                        .flatten()
                })
                .unwrap_or(0);

            let mut body = header_buf[header_end..].to_vec();
            while body.len() < content_length {
                let read = stream.read(&mut chunk).await.unwrap();
                if read == 0 {
                    break;
                }
                body.extend_from_slice(&chunk[..read]);
            }
            let _ = body_tx.send(PutRequestCapture {
                headers: headers.into_owned(),
                body,
            });
            let response = format!("{status}\r\nContent-Length: 0\r\nConnection: close\r\n\r\n");
            stream.write_all(response.as_bytes()).await.unwrap();
        });

        (format!("http://{address}/upload"), body_rx)
    }

    fn exec_req(session_id: &str, command: &str, create_if_missing: bool) -> TerminalExecRequest {
        TerminalExecRequest {
            command: command.to_owned(),
            session_id: session_id.to_owned(),
            create_if_missing,
            ..Default::default()
        }
    }

    fn resource_req(session_id: &str, file_path: &str, action: &str) -> TerminalResourceRequest {
        TerminalResourceRequest {
            session_id: session_id.to_owned(),
            file_path: file_path.to_owned(),
            action: action.to_owned(),
            ..Default::default()
        }
    }

    fn assert_terminal_code(err: TerminalOperationError, expected: &str) {
        match err {
            TerminalOperationError::Terminal(err) => assert_eq!(err.code(), expected),
            other => panic!("unexpected error: {other}"),
        }
    }

    fn manager_with_backend(
        backend: Arc<MockBackend>,
        output_limit_bytes: usize,
    ) -> Arc<TerminalSessionManager<MockBackend>> {
        TerminalSessionManager::new(
            TerminalSessionManagerConfig {
                output_limit_bytes,
                ..Default::default()
            },
            backend,
        )
    }

    fn manager_with_limit(
        backend: Arc<MockBackend>,
        session_max_inflight: u32,
    ) -> Arc<TerminalSessionManager<MockBackend>> {
        TerminalSessionManager::new(
            TerminalSessionManagerConfig {
                output_limit_bytes: 1024 * 1024,
                session_max_inflight,
                ..Default::default()
            },
            backend,
        )
    }

    async fn wait_until<F, Fut>(label: &str, mut condition: F)
    where
        F: FnMut() -> Fut,
        Fut: std::future::Future<Output = bool>,
    {
        let deadline = std::time::Instant::now() + Duration::from_secs(3);
        loop {
            if condition().await {
                return;
            }
            assert!(std::time::Instant::now() < deadline, "timed out: {label}");
            tokio::time::sleep(Duration::from_millis(5)).await;
        }
    }

    #[cfg(target_os = "linux")]
    #[tokio::test]
    #[ignore = "requires KVM, privileged NBD mounts and a disposable S3 bucket"]
    async fn persistent_volume_survives_box_replacement() {
        let _ = tracing_subscriber::fmt()
            .with_env_filter(tracing_subscriber::EnvFilter::from_default_env())
            .try_init();
        let cfg = Config::load();
        crate::volume::set_test_config_dir(
            std::env::var("ONLYBOXES_TEST_VOLUME_CONFIG_DIR").unwrap(),
        );
        let request = |session: &str, command: &str, scoped: &str| {
            let mut req = exec_req(session, command, true);
            if !scoped.is_empty() {
                req.volume_key = terminal_session_id_hash(scoped);
            }
            req
        };
        if let Ok(state) = std::env::var("BOXLITE_VOLUME_TEST_STATE") {
            let manager = shared_terminal_session_manager(&cfg);
            let scoped = std::env::var("BOXLITE_VOLUME_TEST_SCOPED_ID").unwrap();
            let first = manager
                .execute(request("", "echo persisted > /workspace/marker", &scoped))
                .await
                .unwrap();
            assert_eq!((first.exit_code, first.stdout.trim()), (0, ""));
            std::fs::write(state, serde_json::to_vec(&first).unwrap()).unwrap();
            manager.close().await;
            return;
        }
        let name = Uuid::new_v4().to_string();
        let scoped = format!("obx:integration:{name}");
        let operation = serde_json::to_vec(&serde_json::json!({
            "operation": "create",
            "key": terminal_session_id_hash(&scoped)
        }))
        .unwrap();
        crate::volume::manage(&operation, boxlite_runtime::now_unix_ms() + 300_000)
            .await
            .unwrap();
        let state = build_export_temp_path();
        let _state_guard = TempPathGuard(state.clone());
        let status = tokio::process::Command::new(std::env::current_exe().unwrap())
            .args([
                "persistent_volume_survives_box_replacement",
                "--ignored",
                "--nocapture",
            ])
            .env("BOXLITE_VOLUME_TEST_STATE", &state)
            .env("BOXLITE_VOLUME_TEST_SCOPED_ID", &scoped)
            .status()
            .await
            .unwrap();
        assert!(status.success());
        let first: TerminalExecRunResult =
            serde_json::from_slice(&std::fs::read(&state).unwrap()).unwrap();
        let manager = shared_terminal_session_manager(&cfg);
        assert_terminal_code(
            manager
                .execute(request("", "true", &scoped))
                .await
                .unwrap_err(),
            "volume_unavailable",
        );
        let candidates = [TerminalSessionRecoveryCandidate {
            session_id: first.session_id.clone(),
            lease_expires_unix_ms: first.lease_expires_unix_ms,
        }];
        let recovered = manager.recover_sessions(&candidates).await;
        assert_eq!(
            recovered[0].status,
            terminal_session_recovery_result::Status::Recovered as i32
        );
        assert_eq!(
            manager
                .execute(request(&first.session_id, "cat /workspace/marker", ""))
                .await
                .unwrap()
                .stdout
                .trim(),
            "persisted"
        );
        assert!(manager
            .execute(request(&first.session_id, "true", "obx:other:test"))
            .await
            .is_err());

        // The fixture uses a 64 MiB block device.
        let full = manager.execute(request(&first.session_id,
            "LC_ALL=C dd if=/dev/zero of=/workspace/fill bs=1M count=65; result=$?; rm -f /workspace/fill; exit $result", "")).await.unwrap();
        assert_ne!(full.exit_code, 0);
        assert!(full.stderr.contains("No space left on device"), "{full:?}");
        manager.release_and_destroy_session(&first.session_id).await;
        assert!(crate::volume::owned(&cfg).await.unwrap().is_empty());
        let next = manager
            .execute(request("", "cat /workspace/marker", &scoped))
            .await
            .unwrap();
        assert_ne!(first.session_id, next.session_id);
        assert_eq!((next.exit_code, next.stdout.trim()), (0, "persisted"));
        manager.release_and_destroy_session(&next.session_id).await;
        assert!(crate::volume::owned(&cfg).await.unwrap().is_empty());
        assert_terminal_code(
            manager
                .execute(request("", "true", &format!("{scoped}-missing")))
                .await
                .unwrap_err(),
            "volume_unavailable",
        );
        manager.close().await;
    }

    #[tokio::test]
    async fn session_reuse_preserves_box_state() {
        let manager = manager_with_backend(MockBackend::new(), 1024 * 1024);

        let first = manager
            .execute(exec_req("", "set-persist-value", false))
            .await
            .unwrap();
        assert!(first.created);
        assert!(!first.session_id.is_empty());

        let second = manager
            .execute(exec_req(&first.session_id, "get-persist-value", false))
            .await
            .unwrap();
        assert!(!second.created);
        assert_eq!(second.stdout, "persisted\n");

        manager.close().await;
    }

    #[tokio::test]
    async fn lease_renewal_is_monotonic() {
        let manager = manager_with_backend(MockBackend::new(), 1024);
        let mut req = exec_req("", "seed", false);
        req.lease_ttl_sec = Some(60);
        let created = manager.execute(req).await.expect("create session");
        let renewed = manager
            .renew_lease(TerminalLeaseRenewRequest {
                session_id: created.session_id.clone(),
                lease_ttl_sec: 120,
            })
            .await
            .expect("renew lease");
        assert!(renewed.lease_expires_unix_ms > created.lease_expires_unix_ms);
        let shorter = manager
            .renew_lease(TerminalLeaseRenewRequest {
                session_id: created.session_id,
                lease_ttl_sec: 60,
            })
            .await
            .expect("renew with shorter lease");
        assert!(shorter.lease_expires_unix_ms >= renewed.lease_expires_unix_ms);
        manager.close().await;
    }

    #[tokio::test]
    async fn proxy_target_requires_live_session_and_enabled_port() {
        let manager = manager_with_backend(MockBackend::new(), 1024 * 1024);
        let created = manager.execute(exec_req("", "true", false)).await.unwrap();

        assert_eq!(
            manager
                .resolve_proxy_target(&created.session_id, 8080, SystemTime::now())
                .await
                .unwrap(),
            "box-1"
        );
        let port_error = manager
            .resolve_proxy_target(&created.session_id, 3000, SystemTime::now())
            .await
            .unwrap_err();
        assert_eq!(
            port_error,
            ProxyTargetError::PortNotEnabled {
                requested_port: 3000,
                enabled_ports: vec![8080],
            }
        );
        assert_eq!(
            port_error.to_string(),
            "sandbox port 3000 is not enabled for proxy access; enabled ports: 8080"
        );
        assert_eq!(
            manager
                .resolve_proxy_target(
                    &created.session_id,
                    8080,
                    SystemTime::now() + Duration::from_secs(3600),
                )
                .await
                .unwrap_err(),
            ProxyTargetError::SessionNotFound
        );
    }

    #[test]
    fn port_not_enabled_message_reports_empty_mapping() {
        assert_eq!(
            port_not_enabled_message(5178, &[]),
            "sandbox port 5178 is not enabled for proxy access; this sandbox has no proxied ports"
        );
        assert_eq!(
            port_not_enabled_message(5178, &[3000, 8080]),
            "sandbox port 5178 is not enabled for proxy access; enabled ports: 3000, 8080"
        );
    }

    #[tokio::test]
    async fn busy_session_returns_session_busy() {
        let backend = MockBackend::with(|b| {
            b.create_behavior = CreateBehavior::Fixed("box-1".into());
            b.exec_behavior = ExecBehavior::BlockOn("block-command");
        });
        let manager = manager_with_backend(backend.clone(), 1024 * 1024);

        let manager_for_task = manager.clone();
        let first = tokio::spawn(async move {
            manager_for_task
                .execute(exec_req("", "block-command", false))
                .await
        });

        backend.exec_started.wait().await;
        let session_id = manager
            .sessions
            .lock()
            .await
            .keys()
            .next()
            .cloned()
            .expect("session created");

        let err = manager
            .execute(exec_req(&session_id, "any-command", false))
            .await
            .unwrap_err();
        assert_terminal_code(err, TERMINAL_EXEC_CODE_SESSION_BUSY);

        backend.exec_gate.open();
        first.await.unwrap().unwrap();
        manager.close().await;
    }

    #[tokio::test]
    async fn timeout_destroys_session() {
        let backend = MockBackend::with(|b| {
            b.create_behavior = CreateBehavior::Fixed("box-timeout".into());
            b.exec_behavior = ExecBehavior::Timeout;
            b.resource_behavior = ResourceBehavior::Timeout;
            b.copy_timeout = true;
        });
        let manager = manager_with_backend(backend.clone(), 1024);

        let mut req = exec_req("timeout-session", "timeout-command", true);
        req.deadline_unix_ms = 1;
        let err = manager.execute(req).await.unwrap_err();
        assert!(matches!(err, TerminalOperationError::DeadlineExceeded));
        assert!(manager.get_test_session("timeout-session").await.is_none());
        assert_eq!(backend.removed.lock().await.as_slice(), &["box-timeout"]);
        assert_eq!(manager.active_session_count().await, 0);

        manager.close().await;
    }

    #[tokio::test]
    async fn lease_not_reduced_and_output_truncated() {
        let manager = manager_with_backend(MockBackend::new(), 4);

        let mut first_req = exec_req("", "big-output", false);
        first_req.lease_ttl_sec = Some(120);
        let first = manager.execute(first_req).await.unwrap();
        assert_eq!(first.stdout, "1234");
        assert_eq!(first.stderr, "abcd");
        assert!(first.stdout_truncated);
        assert!(first.stderr_truncated);

        let mut second_req = exec_req(&first.session_id, "big-output", false);
        second_req.lease_ttl_sec = Some(60);
        let second = manager.execute(second_req).await.unwrap();
        assert!(second.lease_expires_unix_ms >= first.lease_expires_unix_ms);

        manager.close().await;
    }

    #[tokio::test]
    async fn output_truncation_keeps_valid_utf8() {
        let manager = manager_with_backend(MockBackend::new(), 5);

        let result = manager
            .execute(exec_req("", "你好世界", false))
            .await
            .unwrap();

        assert_eq!(result.stdout, "你");
        assert!(result.stdout_truncated);
        assert!(manager.get_test_session(&result.session_id).await.is_some());

        manager.close().await;
    }

    #[tokio::test]
    async fn resolve_resource_validate_and_read() {
        let manager = manager_with_backend(MockBackend::new(), 1024);
        manager.seed_session("sess-1", "box-1").await;

        let validate = manager
            .resolve_resource(resource_req(
                "sess-1",
                "/tmp/hello.txt",
                TERMINAL_RESOURCE_ACTION_VALIDATE,
            ))
            .await
            .unwrap();
        assert_eq!(validate.size_bytes, 5);
        assert_eq!(validate.mime_type, "text/plain");

        let read = manager
            .resolve_resource(resource_req(
                "sess-1",
                "/tmp/hello.txt",
                TERMINAL_RESOURCE_ACTION_READ,
            ))
            .await
            .unwrap();
        assert_eq!(read.blob, b"hello");

        manager.close().await;
    }

    #[tokio::test]
    async fn resolve_resource_export_copies_and_uploads() {
        let manager = manager_with_backend(MockBackend::new(), 1024);
        manager.seed_session("sess-export", "box-export").await;
        let (upload_url, uploaded_request) = spawn_put_server("HTTP/1.1 200 OK").await;

        let result = manager
            .resolve_resource(TerminalResourceRequest {
                session_id: "sess-export".to_owned(),
                file_path: "/root/hello.txt".to_owned(),
                action: TERMINAL_RESOURCE_ACTION_EXPORT.to_owned(),
                signed_url: upload_url,
                headers: HashMap::from([("x-amz-acl".to_owned(), "public-read".to_owned())]),
                ..Default::default()
            })
            .await
            .unwrap();

        assert_eq!(result.mime_type, "text/plain");
        assert_eq!(result.size_bytes, 5);
        assert!(result.blob.is_empty());
        let uploaded_request = uploaded_request.await.unwrap();
        assert!(uploaded_request
            .headers
            .lines()
            .any(|line| line.eq_ignore_ascii_case("content-length: 5")));
        assert!(uploaded_request
            .headers
            .lines()
            .any(|line| line.eq_ignore_ascii_case("x-amz-acl: public-read")));
        assert_eq!(uploaded_request.body, b"hello");

        manager.close().await;
    }

    #[tokio::test]
    async fn resolve_resource_export_requires_signed_url() {
        let manager = manager_with_backend(MockBackend::new(), 1024);
        manager
            .seed_session("sess-export-missing-url", "box-export-missing-url")
            .await;

        let err = manager
            .resolve_resource(resource_req(
                "sess-export-missing-url",
                "/tmp/hello.txt",
                TERMINAL_RESOURCE_ACTION_EXPORT,
            ))
            .await
            .unwrap_err();
        assert_terminal_code(err, TERMINAL_EXEC_CODE_INVALID_PAYLOAD);

        manager.close().await;
    }

    #[tokio::test]
    async fn resolve_resource_export_rejects_tmp_paths_before_session_lookup() {
        let manager = manager_with_backend(MockBackend::new(), 1024);

        let err = manager
            .resolve_resource(TerminalResourceRequest {
                session_id: "missing-session".to_owned(),
                file_path: "/tmp/hello.txt".to_owned(),
                action: TERMINAL_RESOURCE_ACTION_EXPORT.to_owned(),
                signed_url: "https://uploads.example.com/put".to_owned(),
                ..Default::default()
            })
            .await
            .unwrap_err();
        assert_terminal_code(err, TERMINAL_RESOURCE_CODE_PATH_NOT_ALLOWED);

        manager.close().await;
    }

    #[tokio::test]
    async fn resolve_resource_export_rejects_oversized_file() {
        let manager = TerminalSessionManager::new(
            TerminalSessionManagerConfig {
                export_max_bytes: 3,
                ..Default::default()
            },
            MockBackend::new(),
        );
        manager
            .seed_session("sess-export-oversized", "box-export-oversized")
            .await;

        let err = manager
            .resolve_resource(TerminalResourceRequest {
                session_id: "sess-export-oversized".to_owned(),
                file_path: "/root/large.bin".to_owned(),
                action: TERMINAL_RESOURCE_ACTION_EXPORT.to_owned(),
                signed_url: "https://uploads.example.com/put".to_owned(),
                ..Default::default()
            })
            .await
            .unwrap_err();
        assert_terminal_code(err, TERMINAL_RESOURCE_CODE_FILE_TOO_LARGE);

        manager.close().await;
    }

    #[tokio::test]
    async fn resolve_resource_domain_errors_map_to_fixed_codes() {
        let cases = [
            (
                TERMINAL_RESOURCE_CODE_FILE_NOT_FOUND,
                r#"{"error":"file_not_found","message":"file not found"}"#,
                10,
            ),
            (
                TERMINAL_RESOURCE_CODE_PATH_IS_DIR,
                r#"{"error":"path_is_directory","message":"path is directory"}"#,
                11,
            ),
            (
                TERMINAL_RESOURCE_CODE_FILE_TOO_LARGE,
                r#"{"error":"file_too_large","message":"file exceeds read limit"}"#,
                12,
            ),
        ];

        for (code, stdout, exit_code) in cases {
            let backend = MockBackend::with(|b| {
                b.resource_behavior = ResourceBehavior::Domain {
                    stdout: stdout.to_owned(),
                    exit_code,
                };
            });
            let manager = manager_with_backend(backend, 1024);
            manager.seed_session("sess-1", "box-1").await;

            let err = manager
                .resolve_resource(resource_req(
                    "sess-1",
                    "/tmp/hello.txt",
                    TERMINAL_RESOURCE_ACTION_READ,
                ))
                .await
                .unwrap_err();
            assert_terminal_code(err, code);

            manager.close().await;
        }
    }

    #[tokio::test]
    async fn resolve_resource_empty_output_reports_empty_output() {
        let backend = MockBackend::with(|b| b.resource_behavior = ResourceBehavior::Empty);
        let manager = manager_with_backend(backend, 1024);
        manager.seed_session("sess-empty", "box-empty").await;

        let err = manager
            .resolve_resource(resource_req(
                "sess-empty",
                "/tmp/hello.txt",
                TERMINAL_RESOURCE_ACTION_VALIDATE,
            ))
            .await
            .unwrap_err();

        match err {
            TerminalOperationError::ExecutionFailed(message) => {
                assert_eq!(message, "invalid terminalResource result: empty output");
            }
            other => panic!("unexpected error: {other}"),
        }

        manager.close().await;
    }

    #[tokio::test]
    async fn resolve_resource_enforces_session_rules_and_timeout_cleanup() {
        let timeout_backend = MockBackend::with(|b| {
            b.create_behavior = CreateBehavior::Fixed("box-timeout".into());
            b.exec_behavior = ExecBehavior::Timeout;
            b.resource_behavior = ResourceBehavior::Timeout;
            b.copy_timeout = true;
        });
        let manager = TerminalSessionManager::new(
            TerminalSessionManagerConfig {
                max_active_sessions: 2,
                ..Default::default()
            },
            timeout_backend.clone(),
        );

        let missing = manager
            .resolve_resource(resource_req("missing", "/tmp/hello.txt", ""))
            .await
            .unwrap_err();
        assert_terminal_code(missing, TERMINAL_EXEC_CODE_SESSION_NOT_FOUND);

        manager
            .insert_test_session(
                "busy",
                "box-busy",
                add_duration(SystemTime::now(), Duration::from_secs(60)),
                1,
            )
            .await;
        let busy = manager
            .resolve_resource(resource_req("busy", "/tmp/hello.txt", ""))
            .await
            .unwrap_err();
        assert_terminal_code(busy, TERMINAL_EXEC_CODE_SESSION_BUSY);

        manager.seed_session("sess-timeout", "box-timeout").await;
        assert_eq!(manager.active_session_count().await, 2);
        let err = manager
            .resolve_resource(resource_req(
                "sess-timeout",
                "/tmp/hello.txt",
                TERMINAL_RESOURCE_ACTION_READ,
            ))
            .await
            .unwrap_err();
        assert!(matches!(err, TerminalOperationError::DeadlineExceeded));
        assert!(manager.get_test_session("sess-timeout").await.is_none());
        assert_eq!(manager.active_session_count().await, 1);
        assert_eq!(
            timeout_backend.removed.lock().await.as_slice(),
            &["box-timeout"]
        );

        manager.close().await;
    }

    #[tokio::test]
    async fn same_session_exec_and_resource_share_busy_state() {
        let backend = MockBackend::with(|b| {
            b.create_behavior = CreateBehavior::Fixed("box-mixed".into());
            b.exec_behavior = ExecBehavior::BlockAll;
            b.resource_behavior = ResourceBehavior::BlockAll;
        });
        let manager = manager_with_backend(backend.clone(), 1024);

        let manager_for_task = manager.clone();
        let first = tokio::spawn(async move {
            manager_for_task
                .execute(exec_req("sess-shared", "block-command", true))
                .await
        });

        backend.exec_started.wait().await;
        let err = manager
            .resolve_resource(resource_req(
                "sess-shared",
                "/tmp/hello.txt",
                TERMINAL_RESOURCE_ACTION_VALIDATE,
            ))
            .await
            .unwrap_err();
        assert_terminal_code(err, TERMINAL_EXEC_CODE_SESSION_BUSY);

        backend.exec_gate.open();
        first.await.unwrap().unwrap();
        manager.close().await;
    }

    #[tokio::test]
    async fn different_sessions_can_run_concurrently_across_terminal_capabilities() {
        let backend = MockBackend::with(|b| {
            b.create_behavior = CreateBehavior::Fixed("box-mixed".into());
            b.exec_behavior = ExecBehavior::BlockAll;
            b.resource_behavior = ResourceBehavior::BlockAll;
        });
        let manager = manager_with_backend(backend.clone(), 1024);
        manager.seed_session("sess-resource", "box-resource").await;

        let exec_manager = manager.clone();
        let exec_task = tokio::spawn(async move {
            exec_manager
                .execute(exec_req("sess-exec", "block-command", true))
                .await
        });

        let resource_manager = manager.clone();
        let resource_task = tokio::spawn(async move {
            resource_manager
                .resolve_resource(resource_req(
                    "sess-resource",
                    "/tmp/hello.txt",
                    TERMINAL_RESOURCE_ACTION_VALIDATE,
                ))
                .await
        });

        backend.exec_started.wait().await;
        backend.resource_started.wait().await;
        backend.exec_gate.open();
        backend.resource_gate.open();

        let exec_result = exec_task.await.unwrap().unwrap();
        let resource_result = resource_task.await.unwrap().unwrap();
        assert_eq!(exec_result.session_id, "sess-exec");
        assert_eq!(resource_result.session_id, "sess-resource");

        manager.close().await;
    }

    #[tokio::test]
    async fn cleanup_expired_sessions_only_removes_idle_entries() {
        let backend = MockBackend::new();
        let manager = manager_with_backend(backend.clone(), 1024);
        let expired = SystemTime::now() - Duration::from_secs(1);
        manager
            .insert_test_session("expired", "box-expired", expired, 0)
            .await;
        manager
            .insert_test_session("busy", "box-busy", expired, 1)
            .await;
        manager.seed_session("active", "box-active").await;

        manager.cleanup_expired_sessions().await;

        assert!(manager.get_test_session("expired").await.is_none());
        assert!(manager.get_test_session("busy").await.is_some());
        assert!(manager.get_test_session("active").await.is_some());
        assert_eq!(backend.removed.lock().await.as_slice(), &["box-expired"]);

        // Draining the last command makes the expired session reclaimable.
        manager
            .insert_test_session("busy", "box-busy", expired, 0)
            .await;
        manager.cleanup_expired_sessions().await;
        assert!(manager.get_test_session("busy").await.is_none());

        manager.close().await;
    }

    #[tokio::test]
    async fn active_session_capacity_rejects_new_sessions_but_allows_existing() {
        let backend = MockBackend::new();
        let manager = TerminalSessionManager::new(
            TerminalSessionManagerConfig {
                session_max_inflight: 2,
                max_active_sessions: 2,
                ..Default::default()
            },
            backend.clone(),
        );

        for session_id in ["session-a", "session-b"] {
            manager
                .execute(exec_req(session_id, "seed", true))
                .await
                .unwrap();
        }
        assert_eq!(manager.active_session_count().await, 2);

        let err = manager
            .execute(exec_req("session-c", "overflow", true))
            .await
            .unwrap_err();
        assert_terminal_code(err, TERMINAL_EXEC_CODE_SESSION_CAPACITY_EXCEEDED);
        assert_eq!(
            *backend.next_box.lock().await,
            2,
            "capacity rejection reached Box creation"
        );

        let missing = manager
            .execute(exec_req("missing", "missing", false))
            .await
            .unwrap_err();
        assert_terminal_code(missing, TERMINAL_EXEC_CODE_SESSION_NOT_FOUND);

        let reused = manager
            .execute(exec_req("session-a", "reuse", false))
            .await
            .unwrap();
        assert_eq!(reused.stdout, "reuse");

        let resource = manager
            .resolve_resource(resource_req(
                "session-a",
                "/workspace/a.txt",
                TERMINAL_RESOURCE_ACTION_VALIDATE,
            ))
            .await
            .unwrap();
        assert_eq!(resource.size_bytes, 5);
        assert_eq!(manager.active_session_count().await, 2);

        manager.close().await;
    }

    #[tokio::test]
    async fn active_session_capacity_zero_is_unlimited() {
        let backend = MockBackend::new();
        let manager =
            TerminalSessionManager::new(TerminalSessionManagerConfig::default(), backend.clone());

        for session_id in ["one", "two", "three"] {
            manager
                .execute(exec_req(session_id, "seed", true))
                .await
                .unwrap();
        }
        assert_eq!(manager.active_session_count().await, 3);
        assert_eq!(*backend.next_box.lock().await, 3);

        manager.close().await;
        assert_eq!(manager.active_session_count().await, 0);
        assert!(backend.removed.lock().await.is_empty());
    }

    #[tokio::test]
    async fn active_session_capacity_counts_creation_and_releases_after_failure() {
        let backend = MockBackend::with(|b| {
            b.create_behavior = CreateBehavior::Fixed("box-capacity".into());
            b.create_blocked = AtomicBool::new(true);
        });
        let manager = TerminalSessionManager::new(
            TerminalSessionManagerConfig {
                max_active_sessions: 1,
                ..Default::default()
            },
            backend.clone(),
        );

        let manager_for_task = manager.clone();
        let creator = tokio::spawn(async move {
            manager_for_task
                .execute(exec_req("creating", "create", true))
                .await
        });
        backend.create_started.wait().await;
        assert_eq!(manager.active_session_count().await, 1);

        let err = manager
            .execute(exec_req("second", "overflow", true))
            .await
            .unwrap_err();
        assert_terminal_code(err, TERMINAL_EXEC_CODE_SESSION_CAPACITY_EXCEEDED);

        backend.create_blocked.store(false, Ordering::SeqCst);
        backend.create_gate.open();
        creator.await.unwrap().unwrap();
        assert_eq!(manager.active_session_count().await, 1);
        manager.release_and_destroy_session("creating").await;
        assert_eq!(manager.active_session_count().await, 0);

        backend.fail_next_create.store(true, Ordering::SeqCst);
        let failed = manager.execute(exec_req("", "failed", false)).await;
        assert!(failed.is_err());
        assert_eq!(manager.active_session_count().await, 0);

        manager
            .execute(exec_req("replacement", "replacement", true))
            .await
            .unwrap();
        assert_eq!(manager.active_session_count().await, 1);

        manager.close().await;
    }

    #[tokio::test]
    async fn waiter_deadline_does_not_cancel_pending_creation() {
        let backend = MockBackend::with(|b| {
            b.create_behavior = CreateBehavior::Fixed("box-capacity".into());
            b.create_blocked = AtomicBool::new(true);
        });
        let manager = TerminalSessionManager::new(
            TerminalSessionManagerConfig {
                session_max_inflight: 2,
                max_active_sessions: 1,
                ..Default::default()
            },
            backend.clone(),
        );

        let creator_manager = manager.clone();
        let creator = tokio::spawn(async move {
            creator_manager
                .execute(exec_req("waiter-deadline", "creator", true))
                .await
        });
        backend.create_started.wait().await;

        let mut waiter_req = exec_req("waiter-deadline", "waiter", true);
        waiter_req.deadline_unix_ms = boxlite_runtime::now_unix_ms() + 50;
        let waiter_error = manager
            .execute(waiter_req)
            .await
            .expect_err("waiter should exceed its own deadline");
        assert!(matches!(
            waiter_error,
            TerminalOperationError::DeadlineExceeded
        ));
        assert_eq!(manager.active_session_count().await, 1);

        backend.create_blocked.store(false, Ordering::SeqCst);
        backend.create_gate.open();
        creator.await.unwrap().unwrap();
        assert_eq!(manager.active_session_count().await, 1);

        manager.close().await;
    }

    #[tokio::test]
    async fn box_creation_deadline_releases_capacity_and_wakes_waiters() {
        let backend = MockBackend::with(|b| b.create_behavior = CreateBehavior::Deadline);
        let manager = TerminalSessionManager::new(
            TerminalSessionManagerConfig {
                session_max_inflight: 2,
                max_active_sessions: 1,
                ..Default::default()
            },
            backend.clone(),
        );
        let deadline_unix_ms = boxlite_runtime::now_unix_ms() + 500;

        let creator_manager = manager.clone();
        let creator = tokio::spawn(async move {
            let mut req = exec_req("creation-deadline", "creator", true);
            req.deadline_unix_ms = deadline_unix_ms;
            creator_manager.execute(req).await
        });
        backend.create_started.wait().await;

        let waiter_manager = manager.clone();
        let waiter = tokio::spawn(async move {
            let mut req = exec_req("creation-deadline", "waiter", true);
            req.deadline_unix_ms = deadline_unix_ms;
            waiter_manager.execute(req).await
        });
        wait_until("waiter should join the pending creation", || {
            let manager = manager.clone();
            async move {
                manager
                    .sessions
                    .lock()
                    .await
                    .get("creation-deadline")
                    .is_some_and(|session| session.inflight == 2)
            }
        })
        .await;

        for result in [creator, waiter] {
            let error = tokio::time::timeout(Duration::from_secs(2), result)
                .await
                .expect("creation deadline should complete")
                .expect("creation task should join")
                .expect_err("creation should exceed its deadline");
            assert!(matches!(error, TerminalOperationError::DeadlineExceeded));
        }
        assert_eq!(manager.active_session_count().await, 0);
        assert!(manager.sessions.lock().await.is_empty());

        manager.close().await;
    }

    #[tokio::test]
    async fn active_session_capacity_releases_after_async_box_cleanup() {
        let backend =
            MockBackend::with(|b| b.create_behavior = CreateBehavior::Fixed("box-capacity".into()));
        let manager = TerminalSessionManager::new(
            TerminalSessionManagerConfig {
                max_active_sessions: 1,
                ..Default::default()
            },
            backend.clone(),
        );

        manager
            .execute(exec_req("expired", "seed", true))
            .await
            .unwrap();
        manager
            .sessions
            .lock()
            .await
            .get_mut("expired")
            .expect("expired session")
            .lease_expires_at = SystemTime::UNIX_EPOCH;

        backend.remove_blocked.store(true, Ordering::SeqCst);
        let manager_for_cleanup = manager.clone();
        let cleanup = tokio::spawn(async move {
            manager_for_cleanup.cleanup_expired_sessions().await;
        });
        backend.remove_started.wait().await;
        assert_eq!(manager.active_session_count().await, 1);

        let err = manager
            .execute(exec_req("replacement", "overflow", true))
            .await
            .unwrap_err();
        assert_terminal_code(err, TERMINAL_EXEC_CODE_SESSION_CAPACITY_EXCEEDED);

        let manager_for_close = manager.clone();
        let mut close_task = tokio::spawn(async move {
            manager_for_close.close().await;
        });
        assert!(
            tokio::time::timeout(Duration::from_millis(50), &mut close_task)
                .await
                .is_err(),
            "close returned while Box cleanup was still running"
        );

        backend.remove_blocked.store(false, Ordering::SeqCst);
        backend.remove_gate.open();
        cleanup.await.unwrap();
        close_task.await.unwrap();
        assert_eq!(manager.active_session_count().await, 0);
    }

    #[tokio::test]
    async fn cancelled_box_cleanup_releases_active_session_capacity() {
        let backend =
            MockBackend::with(|b| b.create_behavior = CreateBehavior::Fixed("box-capacity".into()));
        let manager = TerminalSessionManager::new(
            TerminalSessionManagerConfig {
                max_active_sessions: 1,
                ..Default::default()
            },
            backend.clone(),
        );

        manager
            .execute(exec_req("cancelled-cleanup", "seed", true))
            .await
            .unwrap();
        manager
            .sessions
            .lock()
            .await
            .get_mut("cancelled-cleanup")
            .expect("session")
            .lease_expires_at = SystemTime::UNIX_EPOCH;

        backend.remove_blocked.store(true, Ordering::SeqCst);
        let manager_for_cleanup = manager.clone();
        let cleanup = tokio::spawn(async move {
            manager_for_cleanup.cleanup_expired_sessions().await;
        });
        backend.remove_started.wait().await;
        assert_eq!(manager.active_session_count().await, 1);

        cleanup.abort();
        assert!(cleanup.await.unwrap_err().is_cancelled());
        assert_eq!(manager.active_session_count().await, 0);
        assert_eq!(manager.pending_cleanups.load(Ordering::SeqCst), 0);

        manager.close().await;
    }

    #[tokio::test]
    async fn close_cancels_pending_box_creation_and_releases_capacity() {
        let backend = MockBackend::with(|b| {
            b.create_behavior = CreateBehavior::Fixed("box-capacity".into());
            b.create_blocked = AtomicBool::new(true);
        });
        let manager = TerminalSessionManager::new(
            TerminalSessionManagerConfig {
                max_active_sessions: 1,
                ..Default::default()
            },
            backend.clone(),
        );

        let manager_for_creator = manager.clone();
        let creator = tokio::spawn(async move {
            manager_for_creator
                .execute(exec_req("creating-on-close", "create", true))
                .await
        });
        backend.create_started.wait().await;

        tokio::time::timeout(Duration::from_secs(1), manager.close())
            .await
            .expect("close should cancel pending creation");
        let result = creator.await.unwrap();
        assert!(
            matches!(result, Err(TerminalOperationError::ExecutionFailed(message)) if message == TERMINAL_MANAGER_CLOSED_MESSAGE)
        );
        assert_eq!(manager.active_session_count().await, 0);
        assert!(backend.removed.lock().await.is_empty());
    }

    #[tokio::test]
    async fn close_is_bounded_when_backend_ignores_shutdown_during_creation() {
        let backend = MockBackend::with(|b| {
            b.create_behavior = CreateBehavior::Fixed("box-capacity".into());
            b.create_blocked = AtomicBool::new(true);
            b.ignore_shutdown = AtomicBool::new(true);
        });
        let manager = TerminalSessionManager::new(
            TerminalSessionManagerConfig {
                max_active_sessions: 1,
                ..Default::default()
            },
            backend.clone(),
        );

        let manager_for_creator = manager.clone();
        let creator = tokio::spawn(async move {
            manager_for_creator
                .execute(exec_req("stuck-creation", "create", true))
                .await
        });
        backend.create_started.wait().await;

        tokio::time::timeout(Duration::from_secs(1), manager.close())
            .await
            .expect("close must remain bounded when backend ignores cancellation");
        assert_eq!(manager.active_session_count().await, 0);
        assert!(manager.sessions.lock().await.is_empty());

        backend.create_gate.open();
        let result = tokio::time::timeout(Duration::from_secs(1), creator)
            .await
            .expect("late creation should finish after gate opens")
            .unwrap();
        assert!(
            matches!(result, Err(TerminalOperationError::ExecutionFailed(message)) if message == TERMINAL_MANAGER_CLOSED_MESSAGE)
        );
        assert_eq!(backend.removed.lock().await.as_slice(), &["box-capacity"]);
        assert_eq!(manager.pending_creations.load(Ordering::SeqCst), 0);
    }

    // ---- per-session concurrency ----

    #[tokio::test]
    async fn concurrent_exec_allowed_up_to_session_limit() {
        let backend = MockBackend::with(|b| {
            b.create_behavior = CreateBehavior::Fixed("box-concurrent".into());
            b.exec_behavior = ExecBehavior::BlockOn("block-command");
        });
        let manager = manager_with_limit(backend.clone(), 2);

        let seed = manager
            .execute(exec_req("", "seed", false))
            .await
            .expect("seed exec");
        let session_id = seed.session_id.clone();

        let mut handles = Vec::new();
        for _ in 0..2 {
            let manager = manager.clone();
            let session_id = session_id.clone();
            handles.push(tokio::spawn(async move {
                manager
                    .execute(exec_req(&session_id, "block-command", false))
                    .await
            }));
        }

        // Both commands must be genuinely inside the backend at the same time.
        wait_until("two concurrent commands in flight", || {
            let backend = backend.clone();
            async move { backend.started_count().await >= 2 }
        })
        .await;

        let err = manager
            .execute(exec_req(&session_id, "overflow", false))
            .await
            .expect_err("third command must exceed the session limit");
        assert_terminal_code(err, TERMINAL_EXEC_CODE_SESSION_BUSY);

        backend.exec_gate.open();
        for handle in handles {
            handle.await.expect("join").expect("concurrent exec");
        }

        manager.close().await;
    }

    #[tokio::test]
    async fn readiness_gate_never_execs_against_empty_box_id() {
        let backend = MockBackend::with(|b| {
            b.create_behavior = CreateBehavior::FixedResult(Ok("box-gated".to_owned()));
            b.create_blocked = AtomicBool::new(true);
            b.ignore_shutdown = AtomicBool::new(true);
        });
        let manager = manager_with_limit(backend.clone(), 2);

        let creator = {
            let manager = manager.clone();
            tokio::spawn(async move {
                manager
                    .execute(exec_req("sess-gate", "creator", true))
                    .await
            })
        };

        // Only race the creator once it is inside box creation.
        backend.create_started.wait().await;

        let waiter = {
            let manager = manager.clone();
            tokio::spawn(
                async move { manager.execute(exec_req("sess-gate", "waiter", true)).await },
            )
        };

        // Give the waiter a chance to run against the not-yet-created box.
        tokio::time::sleep(Duration::from_millis(100)).await;
        assert!(
            backend.exec_box_ids.lock().await.is_empty(),
            "a command ran before the box existed"
        );
        assert_eq!(
            manager.active_session_count().await,
            1,
            "concurrent creation must use one reservation"
        );

        backend.create_gate.open();
        creator.await.expect("join").expect("creator exec");
        waiter.await.expect("join").expect("waiter exec");

        let box_ids = backend.exec_box_ids.lock().await.clone();
        assert_eq!(box_ids, vec!["box-gated", "box-gated"]);

        manager.close().await;
    }

    #[tokio::test]
    async fn create_failure_reaches_all_waiters() {
        let backend = MockBackend::with(|b| {
            b.create_behavior = CreateBehavior::FixedResult(Err(
                TerminalOperationError::ExecutionFailed("create boom".to_owned()),
            ));
            b.create_blocked = AtomicBool::new(true);
            b.ignore_shutdown = AtomicBool::new(true);
        });
        let manager = manager_with_limit(backend.clone(), 3);

        let creator = {
            let manager = manager.clone();
            tokio::spawn(async move {
                manager
                    .execute(exec_req("sess-fail", "creator", true))
                    .await
            })
        };
        backend.create_started.wait().await;

        let waiter = {
            let manager = manager.clone();
            tokio::spawn(
                async move { manager.execute(exec_req("sess-fail", "waiter", true)).await },
            )
        };
        tokio::time::sleep(Duration::from_millis(100)).await;
        backend.create_gate.open();

        for result in [creator.await.expect("join"), waiter.await.expect("join")] {
            let err = result.expect_err("creation failure must propagate");
            assert!(
                matches!(&err, TerminalOperationError::ExecutionFailed(message) if message.contains("create boom")),
                "unexpected error: {err:?}"
            );
        }

        assert!(backend.exec_box_ids.lock().await.is_empty());
        assert!(
            manager.get_test_session("sess-fail").await.is_none(),
            "failed session must be cleaned up"
        );

        manager.close().await;
    }

    #[tokio::test]
    async fn deferred_destroy_keeps_sibling_alive() {
        let backend = MockBackend::with(|b| {
            b.create_behavior = CreateBehavior::Fixed("box-sibling".into());
            b.exec_behavior = ExecBehavior::Sibling;
        });
        let manager = manager_with_limit(backend.clone(), 2);

        let seed = manager
            .execute(exec_req("", "seed", false))
            .await
            .expect("seed exec");
        let session_id = seed.session_id.clone();

        let sibling = {
            let manager = manager.clone();
            let session_id = session_id.clone();
            tokio::spawn(async move {
                manager
                    .execute(exec_req(&session_id, "sibling", false))
                    .await
            })
        };
        backend.exec_started.wait().await;

        // This command times out and asks for the session to be destroyed.
        let err = manager
            .execute(exec_req(&session_id, "doomed", false))
            .await
            .expect_err("doomed command must fail");
        assert!(matches!(err, TerminalOperationError::DeadlineExceeded));

        // The box must survive while the sibling is still running.
        assert!(
            backend.removed.lock().await.is_empty(),
            "box removed while a sibling command was still in flight"
        );
        assert_eq!(
            manager.active_session_count().await,
            1,
            "destroying session must retain its reservation"
        );

        backend.exec_gate.open();
        let result = sibling
            .await
            .expect("join")
            .expect("sibling command must survive the sibling timeout");
        assert_eq!(result.stdout, "sibling-ok");

        assert_eq!(
            backend.removed.lock().await.as_slice(),
            &["box-sibling"],
            "box must be reclaimed once inflight drains"
        );
        assert!(manager.get_test_session(&session_id).await.is_none());
        assert_eq!(manager.active_session_count().await, 0);

        manager.close().await;
    }

    #[tokio::test]
    async fn exec_and_resource_run_concurrently_in_one_session() {
        let backend = MockBackend::with(|b| {
            b.create_behavior = CreateBehavior::Fixed("box-mixed".into());
            b.exec_behavior = ExecBehavior::BlockAll;
        });
        let manager = manager_with_limit(backend.clone(), 2);

        manager.seed_session("sess-mixed", "box-mixed").await;

        let exec_handle = {
            let manager = manager.clone();
            tokio::spawn(async move {
                manager
                    .execute(exec_req("sess-mixed", "block-command", false))
                    .await
            })
        };

        // Wait until terminalExec is actually inside the backend.
        backend.exec_started.wait().await;

        // terminalResource must not be blocked by the in-flight terminalExec.
        let resource = manager
            .resolve_resource(resource_req(
                "sess-mixed",
                "/workspace/a.txt",
                TERMINAL_RESOURCE_ACTION_VALIDATE,
            ))
            .await
            .expect("terminalResource must run alongside terminalExec");
        assert_eq!(resource.session_id, "sess-mixed");

        backend.exec_gate.open();
        exec_handle.await.expect("join").expect("exec");

        manager.close().await;
    }

    #[tokio::test]
    async fn recovery_restores_box_with_exact_lease_and_capacity() {
        let session_id = "owner-a:session-recover";
        let backend = MockBackend::recovery(session_id, "box-recover");
        let manager = manager_with_limit(backend.clone(), 1);
        let lease = SystemTime::now() + Duration::from_secs(600);
        let lease_unix_ms = boxlite_runtime::system_time_to_unix_ms(lease);

        let results = manager
            .recover_sessions(&[TerminalSessionRecoveryCandidate {
                session_id: session_id.to_owned(),
                lease_expires_unix_ms: lease_unix_ms,
            }])
            .await;
        assert_eq!(results.len(), 1);
        assert_eq!(
            results[0].status,
            terminal_session_recovery_result::Status::Recovered as i32
        );
        assert_eq!(manager.active_session_count().await, 1);

        {
            let sessions = manager.sessions.lock().await;
            let recovered = sessions.get(session_id).expect("recovered session");
            assert_eq!(recovered.box_id, "box-recover");
            assert_eq!(recovered.inflight, 0);
            assert_eq!(
                boxlite_runtime::system_time_to_unix_ms(recovered.lease_expires_at),
                lease_unix_ms
            );
        }

        assert_eq!(
            &*backend.expected_names.lock().await,
            &HashSet::from([terminal_session_resource_name(session_id)])
        );

        let reused = manager
            .execute(exec_req(session_id, "printf recovered", false))
            .await
            .expect("execute recovered session");
        assert!(!reused.created);
        assert_eq!(reused.session_id, session_id);

        let repeated = manager
            .recover_sessions(&[TerminalSessionRecoveryCandidate {
                session_id: session_id.to_owned(),
                lease_expires_unix_ms: lease_unix_ms,
            }])
            .await;
        assert_eq!(
            repeated[0].status,
            terminal_session_recovery_result::Status::Recovered as i32
        );
        assert_eq!(manager.active_session_count().await, 1);
        assert_eq!(
            boxlite_runtime::system_time_to_unix_ms(
                manager
                    .sessions
                    .lock()
                    .await
                    .get(session_id)
                    .expect("recovered session")
                    .lease_expires_at
            ),
            lease_unix_ms
        );
        manager.close().await;
    }

    #[tokio::test]
    async fn recovery_reports_missing_and_skips_expired_candidate() {
        let backend = MockBackend::recovery("different-session", "box-other");
        let manager = manager_with_limit(backend.clone(), 1);
        let results = manager
            .recover_sessions(&[
                TerminalSessionRecoveryCandidate {
                    session_id: "session-missing".to_owned(),
                    lease_expires_unix_ms: boxlite_runtime::system_time_to_unix_ms(
                        SystemTime::now() + Duration::from_secs(60),
                    ),
                },
                TerminalSessionRecoveryCandidate {
                    session_id: "session-expired".to_owned(),
                    lease_expires_unix_ms: boxlite_runtime::system_time_to_unix_ms(
                        SystemTime::now() - Duration::from_secs(60),
                    ),
                },
            ])
            .await;
        assert_eq!(
            results[0].status,
            terminal_session_recovery_result::Status::Missing as i32
        );
        assert_eq!(
            results[1].status,
            terminal_session_recovery_result::Status::Invalid as i32
        );
        assert_eq!(manager.active_session_count().await, 0);
        assert!(backend.expected_names.lock().await.is_empty());
        manager.close().await;
    }

    #[tokio::test]
    async fn concurrent_recovery_uses_one_reservation() {
        let session_id = "session-concurrent";
        let backend = MockBackend::recovery(session_id, "box-concurrent");
        let manager = manager_with_limit(backend, 1);
        let candidates = vec![TerminalSessionRecoveryCandidate {
            session_id: session_id.to_owned(),
            lease_expires_unix_ms: boxlite_runtime::system_time_to_unix_ms(
                SystemTime::now() + Duration::from_secs(60),
            ),
        }];
        let (first, second) = tokio::join!(
            manager.recover_sessions(&candidates),
            manager.recover_sessions(&candidates)
        );
        for result in [first, second] {
            assert_eq!(
                result[0].status,
                terminal_session_recovery_result::Status::Recovered as i32
            );
        }
        assert_eq!(manager.active_session_count().await, 1);
        manager.close().await;
    }

    #[test]
    fn recovery_resource_name_is_deterministic_and_does_not_expose_session_id() {
        let session_id = "owner-secret:session-secret";
        let name = terminal_session_resource_name(session_id);
        assert!(name.starts_with(boxlite_runtime::TERMINAL_SESSION_BOX_PREFIX));
        assert_eq!(
            name.len(),
            boxlite_runtime::TERMINAL_SESSION_BOX_PREFIX.len() + 64
        );
        assert!(!name.contains("owner-secret"));
        assert_eq!(name, terminal_session_resource_name(session_id));
    }

    #[tokio::test]
    async fn retiring_volume_retains_capacity_until_box_and_lease_cleanup_succeed() {
        let backend = MockBackend::with(|b| b.create_behavior = CreateBehavior::Volume);
        let manager = TerminalSessionManager::new(
            TerminalSessionManagerConfig {
                max_active_sessions: 1,
                ..Default::default()
            },
            backend.clone(),
        );
        let volume_key = "a".repeat(64);

        let mut create_req = exec_req("vol-1", "echo hi", true);
        create_req.volume_key = volume_key.clone();
        manager
            .execute(create_req)
            .await
            .expect("create volume session");
        assert_eq!(manager.active_session_count().await, 1);

        manager
            .sessions
            .lock()
            .await
            .get_mut("vol-1")
            .expect("session")
            .lease_expires_at = SystemTime::UNIX_EPOCH;
        backend.remove_box_ok.store(false, Ordering::SeqCst);
        backend.release_volume_ok.store(false, Ordering::SeqCst);
        manager.cleanup_expired_sessions().await;

        assert_eq!(manager.active_session_count().await, 1);
        assert!(manager
            .managed_volume_session_names()
            .await
            .contains(&terminal_session_resource_name("vol-1")));

        let mut retry_req = exec_req("vol-1", "echo retry", true);
        retry_req.volume_key = volume_key;
        let busy_err = manager
            .execute(retry_req)
            .await
            .expect_err("retiring session must report busy");
        assert_terminal_code(busy_err, TERMINAL_EXEC_CODE_SESSION_BUSY);

        let cap_err = manager
            .execute(exec_req("other-session", "echo hi", true))
            .await
            .expect_err("retiring volume must hold capacity slot");
        assert_terminal_code(cap_err, TERMINAL_EXEC_CODE_SESSION_CAPACITY_EXCEEDED);

        let recovery = manager
            .recover_sessions(&[TerminalSessionRecoveryCandidate {
                session_id: "vol-1".to_owned(),
                lease_expires_unix_ms: boxlite_runtime::system_time_to_unix_ms(
                    SystemTime::now() + Duration::from_secs(60),
                ),
            }])
            .await;
        assert_eq!(
            recovery[0].status,
            terminal_session_recovery_result::Status::Invalid as i32
        );

        backend.remove_box_ok.store(true, Ordering::SeqCst);
        manager.retry_retiring_volumes().await;
        assert_eq!(manager.active_session_count().await, 1);
        assert_eq!(backend.removed.lock().await.len(), 2);
        assert_eq!(backend.released_leases.lock().await.len(), 1);

        backend.release_volume_ok.store(true, Ordering::SeqCst);
        manager.retry_retiring_volumes().await;
        assert_eq!(manager.active_session_count().await, 0);
        assert_eq!(backend.removed.lock().await.len(), 2);
        assert_eq!(backend.released_leases.lock().await.len(), 2);

        manager
            .execute(exec_req("other-session", "echo hi", true))
            .await
            .expect("capacity freed after volume release");
        manager.close().await;
    }

    #[tokio::test]
    async fn failed_volume_box_creation_retains_capacity_until_lease_released() {
        let backend = MockBackend::with(|b| {
            b.create_behavior = CreateBehavior::Volume;
            b.fail_create_after_attach = AtomicBool::new(true);
            b.release_volume_ok = AtomicBool::new(false);
        });
        let manager = TerminalSessionManager::new(
            TerminalSessionManagerConfig {
                max_active_sessions: 1,
                ..Default::default()
            },
            backend.clone(),
        );

        let mut req = exec_req("vol-fail", "echo hi", true);
        req.volume_key = "b".repeat(64);
        manager.execute(req).await.expect_err("creation must fail");

        assert_eq!(manager.active_session_count().await, 1);
        assert_eq!(
            backend.removed.lock().await.as_slice(),
            ["vol-box-vol-fail"]
        );
        assert_eq!(
            backend.released_leases.lock().await.as_slice(),
            ["lease-vol-fail"]
        );

        backend.release_volume_ok.store(true, Ordering::SeqCst);
        manager.retry_retiring_volumes().await;
        assert_eq!(manager.active_session_count().await, 0);
        manager.close().await;
    }

    #[tokio::test]
    async fn exec_propagates_collector_truncation_flags() {
        let manager = manager_with_backend(MockBackend::new(), 1024);

        let result = manager
            .execute(exec_req("", "pre-truncated", false))
            .await
            .unwrap();
        assert_eq!(result.stdout, "short");
        assert_eq!(result.stderr, "err");
        assert!(result.stdout_truncated);
        assert!(result.stderr_truncated);

        manager.close().await;
    }

    #[tokio::test]
    async fn recover_sessions_serializes_concurrent_calls() {
        let backend = MockBackend::with(|b| {
            b.recovery_blocked = AtomicBool::new(true);
            b.recovery_boxes = Mutex::new(HashMap::from([(
                "sess-serial".to_owned(),
                "box-serial".to_owned(),
            )]));
        });
        let manager = manager_with_limit(backend.clone(), 1);
        let candidates = vec![TerminalSessionRecoveryCandidate {
            session_id: "sess-serial".to_owned(),
            lease_expires_unix_ms: boxlite_runtime::system_time_to_unix_ms(
                SystemTime::now() + Duration::from_secs(60),
            ),
        }];

        let m1 = manager.clone();
        let c1 = candidates.clone();
        let t1 = tokio::spawn(async move { m1.recover_sessions(&c1).await });
        backend.recovery_started.wait().await;

        let m2 = manager.clone();
        let c2 = candidates.clone();
        let t2 = tokio::spawn(async move { m2.recover_sessions(&c2).await });

        tokio::time::sleep(Duration::from_millis(40)).await;
        assert_eq!(backend.recovery_max_concurrent.load(Ordering::SeqCst), 1);

        backend.recovery_blocked.store(false, Ordering::SeqCst);
        backend.recovery_gate.open();

        let (r1, r2) = tokio::join!(t1, t2);
        assert_eq!(
            r1.unwrap()[0].status,
            terminal_session_recovery_result::Status::Recovered as i32
        );
        assert_eq!(
            r2.unwrap()[0].status,
            terminal_session_recovery_result::Status::Recovered as i32
        );
        assert_eq!(backend.recovery_max_concurrent.load(Ordering::SeqCst), 1);
        assert_eq!(manager.active_session_count().await, 1);

        manager.close().await;
    }

    #[tokio::test]
    async fn recovery_orphan_cleanup_evicts_idle_and_skips_active_pending_destroying_and_retiring()
    {
        let backend = MockBackend::new();
        let manager = manager_with_limit(backend.clone(), 2);
        let lease = add_duration(SystemTime::now(), Duration::from_secs(60));

        manager
            .insert_test_session("idle-orphan", "box-idle", lease, 0)
            .await;
        manager
            .insert_test_session("inflight-orphan", "box-inflight", lease, 1)
            .await;
        manager
            .insert_test_session("pending-orphan", "", lease, 1)
            .await;
        manager
            .insert_test_session("destroying-orphan", "box-destroying", lease, 0)
            .await;
        manager
            .sessions
            .lock()
            .await
            .get_mut("destroying-orphan")
            .unwrap()
            .destroying = true;
        {
            let mut retiring = manager.retiring_volumes.lock().await;
            retiring.insert(
                "retiring-orphan".to_owned(),
                RetiringVolume {
                    box_id: "box-retiring".to_owned(),
                    volume_lease: "lease-retiring".to_owned(),
                    cleaning: Arc::new(AtomicBool::new(false)),
                },
            );
            manager
                .active_session_reservations
                .fetch_add(1, Ordering::SeqCst);
        }
        assert_eq!(manager.active_session_count().await, 5);

        let results = manager.recover_sessions(&[]).await;
        assert!(results.is_empty());

        // Idle orphan evicted from memory & cache, and not preserved on backend.
        assert!(manager.get_test_session("idle-orphan").await.is_none());
        assert_eq!(
            backend.evicted_boxes.lock().unwrap().as_slice(),
            &["box-idle"]
        );
        assert_eq!(manager.active_session_count().await, 4);

        // In-flight, pending-creation, destroying, and retiring sessions are preserved.
        assert!(manager.get_test_session("inflight-orphan").await.is_some());
        assert!(manager.get_test_session("pending-orphan").await.is_some());
        assert!(manager
            .get_test_session("destroying-orphan")
            .await
            .is_some());
        assert!(manager
            .retiring_volumes
            .lock()
            .await
            .contains_key("retiring-orphan"));

        let expected = backend.expected_names.lock().await.clone();
        assert!(!expected.contains(&terminal_session_resource_name("idle-orphan")));
        assert!(expected.contains(&terminal_session_resource_name("inflight-orphan")));
        assert!(expected.contains(&terminal_session_resource_name("pending-orphan")));
        assert!(expected.contains(&terminal_session_resource_name("destroying-orphan")));
        assert!(expected.contains(&terminal_session_resource_name("retiring-orphan")));

        manager.close().await;
    }

    #[tokio::test]
    async fn recovery_volume_orphan_retires_and_retains_capacity_until_cleanup_succeeds() {
        let backend = MockBackend::with(|b| b.create_behavior = CreateBehavior::Volume);
        let manager = TerminalSessionManager::new(
            TerminalSessionManagerConfig {
                max_active_sessions: 1,
                ..Default::default()
            },
            backend.clone(),
        );

        let mut create_req = exec_req("vol-orphan", "echo hi", true);
        create_req.volume_key = "c".repeat(64);
        manager
            .execute(create_req)
            .await
            .expect("create volume session");
        assert_eq!(manager.active_session_count().await, 1);

        backend.remove_box_ok.store(false, Ordering::SeqCst);
        backend.release_volume_ok.store(false, Ordering::SeqCst);

        manager.recover_sessions(&[]).await;

        assert!(manager.get_test_session("vol-orphan").await.is_none());
        assert!(manager
            .retiring_volumes
            .lock()
            .await
            .contains_key("vol-orphan"));
        assert_eq!(
            backend.evicted_boxes.lock().unwrap().as_slice(),
            &["vol-box-vol-orphan"]
        );
        assert!(backend
            .expected_names
            .lock()
            .await
            .contains(&terminal_session_resource_name("vol-orphan")));
        assert_eq!(
            manager.active_session_count().await,
            1,
            "volume orphan must retain capacity until box and volume lease cleanup succeed"
        );

        backend.remove_box_ok.store(true, Ordering::SeqCst);
        backend.release_volume_ok.store(true, Ordering::SeqCst);
        manager.retry_retiring_volumes().await;
        assert_eq!(manager.active_session_count().await, 0);

        manager.close().await;
    }

    #[tokio::test]
    async fn recovery_ok_none_evicts_idle_and_retires_volume_while_evicting_cache() {
        let backend = MockBackend::with(|b| {
            b.create_behavior = CreateBehavior::Volume;
            b.release_volume_ok = AtomicBool::new(false);
        });
        let manager = TerminalSessionManager::new(
            TerminalSessionManagerConfig {
                max_active_sessions: 2,
                ..Default::default()
            },
            backend.clone(),
        );
        let future_ms =
            boxlite_runtime::system_time_to_unix_ms(SystemTime::now() + Duration::from_secs(60));

        manager.seed_session("ephem-gone", "box-ephem-gone").await;
        let mut vol_req = exec_req("vol-gone", "echo hi", true);
        vol_req.volume_key = "d".repeat(64);
        manager.execute(vol_req).await.unwrap();
        assert_eq!(manager.active_session_count().await, 2);

        let results = manager
            .recover_sessions(&[
                TerminalSessionRecoveryCandidate {
                    session_id: "ephem-gone".to_owned(),
                    lease_expires_unix_ms: future_ms,
                },
                TerminalSessionRecoveryCandidate {
                    session_id: "vol-gone".to_owned(),
                    lease_expires_unix_ms: future_ms,
                },
            ])
            .await;

        assert_eq!(
            results[0].status,
            terminal_session_recovery_result::Status::Missing as i32
        );
        assert_eq!(
            results[1].status,
            terminal_session_recovery_result::Status::Missing as i32
        );
        assert!(manager.get_test_session("ephem-gone").await.is_none());
        assert!(manager.get_test_session("vol-gone").await.is_none());
        assert!(manager
            .retiring_volumes
            .lock()
            .await
            .contains_key("vol-gone"));
        assert_eq!(manager.active_session_count().await, 1);

        let evicted = backend.evicted_boxes.lock().unwrap().clone();
        assert!(evicted.contains(&"box-ephem-gone".to_owned()));
        assert!(evicted.contains(&"vol-box-vol-gone".to_owned()));

        backend.release_volume_ok.store(true, Ordering::SeqCst);
        manager.retry_retiring_volumes().await;
        assert_eq!(manager.active_session_count().await, 0);

        manager.close().await;
    }

    #[tokio::test]
    async fn recovery_ok_none_preserves_inflight_and_pending_creation_sessions() {
        let backend = MockBackend::with(|b| {
            b.create_behavior = CreateBehavior::Fixed("box-racing".into());
            b.create_blocked = AtomicBool::new(true);
            b.recovery_blocked = AtomicBool::new(true);
        });
        let manager = manager_with_limit(backend.clone(), 2);
        let future_ms =
            boxlite_runtime::system_time_to_unix_ms(SystemTime::now() + Duration::from_secs(60));

        // 1. Existing in-flight session where backend returns Ok(None)
        manager
            .insert_test_session(
                "inflight-none",
                "box-inflight",
                add_duration(SystemTime::now(), Duration::from_secs(60)),
                1,
            )
            .await;
        backend.recovery_blocked.store(false, Ordering::SeqCst);
        let inflight_res = manager
            .recover_sessions(&[TerminalSessionRecoveryCandidate {
                session_id: "inflight-none".to_owned(),
                lease_expires_unix_ms: future_ms,
            }])
            .await;
        assert_eq!(
            inflight_res[0].status,
            terminal_session_recovery_result::Status::Invalid as i32
        );
        assert!(manager.get_test_session("inflight-none").await.is_some());
        assert!(backend.evicted_boxes.lock().unwrap().is_empty());
        assert_eq!(manager.active_session_count().await, 1);
        assert!(backend
            .expected_names
            .lock()
            .await
            .contains(&terminal_session_resource_name("inflight-none")));

        // 2. Session begins pending creation concurrently while recover_session_box returns Ok(None)
        backend.recovery_blocked.store(true, Ordering::SeqCst);
        let m_rec = manager.clone();
        let rec_task = tokio::spawn(async move {
            m_rec
                .recover_sessions(&[TerminalSessionRecoveryCandidate {
                    session_id: "racing-pending".to_owned(),
                    lease_expires_unix_ms: future_ms,
                }])
                .await
        });
        backend.recovery_started.wait().await;

        let m_create = manager.clone();
        let create_task = tokio::spawn(async move {
            m_create
                .execute(exec_req("racing-pending", "echo ok", true))
                .await
        });
        backend.create_started.wait().await;

        backend.recovery_blocked.store(false, Ordering::SeqCst);
        backend.recovery_gate.open();
        let rec_res = rec_task.await.unwrap();
        assert_eq!(
            rec_res[0].status,
            terminal_session_recovery_result::Status::Invalid as i32
        );
        assert!(manager.get_test_session("racing-pending").await.is_some());
        assert!(backend
            .expected_names
            .lock()
            .await
            .contains(&terminal_session_resource_name("racing-pending")));
        assert_eq!(manager.active_session_count().await, 2);

        backend.create_blocked.store(false, Ordering::SeqCst);
        backend.create_gate.open();
        create_task
            .await
            .unwrap()
            .expect("pending creation completes");

        manager.close().await;
    }

    #[tokio::test]
    async fn recovery_edge_cases_inflight_volume_mismatch_backend_error_and_closed() {
        let vol_key = "e".repeat(64);
        let backend = MockBackend::with(|b| {
            b.recovery_outcomes = Mutex::new(HashMap::from([
                (
                    "inflight-ok".to_owned(),
                    Ok(Some((
                        "box-inflight".to_owned(),
                        String::new(),
                        String::new(),
                    ))),
                ),
                (
                    "vol-session".to_owned(),
                    Ok(Some((
                        "box-vol".to_owned(),
                        vol_key.clone(),
                        "lease-vol".to_owned(),
                    ))),
                ),
                (
                    "backend-err".to_owned(),
                    Err(TerminalOperationError::ExecutionFailed(
                        "inspect boom".into(),
                    )),
                ),
            ]));
        });
        let manager = manager_with_limit(backend.clone(), 2);
        let new_lease = SystemTime::now() + Duration::from_secs(300);
        let new_lease_ms = boxlite_runtime::system_time_to_unix_ms(new_lease);

        manager
            .insert_test_session(
                "inflight-ok",
                "box-inflight",
                add_duration(SystemTime::now(), Duration::from_secs(60)),
                1,
            )
            .await;
        manager
            .insert_test_session(
                "destroying-sess",
                "box-destroying",
                add_duration(SystemTime::now(), Duration::from_secs(60)),
                0,
            )
            .await;
        manager
            .sessions
            .lock()
            .await
            .get_mut("destroying-sess")
            .unwrap()
            .destroying = true;
        manager
            .insert_test_session(
                "pending-sess",
                "",
                add_duration(SystemTime::now(), Duration::from_secs(60)),
                1,
            )
            .await;

        let results = manager
            .recover_sessions(&[
                TerminalSessionRecoveryCandidate {
                    session_id: "inflight-ok".to_owned(),
                    lease_expires_unix_ms: new_lease_ms,
                },
                TerminalSessionRecoveryCandidate {
                    session_id: "destroying-sess".to_owned(),
                    lease_expires_unix_ms: new_lease_ms,
                },
                TerminalSessionRecoveryCandidate {
                    session_id: "pending-sess".to_owned(),
                    lease_expires_unix_ms: new_lease_ms,
                },
                TerminalSessionRecoveryCandidate {
                    session_id: "vol-session".to_owned(),
                    lease_expires_unix_ms: new_lease_ms,
                },
                TerminalSessionRecoveryCandidate {
                    session_id: "backend-err".to_owned(),
                    lease_expires_unix_ms: new_lease_ms,
                },
                TerminalSessionRecoveryCandidate {
                    session_id: "   ".to_owned(),
                    lease_expires_unix_ms: new_lease_ms,
                },
            ])
            .await;

        assert_eq!(
            results[0].status,
            terminal_session_recovery_result::Status::Recovered as i32
        );
        assert_eq!(
            results[1].status,
            terminal_session_recovery_result::Status::Invalid as i32
        );
        assert_eq!(
            results[2].status,
            terminal_session_recovery_result::Status::Invalid as i32
        );
        assert_eq!(
            results[3].status,
            terminal_session_recovery_result::Status::Recovered as i32
        );
        assert_eq!(
            results[4].status,
            terminal_session_recovery_result::Status::Invalid as i32
        );
        assert_eq!(
            results[5].status,
            terminal_session_recovery_result::Status::Invalid as i32
        );

        // In-flight session kept inflight count and updated lease.
        let (_, inflight_lease, inflight_count) =
            manager.get_test_session("inflight-ok").await.unwrap();
        assert_eq!(inflight_count, 1);
        assert_eq!(
            boxlite_runtime::system_time_to_unix_ms(inflight_lease),
            new_lease_ms
        );

        // Volume session restored volume metadata accurately.
        {
            let sessions = manager.sessions.lock().await;
            let vol = sessions
                .get("vol-session")
                .expect("volume session recovered");
            assert_eq!(vol.box_id, "box-vol");
            assert_eq!(vol.volume_key, vol_key);
            assert_eq!(vol.volume_lease, "lease-vol");
        }

        // Subsequent recovery with mismatched volume lease returns Invalid.
        backend.recovery_outcomes.lock().await.insert(
            "vol-session".to_owned(),
            Ok(Some((
                "box-vol".to_owned(),
                vol_key,
                "lease-different".to_owned(),
            ))),
        );
        let mismatch = manager
            .recover_sessions(&[TerminalSessionRecoveryCandidate {
                session_id: "vol-session".to_owned(),
                lease_expires_unix_ms: new_lease_ms,
            }])
            .await;
        assert_eq!(
            mismatch[0].status,
            terminal_session_recovery_result::Status::Invalid as i32
        );

        // Closed manager returns Invalid and skips orphan cleanup.
        manager.close().await;
        let calls_before = backend.cleanup_orphan_calls.load(Ordering::SeqCst);
        let closed_results = manager
            .recover_sessions(&[TerminalSessionRecoveryCandidate {
                session_id: "inflight-ok".to_owned(),
                lease_expires_unix_ms: new_lease_ms,
            }])
            .await;
        assert_eq!(
            closed_results[0].status,
            terminal_session_recovery_result::Status::Invalid as i32
        );
        assert_eq!(
            backend.cleanup_orphan_calls.load(Ordering::SeqCst),
            calls_before
        );
    }
}
