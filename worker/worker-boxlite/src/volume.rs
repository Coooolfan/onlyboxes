use std::path::Path;
use std::process::Stdio;
use std::sync::RwLock;

use serde::Deserialize;
use sha2::{Digest, Sha256};
use tokio::io::AsyncWriteExt;

use crate::config::Config;
use crate::proto::registryv1::PersistentVolumeConfig;

// Reconciliation must not release a lease between attach and Box creation.
pub(crate) static LIFECYCLE: tokio::sync::RwLock<()> = tokio::sync::RwLock::const_new(());
static CONFIG: RwLock<InstalledConfig> = RwLock::new(InstalledConfig {
    dir: String::new(),
    backend: String::new(),
});

const ROOT: &str = "/var/lib/onlyboxes/volumes";
const EXIT_IN_USE: i32 = 10;
const EXIT_NO_NBD_DEVICE: i32 = 11;

#[derive(Clone, Default, Deserialize)]
struct InstalledConfig {
    dir: String,
    backend: String,
}

#[derive(Clone, Deserialize)]
pub(crate) struct Lease {
    #[serde(rename = "ID")]
    pub id: String,
    #[serde(rename = "Key")]
    pub key: String,
    #[serde(rename = "Session")]
    pub session: String,
    #[serde(rename = "Mount")]
    pub mount: String,
}

impl Lease {
    pub fn box_name(&self) -> String {
        format!("{}-pv-{}", self.session, self.id)
    }
}

#[derive(Debug, thiserror::Error)]
pub(crate) enum VolumeError {
    #[error("persistent volume is in use")]
    InUse,
    #[error("no free Linux NBD device")]
    NoNbdDevice,
    #[error("{0}")]
    Message(String),
}

impl From<std::io::Error> for VolumeError {
    fn from(err: std::io::Error) -> Self {
        Self::Message(err.to_string())
    }
}

impl From<serde_json::Error> for VolumeError {
    fn from(err: serde_json::Error) -> Self {
        Self::Message(err.to_string())
    }
}

pub(crate) fn is_valid_key(key: &str) -> bool {
    key.len() == 64
        && key
            .bytes()
            .all(|c| c.is_ascii_digit() || (b'a'..=b'f').contains(&c))
}

pub(crate) fn clear_config() {
    if let Ok(mut guard) = CONFIG.write() {
        *guard = InstalledConfig::default();
    }
}

#[cfg(all(test, target_os = "linux"))]
pub(crate) fn set_test_config_dir(dir: impl Into<String>) {
    if let Ok(mut guard) = CONFIG.write() {
        guard.dir = dir.into();
    }
}

fn installed_config() -> InstalledConfig {
    CONFIG.read().map(|guard| guard.clone()).unwrap_or_default()
}

fn require_config_dir() -> Result<String, VolumeError> {
    let dir = installed_config().dir;
    if dir.is_empty() {
        return Err(VolumeError::Message(
            "persistent volume storage is not configured".into(),
        ));
    }
    Ok(dir)
}

pub(crate) fn can_recover() -> bool {
    cfg!(target_os = "linux") && Path::new(ROOT).join("active").is_dir()
}

fn owner(cfg: &Config) -> String {
    let mut hash = Sha256::new();
    hash.update(cfg.worker_id.as_bytes());
    hash.update([0]);
    let home = if cfg.boxlite_home.trim().is_empty() {
        boxlite::BoxliteOptions::default().home_dir
    } else {
        cfg.boxlite_home.trim().into()
    };
    hash.update(
        std::path::absolute(&home)
            .unwrap_or(home)
            .as_os_str()
            .as_encoded_bytes(),
    );
    format!("boxlite:{:x}", hash.finalize())
}

#[cfg(target_os = "linux")]
fn helper_path() -> Result<&'static Path, VolumeError> {
    use std::io::Write;
    use std::os::unix::fs::{DirBuilderExt, OpenOptionsExt, PermissionsExt};
    use std::path::PathBuf;
    use std::sync::OnceLock;

    static HELPER: OnceLock<PathBuf> = OnceLock::new();
    if let Some(path) = HELPER.get() {
        return Ok(path);
    }
    let bytes = include_bytes!(concat!(env!("OUT_DIR"), "/onlyboxes-volume"));
    let dir = Path::new(ROOT).join("runtime");
    std::fs::DirBuilder::new()
        .recursive(true)
        .mode(0o700)
        .create(&dir)?;
    let path = dir.join(format!("onlyboxes-volume-{:x}", Sha256::digest(bytes)));
    if !path.is_file() {
        let tmp = dir.join(format!(".tmp-{}", uuid::Uuid::new_v4()));
        let write_and_rename = || -> std::io::Result<()> {
            let mut file = std::fs::OpenOptions::new()
                .write(true)
                .create_new(true)
                .mode(0o700)
                .open(&tmp)?;
            file.write_all(bytes)?;
            file.set_permissions(std::fs::Permissions::from_mode(0o700))?;
            drop(file);
            std::fs::rename(&tmp, &path)
        };
        if let Err(err) = write_and_rename() {
            let _ = std::fs::remove_file(&tmp);
            if !path.is_file() {
                return Err(err.into());
            }
        }
    }
    Ok(HELPER.get_or_init(|| path))
}

#[cfg(not(target_os = "linux"))]
fn helper_path() -> Result<&'static Path, VolumeError> {
    Err(VolumeError::Message(
        "persistent volumes require a Linux amd64 or arm64 Worker".into(),
    ))
}

fn map_output(output: std::process::Output) -> Result<Vec<u8>, VolumeError> {
    if output.status.success() {
        return Ok(output.stdout);
    }
    match output.status.code() {
        Some(EXIT_IN_USE) => Err(VolumeError::InUse),
        Some(EXIT_NO_NBD_DEVICE) => Err(VolumeError::NoNbdDevice),
        _ => Err(VolumeError::Message(
            String::from_utf8_lossy(&output.stderr).trim().to_owned(),
        )),
    }
}

async fn run_helper(args: &[&str], stdin_data: Option<&[u8]>) -> Result<Vec<u8>, VolumeError> {
    let helper = tokio::task::spawn_blocking(helper_path)
        .await
        .map_err(|err| VolumeError::Message(err.to_string()))??;
    let mut cmd = tokio::process::Command::new(helper);
    cmd.args(args)
        .stdin(if stdin_data.is_some() {
            Stdio::piped()
        } else {
            Stdio::null()
        })
        .stdout(Stdio::piped())
        .stderr(Stdio::piped());
    let mut child = cmd.spawn()?;
    if let Some(data) = stdin_data {
        if let Some(mut stdin) = child.stdin.take() {
            let _ = stdin.write_all(data).await;
        }
    }
    map_output(child.wait_with_output().await?)
}

pub(crate) fn validate_host() -> Result<(), VolumeError> {
    let helper = helper_path()?;
    let output = std::process::Command::new(helper)
        .arg("validate-host")
        .output()?;
    map_output(output).map(|_| ())
}

pub(crate) async fn configure(settings: PersistentVolumeConfig) -> Result<(), VolumeError> {
    let body = prost::Message::encode_to_vec(&settings);
    let out = run_helper(&["install-config"], Some(&body)).await?;
    let installed: InstalledConfig = serde_json::from_slice(&out)?;
    if installed.dir.is_empty() || installed.backend.is_empty() {
        return Err(VolumeError::Message(
            "empty volume configuration path".into(),
        ));
    }
    if let Ok(mut guard) = CONFIG.write() {
        *guard = installed;
    }
    Ok(())
}

pub(crate) fn verify_backend(expected: &str) -> Result<(), VolumeError> {
    if expected.is_empty() {
        return Ok(());
    }
    let cfg = installed_config();
    if cfg.dir.is_empty() || cfg.backend != expected {
        return Err(VolumeError::Message(
            "volume storage configuration differs from the registered backend".into(),
        ));
    }
    Ok(())
}

pub(crate) async fn manage(payload: &[u8], deadline_unix_ms: i64) -> Result<Vec<u8>, VolumeError> {
    let dir = require_config_dir()?;
    let deadline = deadline_unix_ms.to_string();
    run_helper(&["manage", &dir, &deadline], Some(payload)).await
}

pub(crate) async fn attach(
    cfg: &Config,
    name: &str,
    key: &str,
    deadline_unix_ms: i64,
) -> Result<Lease, VolumeError> {
    let dir = require_config_dir()?;
    let worker = owner(cfg);
    let name = name.to_owned();
    let key = key.to_owned();
    let deadline = deadline_unix_ms.to_string();
    let (tx, rx) = tokio::sync::oneshot::channel();
    tokio::spawn(async move {
        let result = async {
            let out = run_helper(&["attach", &key, &dir, &worker, &name, &deadline], None).await?;
            Ok::<Lease, VolumeError>(serde_json::from_slice(&out)?)
        }
        .await;
        if let Err(Ok(orphan)) = tx.send(result) {
            if let Err(err) = release(&orphan.id).await {
                tracing::warn!(%err, lease = %orphan.id, "orphan volume release pending");
            }
        }
    });
    rx.await
        .map_err(|_| VolumeError::Message("volume attach task stopped".into()))?
}

pub(crate) async fn owned(cfg: &Config) -> Result<Vec<Lease>, VolumeError> {
    if !can_recover() {
        return Ok(Vec::new());
    }
    let out = run_helper(&["owned", &owner(cfg)], None).await?;
    Ok(serde_json::from_slice(&out)?)
}

pub(crate) async fn verify(lease: &Lease) -> Result<(), VolumeError> {
    run_helper(&["verify", &lease.id, "0"], None)
        .await
        .map(|_| ())
}

pub(crate) async fn release(id: &str) -> Result<(), VolumeError> {
    run_helper(&["release", id, "0"], None).await.map(|_| ())
}
