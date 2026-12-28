use std::collections::{HashMap, HashSet};
use std::net::SocketAddr;
use std::path::{Path, PathBuf};
use std::sync::{Arc, LazyLock, Mutex, OnceLock};
use std::time::Duration;

use boxlite::{
    BoxCommand, BoxConnection, BoxOptions, BoxStatus, BoxliteOptions, BoxliteRuntime, CopyOptions,
    LiteBox, RootfsSpec,
};
use serde::Serialize;
use tokio::task::JoinHandle;
use tokio_stream::{Stream, StreamExt};
use tokio_util::sync::CancellationToken;

use crate::config::Config;

const BOX_CLEANUP_TIMEOUT: Duration = Duration::from_secs(3);
const OUTPUT_DRAIN_GRACE_TIMEOUT: Duration = Duration::from_millis(250);
const POST_CANCEL_DRAIN_CHUNK_LIMIT: usize = 512;
const PYTHON_EXEC_OUTPUT_LIMIT_BYTES: usize = 16 * 1024 * 1024;
const RESOURCE_PROBE_OUTPUT_OVERHEAD_BYTES: usize = 64 * 1024;
pub(crate) const TERMINAL_SESSION_BOX_PREFIX: &str = "onlyboxes-terminal-v1-";
const TERMINAL_EXEC_IDLE_COMMAND: &str = "while true; do sleep 3600; done";
const TERMINAL_SESSION_CREATE_CANCELLED_MESSAGE: &str = "terminal session manager is closed";

static RUNTIME: OnceLock<Result<BoxliteRuntime, String>> = OnceLock::new();
// Keep terminal session handles alive so the first exec can reuse the
// already-connected guest session instead of immediately reattaching by box_id.
static TERMINAL_SESSION_BOXES: LazyLock<Mutex<HashMap<String, Arc<LiteBox>>>> =
    LazyLock::new(|| Mutex::new(HashMap::new()));

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub(crate) struct PythonExecRunResult {
    pub output: String,
    pub stderr: String,
    pub exit_code: i32,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct CollectedExecOutput {
    pub stdout: String,
    pub stderr: String,
    pub exit_code: i32,
    pub stdout_truncated: bool,
    pub stderr_truncated: bool,
}

#[derive(Debug, Clone, thiserror::Error)]
pub(crate) enum BoxliteCommandError {
    #[error("command deadline exceeded")]
    DeadlineExceeded,
    #[error("box not found")]
    MissingBox,
    #[error("{0}")]
    ExecutionFailed(String),
}

pub(crate) async fn run_python_exec(
    cfg: &Config,
    code: &str,
    deadline_unix_ms: i64,
) -> Result<PythonExecRunResult, BoxliteCommandError> {
    let runtime = runtime(cfg)?;
    let litebox = runtime
        .create(build_python_exec_box_options(cfg), None)
        .await
        .map_err(|err| {
            BoxliteCommandError::ExecutionFailed(format!("pythonExec create failed: {err}"))
        })?;

    let box_id = litebox.id().as_str().to_owned();
    if let Err(err) = litebox.start().await {
        remove_box(cfg, &box_id).await;
        return Err(BoxliteCommandError::ExecutionFailed(format!(
            "pythonExec start failed: {err}"
        )));
    }

    let execution_result = match run_command_in_box(
        runtime,
        &box_id,
        &litebox,
        python_command(code),
        PYTHON_EXEC_OUTPUT_LIMIT_BYTES,
        deadline_unix_ms,
    )
    .await
    {
        Ok(output) => Ok(output),
        Err(BoxliteCommandError::MissingBox) => Err(BoxliteCommandError::ExecutionFailed(
            "pythonExec box not found".to_owned(),
        )),
        Err(err) => Err(err),
    };
    remove_box(cfg, &box_id).await;

    execution_result.map(|output| PythonExecRunResult {
        output: output.stdout,
        stderr: output.stderr,
        exit_code: output.exit_code,
    })
}

pub(crate) async fn create_terminal_session_box(
    cfg: &Config,
    box_name: &str,
    lease: Option<&crate::volume::Lease>,
    shutdown: CancellationToken,
    deadline_unix_ms: i64,
) -> Result<String, (BoxliteCommandError, String)> {
    if shutdown.is_cancelled() {
        return Err((
            BoxliteCommandError::ExecutionFailed(
                TERMINAL_SESSION_CREATE_CANCELLED_MESSAGE.to_owned(),
            ),
            String::new(),
        ));
    }
    if remaining_until_deadline(deadline_unix_ms) == Some(Duration::ZERO) {
        return Err((BoxliteCommandError::DeadlineExceeded, String::new()));
    }

    let runtime = runtime(cfg).map_err(|err| (err, String::new()))?;
    let mut box_options = build_terminal_exec_box_options(cfg);
    if let Some(lease) = lease {
        box_options
            .volumes
            .push(boxlite::runtime::options::VolumeSpec::bind_mount(
                &lease.mount,
                "/workspace",
            ));
    }
    let litebox = run_with_shutdown_and_deadline(
        runtime.create(box_options, Some(box_name.trim().to_owned())),
        &shutdown,
        deadline_unix_ms,
        "terminalExec create failed",
    )
    .await
    .map_err(|err| (err, String::new()))?;

    let box_id = litebox.id().as_str().to_owned();
    let start_result = run_with_shutdown_and_deadline(
        litebox.start(),
        &shutdown,
        deadline_unix_ms,
        "terminalExec start failed",
    )
    .await;
    let err = if let Err(err) = start_result {
        Some(err)
    } else if shutdown.is_cancelled() {
        Some(BoxliteCommandError::ExecutionFailed(
            TERMINAL_SESSION_CREATE_CANCELLED_MESSAGE.to_owned(),
        ))
    } else if remaining_until_deadline(deadline_unix_ms) == Some(Duration::ZERO) {
        Some(BoxliteCommandError::DeadlineExceeded)
    } else {
        None
    };
    if let Some(err) = err {
        if lease.is_some() {
            return Err((err, box_id));
        }
        remove_box(cfg, &box_id).await;
        return Err((err, String::new()));
    }

    cache_terminal_session_box(litebox);
    Ok(box_id)
}

pub(crate) async fn recover_terminal_session_box(
    cfg: &Config,
    box_name: &str,
) -> Result<Option<(String, String, String)>, BoxliteCommandError> {
    let runtime = runtime(cfg)?;
    let lookup = |e| BoxliteCommandError::ExecutionFailed(format!("terminal Box recovery: {e}"));
    let (litebox, key, lease_id) = if let Some(b) = runtime
        .get(box_name)
        .await
        .map_err(|e| lookup(e.to_string()))?
    {
        (b, String::new(), String::new())
    } else {
        let mut found = None;
        for lease in crate::volume::owned(cfg)
            .await
            .map_err(|e| lookup(e.to_string()))?
        {
            if lease.session != box_name {
                continue;
            }
            if let Some(b) = runtime
                .get(&lease.box_name())
                .await
                .map_err(|e| lookup(e.to_string()))?
            {
                crate::volume::verify(&lease)
                    .await
                    .map_err(|err| lookup(err.to_string()))?;
                if found.is_some() {
                    return Err(lookup("multiple volume boxes for session".into()));
                }
                found = Some((b, lease.key, lease.id));
            }
        }
        let Some(found) = found else {
            return Ok(None);
        };
        found
    };

    let status = litebox
        .info()
        .await
        .map_err(|err| {
            BoxliteCommandError::ExecutionFailed(format!("inspect terminalExec box: {err}"))
        })?
        .status;
    match status {
        BoxStatus::Running => {}
        BoxStatus::Configured | BoxStatus::Stopped => {
            litebox.start().await.map_err(|err| {
                BoxliteCommandError::ExecutionFailed(format!("restart terminalExec box: {err}"))
            })?;
        }
        BoxStatus::Unknown | BoxStatus::Stopping | BoxStatus::Paused | BoxStatus::Failed => {
            return Err(BoxliteCommandError::ExecutionFailed(format!(
                "terminalExec box has invalid status: {:?}",
                status
            )));
        }
    }

    let box_id = litebox.id().as_str().to_owned();
    cache_terminal_session_box(litebox);
    Ok(Some((box_id, key, lease_id)))
}

pub(crate) async fn cleanup_orphan_terminal_session_boxes(
    cfg: &Config,
    expected_names: &HashSet<String>,
) -> usize {
    let Ok(runtime) = runtime(cfg) else {
        return 0;
    };
    let infos = match runtime.list_info().await {
        Ok(infos) => infos,
        Err(err) => {
            tracing::warn!(error = %err, "list terminal Box orphans failed");
            return 0;
        }
    };

    let mut cleaned = 0;
    for info in infos {
        let Some(name) = info.name.as_deref() else {
            continue;
        };
        let volume = volume_box_name(name);
        let base = volume.map_or(name, |(base, _)| base);
        if !is_onlyboxes_terminal_session_box_name(base) || expected_names.contains(base) {
            continue;
        }
        if remove_box(cfg, info.id.as_str()).await {
            if let Some((_, lease_id)) = volume {
                if let Err(error) = crate::volume::release(lease_id).await {
                    tracing::warn!(%error, lease = %lease_id, "volume release pending");
                }
            }
            cleaned += 1;
        }
    }
    cleaned
}

fn volume_box_name(name: &str) -> Option<(&str, &str)> {
    let (base, id) = name.rsplit_once(crate::volume::VOLUME_BOX_SEPARATOR)?;
    uuid::Uuid::parse_str(id).ok()?;
    is_onlyboxes_terminal_session_box_name(base).then_some((base, id))
}

pub(crate) async fn release_unused_volumes(cfg: &Config, managed_sessions: &HashSet<String>) {
    if !crate::volume::can_recover() {
        return;
    }
    let _guard = crate::volume::LIFECYCLE.write().await;
    let Ok(rt) = runtime(cfg) else {
        return;
    };
    let leases = match crate::volume::owned(cfg).await {
        Ok(leases) => leases,
        Err(error) => {
            tracing::warn!(%error, "volume lease discovery failed");
            return;
        }
    };
    for lease in leases {
        if !is_onlyboxes_terminal_session_box_name(&lease.session)
            || managed_sessions.contains(&lease.session)
        {
            continue;
        }
        if matches!(rt.get(&lease.box_name()).await, Ok(None)) {
            if let Err(error) = crate::volume::release(&lease.id).await {
                tracing::warn!(%error, lease = %lease.id, "volume release pending");
            }
        }
    }
}

fn is_onlyboxes_terminal_session_box_name(name: &str) -> bool {
    name.strip_prefix(TERMINAL_SESSION_BOX_PREFIX)
        .is_some_and(crate::volume::is_valid_key)
}

async fn exec_in_terminal_box(
    cfg: &Config,
    box_id: &str,
    command: BoxCommand,
    output_limit_bytes: usize,
    deadline_unix_ms: i64,
) -> Result<CollectedExecOutput, BoxliteCommandError> {
    let runtime = runtime(cfg)?;
    let litebox = get_terminal_session_box(runtime, box_id).await?;
    run_command_in_box(
        runtime,
        box_id,
        litebox.as_ref(),
        command,
        output_limit_bytes,
        deadline_unix_ms,
    )
    .await
}

pub(crate) async fn exec_terminal_shell(
    cfg: &Config,
    box_id: &str,
    command: &str,
    deadline_unix_ms: i64,
) -> Result<CollectedExecOutput, BoxliteCommandError> {
    exec_in_terminal_box(
        cfg,
        box_id,
        BoxCommand::new("sh").args(["-lc", command]),
        cfg.terminal_output_limit_bytes,
        deadline_unix_ms,
    )
    .await
}

pub(crate) async fn exec_terminal_resource_probe(
    cfg: &Config,
    box_id: &str,
    action: &str,
    file_path: &str,
    max_read_bytes: usize,
    deadline_unix_ms: i64,
) -> Result<CollectedExecOutput, BoxliteCommandError> {
    let probe_output_limit = max_read_bytes
        .div_ceil(3)
        .saturating_mul(4)
        .saturating_add(RESOURCE_PROBE_OUTPUT_OVERHEAD_BYTES);
    exec_in_terminal_box(
        cfg,
        box_id,
        resource_probe_command(action, file_path, max_read_bytes),
        probe_output_limit,
        deadline_unix_ms,
    )
    .await
}

pub(crate) async fn copy_out_terminal_file(
    cfg: &Config,
    box_id: &str,
    container_src: &str,
    host_dst: &Path,
    deadline_unix_ms: i64,
) -> Result<(), BoxliteCommandError> {
    let runtime = runtime(cfg)?;
    let litebox = get_terminal_session_box(runtime, box_id).await?;
    let copy_options = CopyOptions::default().non_recursive().include_parent(false);
    match run_with_deadline(
        deadline_unix_ms,
        litebox.copy_out(container_src, host_dst, copy_options),
    )
    .await
    {
        Ok(Ok(())) => Ok(()),
        Ok(Err(err)) => {
            if box_exists(runtime, box_id).await? {
                Err(BoxliteCommandError::ExecutionFailed(format!(
                    "copy out file failed: {err}"
                )))
            } else {
                Err(BoxliteCommandError::MissingBox)
            }
        }
        Err(()) => Err(BoxliteCommandError::DeadlineExceeded),
    }
}

pub(crate) async fn remove_box(cfg: &Config, box_id: &str) -> bool {
    let box_id = box_id.trim();
    if box_id.is_empty() {
        return true;
    }

    let cached = TERMINAL_SESSION_BOXES
        .lock()
        .ok()
        .and_then(|mut boxes| boxes.remove(box_id));
    let Ok(runtime) = runtime(cfg) else {
        return false;
    };

    if crate::volume::can_recover() {
        let found = match cached {
            Some(b) => Some(b),
            None => match runtime.get(box_id).await {
                Ok(Some(b)) => Some(Arc::new(b)),
                Ok(None) => return true,
                Err(err) => {
                    tracing::warn!(%box_id, %err, "lookup volume Box before cleanup failed");
                    return false;
                }
            },
        };
        if let Some(b) = found {
            if let Ok(info) = b.info().await {
                if info.name.as_deref().and_then(volume_box_name).is_some() {
                    match tokio::time::timeout(BOX_CLEANUP_TIMEOUT, b.stop()).await {
                        Ok(Ok(())) => {}
                        Ok(Err(err)) => {
                            tracing::warn!(%box_id, %err, "volume Box shutdown failed");
                        }
                        Err(_) => {
                            tracing::warn!(%box_id, "volume Box shutdown timed out");
                        }
                    }
                }
            }
        }
    }
    match tokio::time::timeout(BOX_CLEANUP_TIMEOUT, runtime.remove(box_id, true)).await {
        Ok(Ok(())) => true,
        Ok(Err(err)) => {
            if matches!(runtime.exists(box_id).await, Ok(false)) {
                return true;
            }
            tracing::warn!(box_id = %box_id, error = %err, "boxlite box cleanup failed");
            false
        }
        Err(_) => {
            tracing::warn!(box_id = %box_id, "boxlite box cleanup timed out");
            false
        }
    }
}

pub(crate) async fn shutdown() {
    if let Ok(mut boxes) = TERMINAL_SESSION_BOXES.lock() {
        boxes.clear();
    }

    let Some(runtime_state) = RUNTIME.get() else {
        return;
    };

    let Ok(runtime) = runtime_state else {
        return;
    };

    if let Err(err) = runtime.shutdown(None).await {
        tracing::warn!(error = %err, "boxlite runtime shutdown failed");
    }
}

fn runtime(cfg: &Config) -> Result<&'static BoxliteRuntime, BoxliteCommandError> {
    match RUNTIME.get_or_init(|| init_runtime(cfg)) {
        Ok(runtime) => Ok(runtime),
        Err(message) => Err(BoxliteCommandError::ExecutionFailed(message.clone())),
    }
}

pub(crate) fn boxlite_home_dir(cfg: &Config) -> PathBuf {
    let home = cfg.boxlite_home.trim();
    if home.is_empty() {
        BoxliteOptions::default().home_dir
    } else {
        PathBuf::from(home)
    }
}

fn init_runtime(cfg: &Config) -> Result<BoxliteRuntime, String> {
    let options = BoxliteOptions {
        home_dir: boxlite_home_dir(cfg),
        ..Default::default()
    };

    BoxliteRuntime::new(options).map_err(|err| format!("initialize Boxlite runtime: {err}"))
}

fn build_box_options(
    image: &str,
    cpus: u32,
    memory_mib: u32,
    disk_size_gb: u64,
    max_processes: u32,
    detach: bool,
    (entrypoint, cmd): (&[&str], &[&str]),
) -> BoxOptions {
    let mut options = BoxOptions {
        cpus: Some(resolve_cpus(cpus)),
        memory_mib: Some(memory_mib),
        disk_size_gb: (disk_size_gb > 0).then_some(disk_size_gb),
        rootfs: RootfsSpec::Image(image.to_owned()),
        auto_delete: Some(0),
        detach,
        entrypoint: Some(entrypoint.iter().map(|s| (*s).to_owned()).collect()),
        cmd: Some(cmd.iter().map(|s| (*s).to_owned()).collect()),
        ..Default::default()
    };
    options.advanced.security.resource_limits.max_processes = Some(max_processes as u64);
    options
}

fn build_python_exec_box_options(cfg: &Config) -> BoxOptions {
    build_box_options(
        &cfg.python_exec_image,
        cfg.python_exec_cpus,
        cfg.python_exec_memory_mib,
        cfg.python_exec_disk_size_gb,
        cfg.python_exec_max_processes,
        false,
        (&["sleep"], &["infinity"]),
    )
}

fn build_terminal_exec_box_options(cfg: &Config) -> BoxOptions {
    build_box_options(
        &cfg.terminal_exec_image,
        cfg.terminal_exec_cpus,
        cfg.terminal_exec_memory_mib,
        cfg.terminal_exec_disk_size_gb,
        cfg.terminal_exec_max_processes,
        true,
        (&["sh", "-lc"], &[TERMINAL_EXEC_IDLE_COMMAND]),
    )
}

pub(crate) async fn open_terminal_proxy_connection(
    cfg: &Config,
    box_id: &str,
    guest_port: u16,
) -> Result<BoxConnection, BoxliteCommandError> {
    let runtime = runtime(cfg)?;
    let litebox = get_terminal_session_box(runtime, box_id).await?;
    let guest_ip = boxlite::net::constants::GUEST_IP.parse().map_err(|err| {
        BoxliteCommandError::ExecutionFailed(format!("parse BoxLite guest IP: {err}"))
    })?;
    let tunnel = litebox
        .network()
        .tunnel(SocketAddr::new(guest_ip, guest_port))
        .await
        .map_err(|err| {
            BoxliteCommandError::ExecutionFailed(format!("open sandbox tunnel: {err}"))
        })?;
    tunnel.connect().map_err(|err| {
        BoxliteCommandError::ExecutionFailed(format!("connect sandbox tunnel: {err}"))
    })
}

async fn get_box(runtime: &BoxliteRuntime, box_id: &str) -> Result<LiteBox, BoxliteCommandError> {
    match runtime
        .get(box_id)
        .await
        .map_err(|err| BoxliteCommandError::ExecutionFailed(format!("lookup box failed: {err}")))?
    {
        Some(litebox) => Ok(litebox),
        None => Err(BoxliteCommandError::MissingBox),
    }
}

async fn get_terminal_session_box(
    runtime: &BoxliteRuntime,
    box_id: &str,
) -> Result<Arc<LiteBox>, BoxliteCommandError> {
    if let Some(litebox) = TERMINAL_SESSION_BOXES
        .lock()
        .ok()
        .and_then(|boxes| boxes.get(box_id.trim()).cloned())
    {
        return Ok(litebox);
    }

    let litebox = Arc::new(get_box(runtime, box_id).await?);
    if let Ok(mut boxes) = TERMINAL_SESSION_BOXES.lock() {
        boxes.insert(box_id.trim().to_owned(), litebox.clone());
    }
    Ok(litebox)
}

fn cache_terminal_session_box(litebox: LiteBox) {
    let box_id = litebox.id().as_str().trim().to_owned();
    if let Ok(mut boxes) = TERMINAL_SESSION_BOXES.lock() {
        boxes.insert(box_id, Arc::new(litebox));
    }
}

pub(crate) fn evict_terminal_session_box(box_id: &str) {
    let box_id = box_id.trim();
    if box_id.is_empty() {
        return;
    }
    if let Ok(mut boxes) = TERMINAL_SESSION_BOXES.lock() {
        boxes.remove(box_id);
    }
}

async fn run_command_in_box(
    runtime: &BoxliteRuntime,
    box_id: &str,
    litebox: &LiteBox,
    command: BoxCommand,
    output_limit_bytes: usize,
    deadline_unix_ms: i64,
) -> Result<CollectedExecOutput, BoxliteCommandError> {
    if remaining_until_deadline(deadline_unix_ms) == Some(Duration::ZERO) {
        return Err(BoxliteCommandError::DeadlineExceeded);
    }

    let mut execution = litebox.exec(command).await.map_err(|err| {
        BoxliteCommandError::ExecutionFailed(format!("start command failed: {err}"))
    })?;

    let stdout_task = StreamCollector::spawn(execution.stdout(), output_limit_bytes);
    let stderr_task = StreamCollector::spawn(execution.stderr(), output_limit_bytes);

    let execution_result = match run_with_deadline(deadline_unix_ms, execution.wait()).await {
        Ok(Ok(result)) => result,
        Ok(Err(err)) => {
            drop((stdout_task, stderr_task));
            if box_exists(runtime, box_id).await? {
                return Err(BoxliteCommandError::ExecutionFailed(format!(
                    "wait command failed: {err}"
                )));
            }
            return Err(BoxliteCommandError::MissingBox);
        }
        Err(()) => {
            let _ = execution.kill().await;
            drop((stdout_task, stderr_task));
            return Err(BoxliteCommandError::DeadlineExceeded);
        }
    };

    let (stdout, mut stderr) = finish_stream_collectors(
        stdout_task,
        stderr_task,
        output_drain_grace(deadline_unix_ms),
    )
    .await;
    append_execution_error_message(
        &mut stderr.output,
        execution_result.error_message.as_deref(),
    );

    Ok(CollectedExecOutput {
        stdout: stdout.output,
        stderr: stderr.output,
        exit_code: execution_result.exit_code,
        stdout_truncated: stdout.truncated,
        stderr_truncated: stderr.truncated,
    })
}

async fn box_exists(runtime: &BoxliteRuntime, box_id: &str) -> Result<bool, BoxliteCommandError> {
    runtime.exists(box_id).await.map_err(|err| {
        BoxliteCommandError::ExecutionFailed(format!("check box existence failed: {err}"))
    })
}

fn python_command(code: &str) -> BoxCommand {
    BoxCommand::new("sh").args([
        "-c",
        r#"printf '%s' "$1" > /tmp/script.py && uv run /tmp/script.py"#,
        "_",
        code,
    ])
}

fn resource_probe_command(action: &str, file_path: &str, max_read_bytes: usize) -> BoxCommand {
    BoxCommand::new("python3").args([
        "-c",
        crate::runner::terminal_session_manager::TERMINAL_RESOURCE_PROBE_SCRIPT,
        "--action",
        action,
        "--file-path",
        file_path,
        "--max-read-bytes",
        &max_read_bytes.max(1).to_string(),
    ])
}

#[derive(Debug, Default, PartialEq, Eq)]
struct CollectedStream {
    output: String,
    truncated: bool,
}

fn push_bounded_chunk(collected: &mut CollectedStream, chunk: &str, max_bytes: usize) {
    if chunk.is_empty() || collected.truncated {
        return;
    }
    if max_bytes == 0 {
        collected.output.push_str(chunk);
        return;
    }
    let remaining = max_bytes.saturating_sub(collected.output.len());
    if chunk.len() <= remaining {
        collected.output.push_str(chunk);
        return;
    }
    if remaining > 0 {
        let boundary = chunk.floor_char_boundary(remaining);
        collected.output.push_str(&chunk[..boundary]);
    }
    collected.truncated = true;
}

/// Polls a single already-ready chunk without being prematurely cut off by
/// Tokio's per-task cooperative scheduling budget.
async fn poll_ready_chunk<S>(stream: &mut S) -> Option<Option<String>>
where
    S: Stream<Item = String> + Unpin,
{
    tokio::task::unconstrained(std::future::poll_fn(|cx| {
        match std::pin::Pin::new(&mut *stream).poll_next(cx) {
            std::task::Poll::Ready(item) => std::task::Poll::Ready(Some(item)),
            std::task::Poll::Pending => std::task::Poll::Ready(None),
        }
    }))
    .await
}

struct StreamCollector {
    handle: JoinHandle<CollectedStream>,
    cancel: CancellationToken,
}

impl StreamCollector {
    fn spawn<S>(stream: Option<S>, max_bytes: usize) -> Self
    where
        S: Stream<Item = String> + Unpin + Send + 'static,
    {
        let cancel = CancellationToken::new();
        let task_cancel = cancel.clone();
        let handle = tokio::spawn(async move {
            let Some(mut stream) = stream else {
                return CollectedStream::default();
            };
            let mut collected = CollectedStream::default();
            loop {
                tokio::select! {
                    biased;
                    _ = task_cancel.cancelled() => {
                        if !collected.truncated {
                            let mut drained = 0;
                            let mut stream_closed = false;
                            while drained < POST_CANCEL_DRAIN_CHUNK_LIMIT {
                                match poll_ready_chunk(&mut stream).await {
                                    Some(Some(chunk)) => {
                                        push_bounded_chunk(&mut collected, &chunk, max_bytes);
                                        drained += 1;
                                        if collected.truncated {
                                            break;
                                        }
                                    }
                                    Some(None) => {
                                        stream_closed = true;
                                        break;
                                    }
                                    None => break,
                                }
                            }
                            if !stream_closed
                                && !collected.truncated
                                && drained >= POST_CANCEL_DRAIN_CHUNK_LIMIT
                                && matches!(poll_ready_chunk(&mut stream).await, Some(Some(_)))
                            {
                                collected.truncated = true;
                            }
                        }
                        break;
                    }
                    maybe_chunk = stream.next() => match maybe_chunk {
                        Some(chunk) => push_bounded_chunk(&mut collected, &chunk, max_bytes),
                        None => break,
                    },
                }
            }
            collected
        });
        Self { handle, cancel }
    }

    async fn finish_with_deadline(
        mut self,
        grace_deadline: Option<tokio::time::Instant>,
    ) -> CollectedStream {
        let result = match grace_deadline {
            Some(deadline) => match tokio::time::timeout_at(deadline, &mut self.handle).await {
                Ok(result) => result,
                Err(_) => {
                    self.cancel.cancel();
                    (&mut self.handle).await
                }
            },
            None => {
                self.cancel.cancel();
                (&mut self.handle).await
            }
        };

        match result {
            Ok(collected) => collected,
            Err(err) => {
                tracing::warn!(error = %err, "boxlite output collector failed");
                CollectedStream::default()
            }
        }
    }
}

impl Drop for StreamCollector {
    fn drop(&mut self) {
        self.cancel.cancel();
        self.handle.abort();
    }
}

async fn finish_stream_collectors(
    stdout: StreamCollector,
    stderr: StreamCollector,
    grace: Duration,
) -> (CollectedStream, CollectedStream) {
    let grace_deadline = (!grace.is_zero()).then(|| tokio::time::Instant::now() + grace);
    tokio::join!(
        stdout.finish_with_deadline(grace_deadline),
        stderr.finish_with_deadline(grace_deadline),
    )
}

fn output_drain_grace(deadline_unix_ms: i64) -> Duration {
    match remaining_until_deadline(deadline_unix_ms) {
        Some(remaining) => remaining.min(OUTPUT_DRAIN_GRACE_TIMEOUT),
        None => OUTPUT_DRAIN_GRACE_TIMEOUT,
    }
}

fn append_execution_error_message(stderr: &mut String, error_message: Option<&str>) {
    let Some(message) = error_message
        .map(str::trim)
        .filter(|message| !message.is_empty())
    else {
        return;
    };

    if !stderr.is_empty() && !stderr.ends_with('\n') {
        stderr.push('\n');
    }
    stderr.push_str(message);
}

pub(crate) async fn await_with_shutdown_and_deadline<T, E, F>(
    fut: F,
    shutdown: &CancellationToken,
    deadline_unix_ms: i64,
    on_cancel: impl FnOnce() -> E,
    on_deadline: impl FnOnce() -> E,
) -> Result<T, E>
where
    F: std::future::Future<Output = Result<T, E>>,
{
    tokio::pin!(fut);
    let sleep = async {
        match remaining_until_deadline(deadline_unix_ms) {
            Some(remaining) => tokio::time::sleep(remaining).await,
            None => std::future::pending().await,
        }
    };
    tokio::select! {
        _ = shutdown.cancelled() => Err(on_cancel()),
        _ = sleep => Err(on_deadline()),
        result = &mut fut => result,
    }
}

async fn run_with_shutdown_and_deadline<T, E, F>(
    fut: F,
    shutdown: &CancellationToken,
    deadline_unix_ms: i64,
    context: &str,
) -> Result<T, BoxliteCommandError>
where
    F: std::future::Future<Output = Result<T, E>>,
    E: std::fmt::Display,
{
    await_with_shutdown_and_deadline(
        async {
            fut.await
                .map_err(|err| BoxliteCommandError::ExecutionFailed(format!("{context}: {err}")))
        },
        shutdown,
        deadline_unix_ms,
        || BoxliteCommandError::ExecutionFailed(TERMINAL_SESSION_CREATE_CANCELLED_MESSAGE.into()),
        || BoxliteCommandError::DeadlineExceeded,
    )
    .await
}

pub(crate) async fn run_with_deadline<T, F>(deadline_unix_ms: i64, fut: F) -> Result<T, ()>
where
    F: std::future::Future<Output = T>,
{
    match remaining_until_deadline(deadline_unix_ms) {
        Some(remaining) if remaining.is_zero() => Err(()),
        Some(remaining) => tokio::time::timeout(remaining, fut).await.map_err(|_| ()),
        None => Ok(fut.await),
    }
}

pub(crate) fn remaining_until_deadline(deadline_unix_ms: i64) -> Option<Duration> {
    if deadline_unix_ms <= 0 {
        return None;
    }

    let now_ms = now_unix_ms();
    if deadline_unix_ms <= now_ms {
        return Some(Duration::ZERO);
    }

    Some(Duration::from_millis((deadline_unix_ms - now_ms) as u64))
}

pub(crate) fn try_system_time_to_unix_ms(time: std::time::SystemTime) -> Option<i64> {
    let millis = time.duration_since(std::time::UNIX_EPOCH).ok()?.as_millis();
    i64::try_from(millis).ok()
}

pub(crate) fn system_time_to_unix_ms(time: std::time::SystemTime) -> i64 {
    try_system_time_to_unix_ms(time).unwrap_or_default()
}

pub(crate) fn now_unix_ms() -> i64 {
    system_time_to_unix_ms(std::time::SystemTime::now())
}

fn resolve_cpus(cpus: u32) -> u8 {
    cpus.clamp(1, u8::MAX as u32) as u8
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn append_execution_error_message_preserves_existing_stderr() {
        let mut stderr = "first line".to_owned();
        append_execution_error_message(&mut stderr, Some("second line"));
        assert_eq!(stderr, "first line\nsecond line");
    }

    #[test]
    fn remaining_until_deadline_returns_zero_for_past_deadline() {
        assert_eq!(
            remaining_until_deadline(now_unix_ms() - 1),
            Some(Duration::ZERO)
        );
    }

    #[test]
    fn resolve_cpus_clamps_to_supported_range() {
        assert_eq!(resolve_cpus(0), 1);
        assert_eq!(resolve_cpus(1), 1);
        assert_eq!(resolve_cpus(999), u8::MAX);
    }

    #[test]
    fn orphan_cleanup_name_filter_rejects_foreign_boxes() {
        let valid = format!("onlyboxes-terminal-v1-{}", "a".repeat(64));
        assert!(is_onlyboxes_terminal_session_box_name(&valid));
        assert!(!is_onlyboxes_terminal_session_box_name("developer-box"));
        assert!(!is_onlyboxes_terminal_session_box_name(
            "onlyboxes-terminal-v1-not-a-session-hash"
        ));
        assert!(!is_onlyboxes_terminal_session_box_name(&format!(
            "onlyboxes-terminal-v1-{}",
            "A".repeat(64)
        )));
    }

    #[test]
    fn terminal_exec_box_options_override_entrypoint_to_idle_loop() {
        let cfg = Config {
            terminal_exec_disk_size_gb: 8,
            proxy_enabled: true,
            proxy_sandbox_ports: vec![3000, 8080],
            ..Config::default()
        };

        let options = build_terminal_exec_box_options(&cfg);
        assert_eq!(
            options.entrypoint,
            Some(vec!["sh".to_owned(), "-lc".to_owned()])
        );
        assert_eq!(
            options.cmd,
            Some(vec![TERMINAL_EXEC_IDLE_COMMAND.to_owned()])
        );
        assert_eq!(options.auto_delete, Some(0));
        assert_eq!(options.disk_size_gb, Some(8));
        assert!(options.ports.is_empty());
        assert!(options.detach);
    }

    #[test]
    fn python_exec_box_options_override_entrypoint_to_sleep_infinity() {
        let options = build_python_exec_box_options(&Config::default());
        assert_eq!(options.entrypoint, Some(vec!["sleep".to_owned()]));
        assert_eq!(options.cmd, Some(vec!["infinity".to_owned()]));
        assert_eq!(options.disk_size_gb, None);
    }

    #[test]
    fn python_command_uses_uv_run_via_sh() {
        let command = python_command("print('hello')");
        let debug = format!("{command:?}");
        assert!(debug.contains("command: \"sh\""));
        assert!(debug.contains("\"-c\""));
        assert!(debug.contains("uv run"));
        assert!(debug.contains("print('hello')"));
    }

    #[test]
    fn resource_probe_command_uses_python3() {
        let command = resource_probe_command("read", "/workspace/a.png", 123);
        let debug = format!("{command:?}");
        assert!(debug.contains("command: \"python3\""));
        assert!(debug.contains("\"--action\""));
        assert!(debug.contains("\"read\""));
        assert!(debug.contains("\"--file-path\""));
        assert!(debug.contains("\"/workspace/a.png\""));
        assert!(debug.contains("\"--max-read-bytes\""));
        assert!(debug.contains("\"123\""));
    }

    #[test]
    fn output_drain_grace_clamps_to_remaining_deadline() {
        assert_eq!(output_drain_grace(0), OUTPUT_DRAIN_GRACE_TIMEOUT);
        assert_eq!(output_drain_grace(now_unix_ms() - 10), Duration::ZERO);
        assert_eq!(
            output_drain_grace(now_unix_ms() + 10_000),
            OUTPUT_DRAIN_GRACE_TIMEOUT
        );

        let short_grace = output_drain_grace(now_unix_ms() + 60);
        assert!(short_grace <= Duration::from_millis(60));
    }

    #[test]
    fn try_system_time_to_unix_ms_rejects_pre_epoch_clock() {
        let pre_epoch = std::time::UNIX_EPOCH - Duration::from_secs(1);
        assert_eq!(try_system_time_to_unix_ms(pre_epoch), None);
        assert_eq!(try_system_time_to_unix_ms(std::time::UNIX_EPOCH), Some(0));
        assert_eq!(
            try_system_time_to_unix_ms(std::time::UNIX_EPOCH + Duration::from_millis(1234)),
            Some(1234)
        );
    }

    #[tokio::test]
    async fn stream_collectors_preserve_output_when_streams_stay_open() {
        let (stdout_tx, stdout_rx) = tokio::sync::mpsc::unbounded_channel::<String>();
        let (stderr_tx, stderr_rx) = tokio::sync::mpsc::unbounded_channel::<String>();
        let stdout_collector = StreamCollector::spawn(
            Some(tokio_stream::wrappers::UnboundedReceiverStream::new(
                stdout_rx,
            )),
            0,
        );
        let stderr_collector = StreamCollector::spawn(
            Some(tokio_stream::wrappers::UnboundedReceiverStream::new(
                stderr_rx,
            )),
            0,
        );

        stdout_tx.send("hello ".to_owned()).unwrap();
        stdout_tx.send("world\n".to_owned()).unwrap();
        stderr_tx.send("warn\n".to_owned()).unwrap();
        // Keep senders alive to simulate a background child holding stdout/stderr open.

        let started = tokio::time::Instant::now();
        let (stdout, stderr) = finish_stream_collectors(
            stdout_collector,
            stderr_collector,
            Duration::from_millis(40),
        )
        .await;
        let elapsed = started.elapsed();

        drop((stdout_tx, stderr_tx));
        assert_eq!(stdout.output, "hello world\n");
        assert!(!stdout.truncated);
        assert_eq!(stderr.output, "warn\n");
        assert!(!stderr.truncated);
        assert!(
            elapsed < Duration::from_millis(200),
            "collector should stop promptly after grace window, elapsed={elapsed:?}"
        );
    }

    #[tokio::test]
    async fn stream_collectors_stop_promptly_on_continuous_stream_and_zero_grace() {
        let (stdout_tx, stdout_rx) = tokio::sync::mpsc::unbounded_channel::<String>();
        let stdout_collector = StreamCollector::spawn(
            Some(tokio_stream::wrappers::UnboundedReceiverStream::new(
                stdout_rx,
            )),
            0,
        );
        let stderr_collector =
            StreamCollector::spawn(Some(tokio_stream::iter(vec!["err".to_owned()])), 0);

        stdout_tx.send("already-buffered".to_owned()).unwrap();
        // Yield once so the collector reads the buffered chunk before zero-grace stop.
        tokio::time::sleep(Duration::from_millis(10)).await;

        let started = tokio::time::Instant::now();
        let (stdout, stderr) =
            finish_stream_collectors(stdout_collector, stderr_collector, Duration::ZERO).await;
        let elapsed = started.elapsed();

        drop(stdout_tx);
        assert_eq!(stdout.output, "already-buffered");
        assert!(!stdout.truncated);
        assert_eq!(stderr.output, "err");
        assert!(!stderr.truncated);
        assert!(
            elapsed < Duration::from_millis(50),
            "zero grace should stop immediately, elapsed={elapsed:?}"
        );

        let flood_collector = StreamCollector::spawn(
            Some(tokio_stream::iter(std::iter::repeat_with(|| {
                "x".to_owned()
            }))),
            1024,
        );
        let empty_collector =
            StreamCollector::spawn(Option::<tokio_stream::Empty<String>>::None, 1024);
        let started = tokio::time::Instant::now();
        let (flood_out, empty_out) =
            finish_stream_collectors(flood_collector, empty_collector, Duration::from_millis(30))
                .await;
        let elapsed = started.elapsed();
        assert_eq!(flood_out.output.len(), 1024);
        assert!(flood_out.truncated);
        assert!(empty_out.output.is_empty());
        assert!(!empty_out.truncated);
        assert!(
            elapsed < Duration::from_millis(200),
            "flood stream must stop promptly when grace expires, elapsed={elapsed:?}"
        );
    }

    #[tokio::test]
    async fn stream_collectors_drain_ready_chunks_with_zero_grace_without_yielding() {
        let (stdout_tx, stdout_rx) = tokio::sync::mpsc::unbounded_channel::<String>();
        stdout_tx.send("chunk-1\n".to_owned()).unwrap();
        stdout_tx.send("chunk-2\n".to_owned()).unwrap();

        let stdout_collector = StreamCollector::spawn(
            Some(tokio_stream::wrappers::UnboundedReceiverStream::new(
                stdout_rx,
            )),
            0,
        );
        let empty_collector =
            StreamCollector::spawn(Option::<tokio_stream::Empty<String>>::None, 0);

        let (stdout, stderr) =
            finish_stream_collectors(stdout_collector, empty_collector, Duration::ZERO).await;

        drop(stdout_tx);
        assert_eq!(stdout.output, "chunk-1\nchunk-2\n");
        assert!(!stdout.truncated);
        assert!(stderr.output.is_empty());
        assert!(!stderr.truncated);
    }

    #[tokio::test]
    async fn stream_collector_enforces_memory_bound_and_utf8_boundaries() {
        let (tx, rx) = tokio::sync::mpsc::unbounded_channel::<String>();
        tx.send("你".to_owned()).unwrap();
        tx.send("好".to_owned()).unwrap();
        tx.send("a".to_owned()).unwrap();
        drop(tx);

        let collector = StreamCollector::spawn(
            Some(tokio_stream::wrappers::UnboundedReceiverStream::new(rx)),
            5,
        );
        let empty = StreamCollector::spawn(Option::<tokio_stream::Empty<String>>::None, 5);
        let (collected, _) =
            finish_stream_collectors(collector, empty, Duration::from_millis(50)).await;

        assert_eq!(collected.output, "你");
        assert!(collected.truncated);
        assert!(collected.output.len() <= 5);
    }

    #[tokio::test]
    async fn stream_collector_drains_past_tokio_coop_budget_without_premature_exit() {
        let (tx, rx) = tokio::sync::mpsc::unbounded_channel::<String>();
        let chunk_count = 200;
        for _ in 0..chunk_count {
            tx.send("a".to_owned()).unwrap();
        }
        // Keep sender alive so post-cancel drain must pull all buffered chunks
        // across Tokio's 128-poll coop budget before seeing Pending.
        let collector = StreamCollector::spawn(
            Some(tokio_stream::wrappers::UnboundedReceiverStream::new(rx)),
            0,
        );
        let empty = StreamCollector::spawn(Option::<tokio_stream::Empty<String>>::None, 0);

        let (collected, _) = finish_stream_collectors(collector, empty, Duration::ZERO).await;
        drop(tx);

        assert_eq!(collected.output.len(), chunk_count);
        assert!(!collected.truncated);
    }

    #[tokio::test]
    async fn stream_collector_marks_truncated_when_post_cancel_drain_hits_chunk_limit() {
        let (tx, rx) = tokio::sync::mpsc::unbounded_channel::<String>();
        for _ in 0..(POST_CANCEL_DRAIN_CHUNK_LIMIT + 10) {
            tx.send("a".to_owned()).unwrap();
        }
        let collector = StreamCollector::spawn(
            Some(tokio_stream::wrappers::UnboundedReceiverStream::new(rx)),
            0,
        );
        let empty = StreamCollector::spawn(Option::<tokio_stream::Empty<String>>::None, 0);

        let (collected, _) = finish_stream_collectors(collector, empty, Duration::ZERO).await;
        drop(tx);

        assert_eq!(collected.output.len(), POST_CANCEL_DRAIN_CHUNK_LIMIT);
        assert!(collected.truncated);
    }
}
