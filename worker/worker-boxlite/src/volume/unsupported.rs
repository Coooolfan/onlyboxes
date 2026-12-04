use anyhow::{bail, Result};

use super::{Lease, LifecycleRequest, LifecycleResult};
use crate::proto::registryv1::PersistentVolumeConfig;

pub(crate) fn validate_host() -> Result<()> {
    bail!("persistent volumes require a Linux amd64 or arm64 Worker")
}

pub(crate) async fn configure(_: PersistentVolumeConfig) -> Result<String> {
    bail!("persistent volumes require a Linux amd64 or arm64 Worker")
}

pub(crate) async fn manage(_: &str, _: LifecycleRequest, _: i64) -> Result<LifecycleResult> {
    bail!("persistent storage requires Linux")
}

pub(crate) fn verify_backend(_: &str, _: &str) -> Result<()> {
    bail!("persistent storage requires Linux")
}

pub(crate) async fn verify(_: &Lease) -> Result<()> {
    bail!("persistent storage requires Linux")
}

pub(crate) async fn release(_: &str) -> Result<()> {
    bail!("persistent storage requires Linux")
}

pub(super) async fn attach(_: &str, _: &str, _: &str, _: &str, _: i64) -> Result<Lease> {
    bail!("persistent storage requires Linux")
}

pub(super) fn owned(_: &str) -> Result<Vec<Lease>> {
    Ok(Vec::new())
}
