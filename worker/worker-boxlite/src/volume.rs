use std::path::Path;

use serde::Deserialize;

use crate::config::Config;
use crate::proto::registryv1::PersistentVolumeConfig;

// Reconciliation must not release a lease between attach and Box creation.
pub(crate) static LIFECYCLE: tokio::sync::RwLock<()> = tokio::sync::RwLock::const_new(());

pub(crate) const fn supported() -> bool {
    cfg!(target_os = "linux")
}

pub(crate) fn can_recover() -> bool {
    supported() && Path::new("/var/lib/onlyboxes/volumes/active").is_dir()
}

pub(crate) async fn configure(settings: Option<PersistentVolumeConfig>) -> Result<String, String> {
    if let Some(settings) = settings {
        let input = serde_json::to_vec(&serde_json::json!({
            "endpoint": settings.endpoint,
            "bucket": settings.bucket,
            "access_key_id": settings.access_key_id,
            "secret_access_key": settings.secret_access_key,
            "size": settings.size,
            "region": settings.region,
            "prefix": settings.prefix,
        }))
        .map_err(|err| err.to_string())?;
        let response = command_with_input(&["configure"], Some(&input)).await?;
        serde_json::from_slice(&response).map_err(|err| err.to_string())
    } else {
        Ok(String::new())
    }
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

pub(crate) async fn attach(
    cfg: &Config,
    volume_config_dir: &str,
    name: &str,
    key: &str,
    deadline_unix_ms: i64,
) -> Result<Lease, String> {
    let deadline = deadline_unix_ms.to_string();
    let data = command(&[
        "attach",
        key,
        volume_config_dir,
        &owner(cfg),
        name,
        &deadline,
    ])
    .await?;
    serde_json::from_slice(&data).map_err(|e| e.to_string())
}

pub(crate) async fn owned(cfg: &Config) -> Result<Vec<Lease>, String> {
    if !can_recover() {
        return Ok(Vec::new());
    }
    let data = command(&["owned", &owner(cfg)]).await?;
    serde_json::from_slice(&data).map_err(|e| e.to_string())
}

pub(crate) async fn command(args: &[&str]) -> Result<Vec<u8>, String> {
    command_with_input(args, None).await
}

#[cfg(target_os = "linux")]
async fn command_with_input(args: &[&str], input: Option<&[u8]>) -> Result<Vec<u8>, String> {
    use sha2::{Digest, Sha256};
    use std::io::Write;
    use std::os::unix::fs::{DirBuilderExt, PermissionsExt};
    use std::process::Stdio;
    use tokio::io::AsyncWriteExt;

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
    let mut cmd = tokio::process::Command::new(helper);
    cmd.args(args).stdout(Stdio::piped()).stderr(Stdio::piped());
    if input.is_some() {
        cmd.stdin(Stdio::piped()).kill_on_drop(true);
    }
    let mut child = cmd.spawn().map_err(|err| err.to_string())?;
    if let Some(input) = input {
        let mut stdin = child.stdin.take().ok_or("missing volume helper stdin")?;
        stdin
            .write_all(input)
            .await
            .map_err(|err| err.to_string())?;
    }
    let out = child
        .wait_with_output()
        .await
        .map_err(|err| err.to_string())?;
    if !out.status.success() {
        return Err(String::from_utf8_lossy(&out.stderr).trim().to_owned());
    }
    Ok(out.stdout)
}

#[cfg(not(target_os = "linux"))]
async fn command_with_input(_: &[&str], _: Option<&[u8]>) -> Result<Vec<u8>, String> {
    Err("persistent storage requires Linux".into())
}
