use anyhow::{bail, Result};

use super::{Lease, LifecycleRequest, LifecycleResult};
use crate::proto::registryv1::PersistentVolumeConfig;

pub(crate) async fn configure(settings: Option<PersistentVolumeConfig>) -> Result<String> {
    if settings.is_some() {
        bail!("persistent storage requires Linux");
    }
    Ok(String::new())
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
