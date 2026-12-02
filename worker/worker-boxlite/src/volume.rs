use std::path::Path;

use serde::Deserialize;

use crate::config::Config;

// Reconciliation must not release a lease between attach and Box creation.
pub(crate) static LIFECYCLE: tokio::sync::RwLock<()> = tokio::sync::RwLock::const_new(());

pub(crate) fn enabled(cfg: &Config) -> bool {
    cfg!(target_os = "linux") && Path::new(&cfg.volume_config_dir).is_absolute()
}

#[derive(Deserialize)]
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
        format!("/var/lib/onlyboxes/volumes/active/{}/data", self.key)
    }
}

fn owner(cfg: &Config) -> String {
    // Identical worker credentials can be reused with a different BoxLite home.
    // Only the runtime that created a Box can confirm its absence.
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

pub(crate) async fn attach(cfg: &Config, name: &str, key: &str) -> Result<Lease, String> {
    let data = command(&["attach", key, &cfg.volume_config_dir, &owner(cfg), name]).await?;
    serde_json::from_slice(&data).map_err(|e| e.to_string())
}

pub(crate) async fn owned(cfg: &Config) -> Result<Vec<Lease>, String> {
    if !enabled(cfg) {
        return Ok(Vec::new());
    }
    let data = command(&["owned", &owner(cfg)]).await?;
    serde_json::from_slice(&data).map_err(|e| e.to_string())
}

#[cfg(target_os = "linux")]
pub(crate) async fn command(args: &[&str]) -> Result<Vec<u8>, String> {
    use sha2::{Digest, Sha256};
    use std::io::Write;
    use std::os::unix::fs::{DirBuilderExt, PermissionsExt};

    static HELPER: std::sync::OnceLock<std::path::PathBuf> = std::sync::OnceLock::new();
    let helper = if let Some(path) = HELPER.get() {
        path
    } else {
        let bytes = include_bytes!(concat!(env!("OUT_DIR"), "/volume-helper"));
        let dir = Path::new("/var/lib/onlyboxes/volumes/runtime");
        std::fs::DirBuilder::new()
            .recursive(true)
            .mode(0o700)
            .create(dir)
            .map_err(|e| e.to_string())?;
        let path = dir.join(format!("boxlite-storage-{:x}", Sha256::digest(bytes)));
        if !path.is_file() {
            let mut tmp = tempfile::NamedTempFile::new_in(dir).map_err(|e| e.to_string())?;
            tmp.write_all(bytes).map_err(|e| e.to_string())?;
            tmp.as_file()
                .set_permissions(std::fs::Permissions::from_mode(0o700))
                .map_err(|e| e.to_string())?;
            tmp.persist(&path).map_err(|e| e.to_string())?;
        }
        HELPER.get_or_init(|| path)
    };
    let out = tokio::process::Command::new(helper)
        .args(args)
        .output()
        .await
        .map_err(|e| e.to_string())?;
    if !out.status.success() {
        return Err(String::from_utf8_lossy(&out.stderr).trim().to_owned());
    }
    Ok(out.stdout)
}

#[cfg(not(target_os = "linux"))]
pub(crate) async fn command(_: &[&str]) -> Result<Vec<u8>, String> {
    Err("persistent storage requires Linux".into())
}
