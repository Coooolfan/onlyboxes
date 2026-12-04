use std::fs;
use std::path::Path;

use anyhow::{ensure, Result};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};

use super::{private_dir, write_private};
use crate::proto::registryv1::PersistentVolumeConfig;

const DEFAULT_PREFIX: &str = "onlyboxes";

#[derive(Deserialize, Serialize)]
pub(super) struct Settings {
    pub endpoint: String,
    pub bucket: String,
    pub access_key_id: String,
    pub secret_access_key: String,
    pub size: String,
    pub region: String,
    pub prefix: String,
}

impl Settings {
    pub(super) fn from_proto(settings: PersistentVolumeConfig) -> Result<Self> {
        let config = Self {
            endpoint: settings.endpoint,
            bucket: settings.bucket,
            access_key_id: settings.access_key_id,
            secret_access_key: settings.secret_access_key,
            size: settings.size,
            region: settings.region,
            prefix: if settings.prefix.is_empty() {
                DEFAULT_PREFIX.into()
            } else {
                settings.prefix
            },
        };
        for field in [
            &config.endpoint,
            &config.bucket,
            &config.access_key_id,
            &config.secret_access_key,
            &config.size,
        ] {
            ensure!(
                !field.is_empty() && !field.contains(['\r', '\n', '\0']),
                "invalid persistent volume configuration"
            );
        }
        let endpoint = reqwest::Url::parse(&config.endpoint)
            .map_err(|_| anyhow::anyhow!("invalid volume endpoint"))?;
        ensure!(
            matches!(endpoint.scheme(), "http" | "https")
                && endpoint.has_host()
                && endpoint.username().is_empty()
                && endpoint.password().is_none()
                && endpoint.query().is_none()
                && endpoint.fragment().is_none()
                && config.endpoint.ends_with('/'),
            "invalid volume endpoint"
        );
        ensure!(
            !config.bucket.contains(['/', '\\']) && !config.access_key_id.contains(':'),
            "invalid volume bucket or access key ID"
        );
        ensure!(
            !config.region.contains(['\r', '\n', '\0'])
                && config.prefix.split('/').all(|segment| {
                    !matches!(segment, "" | "." | "..")
                        && segment
                            .bytes()
                            .all(|c| c.is_ascii_alphanumeric() || b"._-".contains(&c))
                }),
            "invalid volume region or prefix"
        );
        Ok(config)
    }

    pub(super) fn read(dir: &Path) -> Result<Self> {
        ensure!(
            dir.is_absolute(),
            "absolute volume configuration directory required"
        );
        Ok(serde_json::from_slice(&fs::read(
            dir.join("settings.json"),
        )?)?)
    }

    pub(super) fn install(&self) -> Result<String> {
        let parent = Path::new("/run/onlyboxes/boxlite-volume-config");
        private_dir(parent)?;
        let data = serde_json::to_vec(self)?;
        let path = parent.join(format!("{:x}", Sha256::digest(&data)));
        if !path.is_dir() {
            let temp = tempfile::tempdir_in(parent)?;
            write_private(&temp.path().join("settings.json"), &data)?;
            write_private(
                &temp.path().join("access"),
                format!("{}:{}\n", self.access_key_id, self.secret_access_key).as_bytes(),
            )?;
            if let Err(err) = fs::rename(temp.path(), &path) {
                if !path.is_dir() {
                    return Err(err.into());
                }
            }
        }
        Ok(path
            .into_os_string()
            .into_string()
            .expect("ASCII configuration path"))
    }

    pub(super) fn object_prefix(&self, key: &str) -> String {
        format!("{}/{key}/", self.prefix)
    }

    // Console stores this identity and compares it across Docker and BoxLite.
    pub(super) fn backend(&self) -> String {
        let mut identity = format!(
            "{}\0{}\0{}",
            self.endpoint,
            self.bucket,
            !self.region.is_empty()
        );
        if self.prefix != DEFAULT_PREFIX {
            identity.push('\0');
            identity.push_str(&self.prefix);
        }
        format!("{:x}", Sha256::digest(identity))
    }

    pub(super) fn verify_backend(&self, expected: &str) -> Result<()> {
        ensure!(
            expected.is_empty() || expected == self.backend(),
            "volume storage configuration differs from the registered backend"
        );
        Ok(())
    }
}
