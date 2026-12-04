use std::ffi::OsStr;
use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::OnceLock;

use anyhow::{bail, Result};
use flate2::read::GzDecoder;
use sha2::{Digest, Sha256};

use super::private_dir;
use crate::volume::ROOT;

#[cfg(target_arch = "x86_64")]
static ARCHIVE: &[u8] = include_bytes!(concat!(
    env!("CARGO_MANIFEST_DIR"),
    "/../worker-docker/internal/volume/assets/linux_amd64.tar.gz"
));

#[cfg(target_arch = "aarch64")]
static ARCHIVE: &[u8] = include_bytes!(concat!(
    env!("CARGO_MANIFEST_DIR"),
    "/../worker-docker/internal/volume/assets/linux_arm64.tar.gz"
));

#[cfg(not(any(target_arch = "x86_64", target_arch = "aarch64")))]
compile_error!("persistent storage requires a Linux amd64 or arm64 Worker");

#[inline(never)]
pub(super) fn runtime() -> Result<&'static Path> {
    static PATH: OnceLock<PathBuf> = OnceLock::new();
    if let Some(path) = PATH.get() {
        return Ok(path);
    }
    let parent = Path::new(ROOT).join("runtime");
    private_dir(&parent)?;
    let path = parent.join(format!("{:x}", Sha256::digest(ARCHIVE)));
    if !path.is_dir() {
        let tmp = tempfile::tempdir_in(parent)?;
        let mut archive = tar::Archive::new(GzDecoder::new(ARCHIVE));
        archive.unpack(tmp.path())?;
        if let Err(err) = fs::rename(tmp.path(), &path) {
            if !path.is_dir() {
                return Err(err.into());
            }
        }
    }
    Ok(PATH.get_or_init(|| path))
}

pub(super) fn command(dir: &Path, name: &str) -> Command {
    let mut command = Command::new(dir.join("loader"));
    command
        .arg("--library-path")
        .arg(dir.join("lib"))
        .arg(dir.join("bin").join(name))
        .env("MKE2FS_CONFIG", dir.join("mke2fs.conf"));
    command
}

pub(super) fn run(dir: &Path, name: &str, args: &[&OsStr]) -> Result<String> {
    let output = command(dir, name).args(args).output()?;
    if !output.status.success() {
        bail!(
            "{name} exited with {}: {}",
            output.status,
            String::from_utf8_lossy(&output.stderr).trim()
        );
    }
    Ok(String::from_utf8(output.stdout)?.trim().to_owned())
}
