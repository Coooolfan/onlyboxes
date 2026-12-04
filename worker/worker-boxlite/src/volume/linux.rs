mod config;
mod s3;
mod supervisor;
mod tools;

use std::fs::{self, File, OpenOptions};
use std::io::{self, Write};
use std::os::fd::{AsRawFd, FromRawFd};
use std::os::unix::fs::{DirBuilderExt, OpenOptionsExt, PermissionsExt};
use std::os::unix::net::UnixListener;
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use anyhow::{anyhow, bail, ensure, Context, Result};
use serde::{Deserialize, Serialize};
use tokio::io::{AsyncBufReadExt, AsyncWriteExt, BufReader};
use tokio::net::UnixStream;
use uuid::Uuid;

use super::{InUse, Lease, LifecycleRequest, LifecycleResult, NoNbdDevice, Operation, ROOT};
use crate::proto::registryv1::PersistentVolumeConfig;
use config::Settings;
use s3::{Store, MOUNT_TOKEN};

const SUPERVISOR_MODE: &str = "--internal-volume-supervisor";
const PROVISIONER: &str = "boxlite-provision";
const CLEANUP_TIMEOUT_MS: i64 = 5 * 60 * 1000;
const CONTROL_FD: libc::c_int = 3;

#[derive(Clone, Copy, Deserialize, Serialize)]
#[serde(rename_all = "snake_case")]
enum MountMode {
    Attach,
    Format,
    Adopt,
}

#[derive(Deserialize, Serialize)]
#[serde(tag = "operation", rename_all = "snake_case")]
enum Command {
    Mount { mode: MountMode, deadline: i64 },
    Verify,
    Release,
}

#[derive(Default, Deserialize, Serialize)]
struct Reply {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    error: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    size_bytes: Option<u64>,
    #[serde(default)]
    no_nbd_device: bool,
}

fn now_ms() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_millis() as i64
}

fn remaining(deadline: i64) -> Result<Duration> {
    let ms = deadline.saturating_sub(now_ms());
    ensure!(ms > 0, "volume operation deadline exceeded");
    Ok(Duration::from_millis(ms as u64))
}

fn cleanup_deadline() -> i64 {
    now_ms() + CLEANUP_TIMEOUT_MS
}

fn operation_deadline(deadline: i64) -> i64 {
    if deadline > 0 {
        deadline
    } else {
        cleanup_deadline()
    }
}

fn valid_key(key: &str) -> bool {
    key.len() == 64
        && key
            .bytes()
            .all(|c| c.is_ascii_digit() || (b'a'..=b'f').contains(&c))
}

fn validate_key(key: &str) -> Result<()> {
    ensure!(valid_key(key), "invalid volume key");
    Ok(())
}

fn active_root() -> PathBuf {
    Path::new(ROOT).join("active")
}

fn lease_dir(key: &str) -> PathBuf {
    active_root().join(key)
}

fn control_path(id: &str, extension: &str) -> PathBuf {
    Path::new(ROOT)
        .join("control")
        .join(format!("{id}.{extension}"))
}

fn private_dir(dir: &Path) -> Result<()> {
    fs::DirBuilder::new()
        .recursive(true)
        .mode(0o700)
        .create(dir)?;
    let meta = fs::symlink_metadata(dir)?;
    ensure!(
        meta.is_dir() && meta.permissions().mode() & 0o077 == 0,
        "volume directory must be private: {}",
        dir.display()
    );
    Ok(())
}

fn write_private(path: &Path, data: &[u8]) -> Result<()> {
    OpenOptions::new()
        .create_new(true)
        .write(true)
        .mode(0o600)
        .open(path)?
        .write_all(data)?;
    Ok(())
}

fn try_lock(path: &Path) -> Result<Option<File>> {
    let lock = OpenOptions::new()
        .create(true)
        .truncate(false)
        .read(true)
        .write(true)
        .mode(0o600)
        .open(path)?;
    // The open file holds the advisory lock until it is dropped.
    if unsafe { libc::flock(lock.as_raw_fd(), libc::LOCK_EX | libc::LOCK_NB) } == 0 {
        return Ok(Some(lock));
    }
    let err = io::Error::last_os_error();
    if err.kind() == io::ErrorKind::WouldBlock {
        return Ok(None);
    }
    Err(err.into())
}

fn read_lease(key: &str) -> Result<Lease> {
    validate_key(key)?;
    let lease: Lease = serde_json::from_slice(&fs::read(lease_dir(key).join("lease.json"))?)?;
    ensure!(key == lease.key, "volume lease key mismatch");
    Ok(lease)
}

fn active_leases() -> Result<Vec<Lease>> {
    let entries = match fs::read_dir(active_root()) {
        Ok(entries) => entries,
        Err(err) if err.kind() == io::ErrorKind::NotFound => return Ok(Vec::new()),
        Err(err) => return Err(err.into()),
    };
    let mut leases = Vec::new();
    for entry in entries {
        if let Some(key) = entry?.file_name().to_str().filter(|key| valid_key(key)) {
            match read_lease(key) {
                Ok(lease) => leases.push(lease),
                Err(err) if missing(&err) => {
                    // The reservation may still be in the process of being published.
                }
                Err(err) => return Err(err),
            }
        }
    }
    Ok(leases)
}

pub(super) fn owned(worker: &str) -> Result<Vec<Lease>> {
    if !super::can_recover() {
        return Ok(Vec::new());
    }
    Ok(active_leases()?
        .into_iter()
        .filter(|lease| lease.worker == worker)
        .collect())
}

fn missing(err: &anyhow::Error) -> bool {
    err.downcast_ref::<io::Error>()
        .is_some_and(|err| err.kind() == io::ErrorKind::NotFound)
}

pub(crate) fn validate_host() -> Result<()> {
    ensure!(
        unsafe { libc::geteuid() } == 0,
        "persistent volumes require running the Worker as root"
    );
    let status = fs::read_to_string("/proc/thread-self/status")
        .context("read effective Linux capabilities")?;
    let effective = status
        .lines()
        .find_map(|line| line.strip_prefix("CapEff:"))
        .context("missing CapEff in thread status")?;
    let mask =
        u64::from_str_radix(effective.trim(), 16).context("parse effective Linux capabilities")?;
    ensure!(
        mask & (1 << 21) != 0,
        "persistent volumes require effective CAP_SYS_ADMIN"
    );
    Ok(())
}

pub(crate) async fn configure(settings: PersistentVolumeConfig) -> Result<String> {
    tokio::task::spawn_blocking(move || Settings::from_proto(settings)?.install()).await?
}

pub(crate) fn verify_backend(config: &str, expected: &str) -> Result<()> {
    Settings::read(Path::new(config))?.verify_backend(expected)
}

pub(crate) async fn verify(lease: &Lease) -> Result<()> {
    request(&lease.id, &Command::Verify, cleanup_deadline()).await?;
    Ok(())
}

pub(crate) async fn release(id: &str) -> Result<()> {
    release_before(id, cleanup_deadline()).await
}

async fn release_before(id: &str, deadline: i64) -> Result<()> {
    match request(id, &Command::Release, deadline).await {
        Ok(_) => Ok(()),
        Err(err) if missing(&err) && !active_leases()?.iter().any(|lease| lease.id == id) => Ok(()),
        Err(err) => Err(err),
    }
}

async fn request(id: &str, command: &Command, deadline: i64) -> Result<Reply> {
    Uuid::parse_str(id).context("invalid volume lease ID")?;
    let mut payload = serde_json::to_vec(command)?;
    payload.push(b'\n');
    tokio::time::timeout(remaining(deadline)?, async {
        let mut stream = UnixStream::connect(control_path(id, "sock")).await?;
        stream.write_all(&payload).await?;
        let mut response = String::new();
        BufReader::new(stream).read_line(&mut response).await?;
        let reply: Reply = serde_json::from_str(&response)?;
        if reply.no_nbd_device {
            return Err(NoNbdDevice.into());
        }
        if let Some(err) = &reply.error {
            bail!("{err}");
        }
        Ok(reply)
    })
    .await
    .context("volume supervisor deadline exceeded")?
}

// The detached operation owns its mount until the caller accepts the lease.
pub(super) async fn attach(
    worker: &str,
    config: &str,
    name: &str,
    key: &str,
    deadline: i64,
) -> Result<Lease> {
    let deadline = operation_deadline(deadline);
    remaining(deadline)?;
    validate_key(key)?;
    let lease = new_lease(worker, config, name, key);
    let (tx, rx) = tokio::sync::oneshot::channel();
    tokio::spawn(async move {
        let result = mount(&lease, MountMode::Attach, deadline)
            .await
            .map(|_| lease.clone());
        if let Err(Ok(orphan)) = tx.send(result) {
            if let Err(err) = release(&orphan.id).await {
                tracing::warn!(%err, lease = %orphan.id, "orphan volume release pending");
            }
        }
    });
    rx.await.context("volume mount task stopped")?
}

fn new_lease(worker: &str, config: &str, session: &str, key: &str) -> Lease {
    Lease {
        id: Uuid::new_v4().to_string(),
        key: key.into(),
        session: session.into(),
        worker: worker.into(),
        config: config.into(),
    }
}

async fn mount(lease: &Lease, mode: MountMode, deadline: i64) -> Result<Reply> {
    // Unpack before reserving a volume and recheck the deadline before starting I/O.
    tokio::task::spawn_blocking(tools::runtime).await??;
    remaining(deadline)?;
    spawn_supervisor(lease, deadline)?;
    let result = request(&lease.id, &Command::Mount { mode, deadline }, deadline).await;
    if let Err(err) = &result {
        if let Err(cleanup) = release(&lease.id).await {
            return Err(anyhow!("{err:#}; volume release pending: {cleanup:#}"));
        }
    }
    result
}

fn spawn_supervisor(lease: &Lease, deadline: i64) -> Result<()> {
    private_dir(&active_root())?;
    private_dir(&Path::new(ROOT).join("control"))?;
    let dir = lease_dir(&lease.key);
    match fs::DirBuilder::new().mode(0o700).create(&dir) {
        Ok(()) => {}
        Err(err) if err.kind() == io::ErrorKind::AlreadyExists => return Err(InUse.into()),
        Err(err) => return Err(err.into()),
    }
    let socket = control_path(&lease.id, "sock");
    let result = (|| {
        write_private(&dir.join("lease.json"), &serde_json::to_vec(lease)?)?;
        let listener = UnixListener::bind(&socket)?;
        let fd = listener.as_raw_fd();
        let log = OpenOptions::new()
            .create_new(true)
            .append(true)
            .mode(0o600)
            .open(dir.join("storage.log"))?;
        let mut command = tokio::process::Command::new(supervisor_executable()?);
        command
            .args([SUPERVISOR_MODE, &lease.key, &lease.id])
            .stdin(Stdio::null())
            .stdout(log.try_clone()?)
            .stderr(log);
        // The supervisor outlives the worker. The listener is owned by this
        // call until exec inherits it at the reserved control descriptor.
        unsafe {
            command.pre_exec(move || {
                if libc::setsid() == -1
                    || (if fd == CONTROL_FD {
                        libc::fcntl(fd, libc::F_SETFD, 0)
                    } else {
                        libc::dup2(fd, CONTROL_FD)
                    }) == -1
                {
                    return Err(io::Error::last_os_error());
                }
                Ok(())
            });
        }
        remaining(deadline)?;
        let mut child = command.spawn()?;
        tokio::spawn(async move {
            let _ = child.wait().await;
        });
        Ok(())
    })();
    if result.is_err() {
        let _ = fs::remove_file(socket);
        let _ = fs::remove_dir_all(dir);
    }
    result
}

fn supervisor_executable() -> io::Result<PathBuf> {
    #[cfg(test)]
    if let Some(path) = std::env::var_os("ONLYBOXES_TEST_VOLUME_WORKER_BINARY") {
        return Ok(PathBuf::from(path));
    }
    std::env::current_exe()
}

pub(crate) fn run_supervisor_command() -> Option<Result<()>> {
    let mut args = std::env::args_os().skip(1);
    if args.next().as_deref() != Some(std::ffi::OsStr::new(SUPERVISOR_MODE)) {
        return None;
    }
    Some((|| {
        let key = args
            .next()
            .and_then(|arg| arg.into_string().ok())
            .context("missing volume key")?;
        let id = args
            .next()
            .and_then(|arg| arg.into_string().ok())
            .context("missing volume lease ID")?;
        ensure!(args.next().is_none(), "unexpected supervisor argument");
        Uuid::parse_str(&id)?;
        let lease = read_lease(&key)?;
        ensure!(lease.id == id, "volume lease changed");
        // Spawn passes its listening Unix socket here. Validate that the
        // descriptor is open before transferring ownership to UnixListener.
        if unsafe { libc::fcntl(CONTROL_FD, libc::F_SETFD, libc::FD_CLOEXEC) } == -1 {
            return Err(io::Error::last_os_error()).context("missing volume supervisor listener");
        }
        let listener = unsafe { UnixListener::from_raw_fd(CONTROL_FD) };
        supervisor::serve(lease, listener)
    })())
}

pub(crate) async fn manage(
    config: &str,
    req: LifecycleRequest,
    deadline: i64,
) -> Result<LifecycleResult> {
    let deadline = operation_deadline(deadline);
    remaining(deadline)?;
    validate_key(&req.key)?;
    let settings = Settings::read(Path::new(config))?;
    settings.verify_backend(&req.backend)?;
    if req.not_before_unix_ms > now_ms() {
        return Err(InUse.into());
    }
    let store = Store::new(&settings)?;
    let prefix = settings.object_prefix(&req.key);
    if req.operation == Operation::Check {
        check_idle(&store, &req.key, &prefix, deadline).await?;
        return Ok(LifecycleResult::default());
    }

    // The same host-side operation lock is used by Docker.
    let locks = Path::new(ROOT).join("operations");
    private_dir(&locks)?;
    let _lock = try_lock(&locks.join(&req.key[..2]))?.ok_or(InUse)?;
    remaining(deadline)?;
    if req.operation == Operation::Create {
        if let Ok(lease) = read_lease(&req.key) {
            if lease.worker == PROVISIONER {
                release_before(&lease.id, deadline).await?;
            }
        }
    }
    check_idle(&store, &req.key, &prefix, deadline).await?;
    if req.operation == Operation::Delete {
        store.delete(&prefix, deadline).await?;
        return Ok(LifecycleResult::default());
    }

    let keys = store.list(&prefix, 1, deadline).await?;
    let mode = if keys.is_empty() {
        MountMode::Format
    } else {
        MountMode::Adopt
    };
    let lease = new_lease(PROVISIONER, config, "", &req.key);
    let mounted = mount(&lease, mode, deadline).await?;
    release(&lease.id).await?;
    Ok(LifecycleResult {
        size_bytes: Some(
            mounted
                .size_bytes
                .context("missing provisioned volume size")?,
        ),
        backend: Some(settings.backend()),
    })
}

async fn check_idle(store: &Store<'_>, key: &str, prefix: &str, deadline: i64) -> Result<()> {
    match fs::metadata(lease_dir(key)) {
        Ok(_) => return Err(InUse.into()),
        Err(err) if err.kind() == io::ErrorKind::NotFound => {}
        Err(err) => return Err(err.into()),
    }
    let token = format!("{prefix}{MOUNT_TOKEN}");
    if store
        .list(&token, 1, deadline)
        .await?
        .iter()
        .any(|key| key == &token)
    {
        return Err(InUse.into());
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use sha2::{Digest, Sha256};

    #[tokio::test]
    #[ignore = "requires Linux NBD, mount privileges, an S3 test bucket and a built Worker"]
    async fn persistent_volume_storage_lifecycle() -> Result<()> {
        let config = crate::volume::install_test_config().await?;
        let key = format!("{:x}", Sha256::digest(Uuid::new_v4().as_bytes()));
        let operation = |operation, backend: &str| LifecycleRequest {
            operation,
            key: key.clone(),
            backend: backend.into(),
            not_before_unix_ms: 0,
        };
        let created = manage(
            &config,
            operation(Operation::Create, ""),
            cleanup_deadline(),
        )
        .await?;
        assert_eq!(created.size_bytes, Some(64 * 1024 * 1024));
        let backend = created.backend.context("missing volume backend")?;
        verify_backend(&config, &backend)?;

        let lease = attach("test-first", &config, "first", &key, 0).await?;
        let mounted = async {
            assert!(owned("test-first")?
                .iter()
                .any(|entry| entry.id == lease.id));
            verify(&lease).await?;
            fs::write(Path::new(&lease.mount()).join("marker"), b"persisted")?;
            for op in [Operation::Check, Operation::Delete] {
                let err = manage(&config, operation(op, &backend), cleanup_deadline())
                    .await
                    .err();
                assert!(err.is_some_and(|err| err.is::<InUse>()));
            }
            Ok::<_, anyhow::Error>(())
        }
        .await;
        release(&lease.id).await?;
        mounted?;
        release(&lease.id).await?;

        let mut settings = Settings::read(Path::new(&config))?;
        settings.size = "1G".into();
        let config = settings.install()?;
        let adopted = manage(
            &config,
            operation(Operation::Create, &backend),
            cleanup_deadline(),
        )
        .await?;
        assert_eq!(adopted.size_bytes, created.size_bytes);
        let second = attach("test-second", &config, "second", &key, cleanup_deadline()).await?;
        let data = fs::read(Path::new(&second.mount()).join("marker"));
        release(&second.id).await?;
        assert_eq!(data?, b"persisted");
        manage(
            &config,
            operation(Operation::Delete, &backend),
            cleanup_deadline(),
        )
        .await?;
        assert!(Store::new(&settings)?
            .list(&settings.object_prefix(&key), 1, cleanup_deadline())
            .await?
            .is_empty());
        ensure!(
            !lease_dir(&key).exists(),
            "volume reservation was not released"
        );

        let new_key = format!("{:x}", Sha256::digest(Uuid::new_v4().as_bytes()));
        let created = manage(
            &config,
            LifecycleRequest {
                key: new_key.clone(),
                ..operation(Operation::Create, "")
            },
            cleanup_deadline(),
        )
        .await?;
        manage(
            &config,
            LifecycleRequest {
                key: new_key,
                ..operation(Operation::Delete, &backend)
            },
            cleanup_deadline(),
        )
        .await?;
        assert_eq!(created.size_bytes, Some(1024 * 1024 * 1024));
        Ok(())
    }
}
