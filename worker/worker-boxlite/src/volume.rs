#[cfg(target_os = "linux")]
mod linux;
#[cfg(not(target_os = "linux"))]
#[path = "volume/unsupported.rs"]
mod linux;

use serde::{Deserialize, Serialize};
use std::path::Path;

#[cfg(target_os = "linux")]
pub(crate) use linux::run_supervisor_command;
pub(crate) use linux::{configure, manage, release, validate_host, verify, verify_backend};

use crate::config::Config;

// Reconciliation must not release a lease between attach and Box creation.
pub(crate) static LIFECYCLE: tokio::sync::RwLock<()> = tokio::sync::RwLock::const_new(());
const ROOT: &str = "/var/lib/onlyboxes/volumes";

pub(crate) const fn supported() -> bool {
    cfg!(target_os = "linux")
}

pub(crate) fn can_recover() -> bool {
    supported() && Path::new(ROOT).join("active").is_dir()
}

// Both Workers use the same active directory to reserve a volume on the host.
#[derive(Clone, Deserialize, Serialize)]
#[serde(rename_all = "PascalCase")]
pub(crate) struct Lease {
    #[serde(rename = "ID")]
    pub id: String,
    pub key: String,
    pub session: String,
    worker: String,
    config: String,
}

impl Lease {
    pub fn box_name(&self) -> String {
        format!("{}-pv-{}", self.session, self.id)
    }

    pub fn mount(&self) -> String {
        format!("{ROOT}/active/{}/data", self.key)
    }
}

#[derive(Deserialize)]
#[cfg_attr(not(target_os = "linux"), allow(dead_code))]
pub(crate) struct LifecycleRequest {
    operation: Operation,
    key: String,
    #[serde(default)]
    backend: String,
    #[serde(default)]
    not_before_unix_ms: i64,
}

impl LifecycleRequest {
    pub(crate) fn is_check(&self) -> bool {
        self.operation == Operation::Check
    }
}

#[derive(Clone, Copy, PartialEq, Deserialize)]
#[serde(rename_all = "lowercase")]
enum Operation {
    Create,
    Check,
    Delete,
}

#[derive(Default, Serialize)]
pub(crate) struct LifecycleResult {
    #[serde(skip_serializing_if = "Option::is_none")]
    size_bytes: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    backend: Option<String>,
}

#[derive(Debug, thiserror::Error)]
#[error("persistent volume is in use")]
pub(crate) struct InUse;

#[derive(Debug, thiserror::Error)]
#[error("no free Linux NBD device")]
pub(crate) struct NoNbdDevice;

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

pub(crate) async fn attach(
    cfg: &Config,
    volume_config_dir: &str,
    name: &str,
    key: &str,
    deadline_unix_ms: i64,
) -> Result<Lease, String> {
    linux::attach(&owner(cfg), volume_config_dir, name, key, deadline_unix_ms)
        .await
        .map_err(|err| err.to_string())
}

pub(crate) async fn owned(cfg: &Config) -> Result<Vec<Lease>, String> {
    linux::owned(&owner(cfg)).map_err(|err| err.to_string())
}

#[cfg(all(test, target_os = "linux"))]
pub(crate) async fn install_test_config() -> anyhow::Result<String> {
    use crate::proto::registryv1::PersistentVolumeConfig;
    let fixture = std::env::var("ONLYBOXES_TEST_VOLUME_CONFIG_DIR")?;
    let read = |name| -> anyhow::Result<String> {
        Ok(std::fs::read_to_string(Path::new(&fixture).join(name))?
            .trim()
            .to_owned())
    };
    let access = read("access")?;
    let (key, secret) = access
        .split_once(':')
        .ok_or_else(|| anyhow::anyhow!("storage fixture credentials are invalid"))?;
    configure(PersistentVolumeConfig {
        endpoint: read("endpoint")?,
        bucket: read("bucket")?,
        access_key_id: key.into(),
        secret_access_key: secret.into(),
        size: read("size")?,
        region: read("region").unwrap_or_default(),
        prefix: read("prefix").unwrap_or_default(),
    })
    .await
}
