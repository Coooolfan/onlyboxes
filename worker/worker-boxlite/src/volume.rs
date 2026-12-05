use std::path::Path;
use std::sync::RwLock;

use serde::Deserialize;

use crate::config::Config;
use crate::proto::registryv1::PersistentVolumeConfig;

// Reconciliation must not release a lease between attach and Box creation.
pub(crate) static LIFECYCLE: tokio::sync::RwLock<()> = tokio::sync::RwLock::const_new(());
static CONFIG_DIR: RwLock<String> = RwLock::new(String::new());
const ROOT: &str = "/var/lib/onlyboxes/volumes";

#[derive(Clone, Deserialize)]
pub(crate) struct Lease {
    #[serde(rename = "ID")]
    pub id: String,
    #[serde(rename = "Key")]
    pub key: String,
    #[serde(rename = "Session")]
    pub session: String,
}

impl Lease {
    pub fn box_name(&self) -> String {
        format!("{}-pv-{}", self.session, self.id)
    }

    pub fn mount(&self) -> String {
        format!("{ROOT}/active/{}/data", self.key)
    }
}

#[derive(Debug, thiserror::Error)]
#[error("persistent volume is in use")]
pub(crate) struct InUse;

#[derive(Debug, thiserror::Error)]
#[error("no free Linux NBD device")]
pub(crate) struct NoNbdDevice;

pub(crate) fn is_valid_key(key: &str) -> bool {
    key.len() == 64
        && key
            .bytes()
            .all(|c| c.is_ascii_digit() || (b'a'..=b'f').contains(&c))
}

pub(crate) fn set_config_dir(dir: impl Into<String>) {
    if let Ok(mut guard) = CONFIG_DIR.write() {
        *guard = dir.into();
    }
}

#[cfg_attr(not(target_os = "linux"), allow(dead_code))]
fn config_dir() -> String {
    CONFIG_DIR
        .read()
        .map(|guard| guard.clone())
        .unwrap_or_default()
}

pub(crate) fn can_recover() -> bool {
    cfg!(target_os = "linux") && Path::new(ROOT).join("active").is_dir()
}

#[cfg(target_os = "linux")]
fn owner(cfg: &Config) -> String {
    use sha2::{Digest, Sha256};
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
mod imp {
    use std::io::Write;
    use std::os::unix::fs::{DirBuilderExt, PermissionsExt};
    use std::path::{Path, PathBuf};
    use std::process::Stdio;
    use std::sync::OnceLock;

    use anyhow::{bail, ensure, Context, Result};
    use serde::Serialize;
    use sha2::{Digest, Sha256};
    use tokio::io::AsyncWriteExt;

    use super::{
        can_recover, config_dir, owner, set_config_dir, Config, InUse, Lease, NoNbdDevice,
        PersistentVolumeConfig, ROOT,
    };

    const EXIT_IN_USE: i32 = 10;
    const EXIT_NO_NBD_DEVICE: i32 = 11;

    fn helper_path() -> Result<&'static Path> {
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
            let mut tmp = tempfile::NamedTempFile::new_in(&dir)?;
            tmp.write_all(bytes)?;
            tmp.as_file()
                .set_permissions(std::fs::Permissions::from_mode(0o700))?;
            if let Err(err) = tmp.persist(&path) {
                if !path.is_file() {
                    return Err(err.error.into());
                }
            }
        }
        Ok(HELPER.get_or_init(|| path))
    }

    fn map_output(output: std::process::Output) -> Result<Vec<u8>> {
        if output.status.success() {
            return Ok(output.stdout);
        }
        match output.status.code() {
            Some(EXIT_IN_USE) => Err(InUse.into()),
            Some(EXIT_NO_NBD_DEVICE) => Err(NoNbdDevice.into()),
            _ => bail!("{}", String::from_utf8_lossy(&output.stderr).trim()),
        }
    }

    async fn run_helper(args: &[&str], stdin_data: Option<&[u8]>) -> Result<Vec<u8>> {
        let helper = tokio::task::spawn_blocking(helper_path).await??;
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

    pub(crate) fn validate_host() -> Result<()> {
        let helper = helper_path()?;
        let output = std::process::Command::new(helper)
            .arg("validate-host")
            .output()?;
        map_output(output).map(|_| ())
    }

    pub(crate) async fn configure(settings: PersistentVolumeConfig) -> Result<()> {
        #[derive(Serialize)]
        struct Payload {
            endpoint: String,
            bucket: String,
            access_key_id: String,
            secret_access_key: String,
            size: String,
            region: String,
            prefix: String,
        }
        let body = serde_json::to_vec(&Payload {
            endpoint: settings.endpoint,
            bucket: settings.bucket,
            access_key_id: settings.access_key_id,
            secret_access_key: settings.secret_access_key,
            size: settings.size,
            region: settings.region,
            prefix: settings.prefix,
        })?;
        let out = run_helper(&["install-config"], Some(&body)).await?;
        let dir = String::from_utf8(out)?.trim().to_owned();
        ensure!(!dir.is_empty(), "empty volume configuration path");
        set_config_dir(dir);
        Ok(())
    }

    pub(crate) async fn verify_backend(expected: &str) -> Result<()> {
        if expected.is_empty() {
            return Ok(());
        }
        let dir = config_dir();
        ensure!(
            !dir.is_empty(),
            "persistent volume storage is not configured"
        );
        run_helper(&["verify-backend", &dir, expected], None)
            .await
            .map(|_| ())
    }

    pub(crate) async fn manage(payload: &[u8], deadline_unix_ms: i64) -> Result<Vec<u8>> {
        let dir = config_dir();
        ensure!(
            !dir.is_empty(),
            "persistent volume storage is not configured"
        );
        let deadline = deadline_unix_ms.to_string();
        run_helper(&["manage", &dir, &deadline], Some(payload)).await
    }

    pub(crate) async fn attach(
        cfg: &Config,
        name: &str,
        key: &str,
        deadline_unix_ms: i64,
    ) -> Result<Lease> {
        let dir = config_dir();
        ensure!(
            !dir.is_empty(),
            "persistent volume storage is not configured"
        );
        let worker = owner(cfg);
        let name = name.to_owned();
        let key = key.to_owned();
        let deadline = deadline_unix_ms.to_string();
        let (tx, rx) = tokio::sync::oneshot::channel();
        tokio::spawn(async move {
            let result = async {
                let out =
                    run_helper(&["attach", &key, &dir, &worker, &name, &deadline], None).await?;
                Ok::<Lease, anyhow::Error>(serde_json::from_slice(&out)?)
            }
            .await;
            if let Err(Ok(orphan)) = tx.send(result) {
                if let Err(err) = release(&orphan.id).await {
                    tracing::warn!(%err, lease = %orphan.id, "orphan volume release pending");
                }
            }
        });
        rx.await.context("volume attach task stopped")?
    }

    pub(crate) async fn owned(cfg: &Config) -> Result<Vec<Lease>> {
        if !can_recover() {
            return Ok(Vec::new());
        }
        let out = run_helper(&["owned", &owner(cfg)], None).await?;
        Ok(serde_json::from_slice(&out)?)
    }

    pub(crate) async fn verify(lease: &Lease) -> Result<()> {
        run_helper(&["verify", &lease.id, "0"], None)
            .await
            .map(|_| ())
    }

    pub(crate) async fn release(id: &str) -> Result<()> {
        run_helper(&["release", id, "0"], None).await.map(|_| ())
    }
}

#[cfg(not(target_os = "linux"))]
mod imp {
    use anyhow::{bail, Result};

    use super::{Config, Lease, PersistentVolumeConfig};

    pub(crate) fn validate_host() -> Result<()> {
        bail!("persistent volumes require a Linux amd64 or arm64 Worker")
    }

    pub(crate) async fn configure(_: PersistentVolumeConfig) -> Result<()> {
        bail!("persistent volumes require a Linux amd64 or arm64 Worker")
    }

    pub(crate) async fn verify_backend(expected: &str) -> Result<()> {
        if expected.is_empty() {
            return Ok(());
        }
        bail!("persistent storage requires Linux")
    }

    pub(crate) async fn manage(_: &[u8], _: i64) -> Result<Vec<u8>> {
        bail!("persistent storage requires Linux")
    }

    pub(crate) async fn attach(_: &Config, _: &str, _: &str, _: i64) -> Result<Lease> {
        bail!("persistent storage requires Linux")
    }

    pub(crate) async fn owned(_: &Config) -> Result<Vec<Lease>> {
        Ok(Vec::new())
    }

    pub(crate) async fn verify(_: &Lease) -> Result<()> {
        bail!("persistent storage requires Linux")
    }

    pub(crate) async fn release(_: &str) -> Result<()> {
        bail!("persistent storage requires Linux")
    }
}

pub(crate) use imp::{
    attach, configure, manage, owned, release, validate_host, verify, verify_backend,
};
