use std::time::{Duration, SystemTime};

use anyhow::{bail, ensure, Context, Result};
use aws_credential_types::Credentials;
use aws_sigv4::http_request::{
    sign, PayloadChecksumKind, PercentEncodingMode, SignableBody, SignableRequest, SigningSettings,
    UriPathNormalizationMode,
};
use aws_sigv4::sign::v4;
use base64::{engine::general_purpose::STANDARD, Engine};
use md5::{Digest, Md5};
use reqwest::{Method, Url};
use serde::{Deserialize, Serialize};

use super::config::Settings;
use super::remaining;
use crate::volume::InUse;

pub(super) const MOUNT_TOKEN: &str = "s3backer-mounted";

pub(super) struct Store<'a> {
    settings: &'a Settings,
    bucket_url: Url,
    client: reqwest::Client,
}

#[derive(Deserialize)]
enum S3Response {
    ListBucketResult(ListPage),
    DeleteResult(DeleteResult),
}

#[derive(Deserialize)]
struct ListPage {
    #[serde(rename = "Contents", default)]
    contents: Vec<Object>,
}

#[derive(Deserialize, Serialize)]
struct Object {
    #[serde(rename = "Key")]
    key: String,
}

#[derive(Serialize)]
#[serde(rename = "Delete")]
struct DeleteRequest {
    #[serde(rename = "Quiet")]
    quiet: bool,
    #[serde(rename = "Object")]
    objects: Vec<Object>,
}

#[derive(Deserialize)]
struct DeleteResult {
    #[serde(rename = "Error", default)]
    errors: Vec<DeleteError>,
}

#[derive(Deserialize)]
struct DeleteError {
    #[serde(rename = "Code")]
    code: String,
}

impl<'a> Store<'a> {
    pub(super) fn new(settings: &'a Settings) -> Result<Self> {
        let mut bucket_url = Url::parse(&settings.endpoint)?;
        if settings.region.is_empty() {
            bucket_url
                .path_segments_mut()
                .map_err(|_| anyhow::anyhow!("invalid volume endpoint"))?
                .pop_if_empty()
                .push(&settings.bucket);
        } else {
            let domain = bucket_url
                .domain()
                .context("volume region requires a DNS endpoint")?;
            let host = format!("{}.{domain}", settings.bucket);
            bucket_url.set_host(Some(&host))?;
        }
        // The endpoint and its signing region are fixed by Console.
        let client = reqwest::Client::builder()
            .connect_timeout(Duration::from_secs(10))
            .redirect(reqwest::redirect::Policy::none())
            .build()?;
        Ok(Self {
            settings,
            bucket_url,
            client,
        })
    }

    async fn request(
        &self,
        method: Method,
        url: Url,
        body: Vec<u8>,
        deadline: i64,
    ) -> Result<S3Response> {
        let mut headers = Vec::new();
        let mut request = self
            .client
            .request(method.clone(), url.clone())
            .timeout(remaining(deadline)?);
        if method == Method::POST {
            headers.push(("content-type", "application/xml".to_owned()));
            headers.push(("content-md5", STANDARD.encode(Md5::digest(&body))));
            for (key, value) in &headers {
                request = request.header(*key, value);
            }
        }
        let identity = Credentials::new(
            &self.settings.access_key_id,
            &self.settings.secret_access_key,
            None,
            None,
            "onlyboxes-volume",
        )
        .into();
        let mut signing_settings = SigningSettings::default();
        signing_settings.percent_encoding_mode = PercentEncodingMode::Single;
        signing_settings.uri_path_normalization_mode = UriPathNormalizationMode::Disabled;
        signing_settings.payload_checksum_kind = PayloadChecksumKind::XAmzSha256;
        let region = if self.settings.region.is_empty() {
            "us-east-1"
        } else {
            &self.settings.region
        };
        let params = v4::SigningParams::builder()
            .identity(&identity)
            .region(region)
            .name("s3")
            .time(SystemTime::now())
            .settings(signing_settings)
            .build()?
            .into();
        let input = SignableRequest::new(
            method.as_str(),
            url.as_str(),
            headers.iter().map(|(k, v)| (*k, v.as_str())),
            SignableBody::Bytes(&body),
        )?;
        let (instructions, _) = sign(input, &params)?.into_parts();
        for (key, value) in instructions.headers() {
            request = request.header(key, value);
        }
        if method == Method::POST {
            request = request.body(body);
        }
        let response = request.send().await?.error_for_status()?;
        let xml = response.text().await?;
        quick_xml::de::from_str(&xml).context("invalid volume storage response")
    }

    pub(super) async fn list(
        &self,
        prefix: &str,
        count: usize,
        deadline: i64,
    ) -> Result<Vec<String>> {
        let mut url = self.bucket_url.clone();
        url.query_pairs_mut()
            .append_pair("list-type", "2")
            .append_pair("max-keys", &count.to_string())
            .append_pair("prefix", prefix);
        match self.request(Method::GET, url, Vec::new(), deadline).await? {
            S3Response::ListBucketResult(page) => {
                Ok(page.contents.into_iter().map(|obj| obj.key).collect())
            }
            S3Response::DeleteResult(_) => bail!("expected a list of volume objects"),
        }
    }

    pub(super) async fn delete(&self, prefix: &str, deadline: i64) -> Result<()> {
        let mut url = self.bucket_url.clone();
        url.set_query(Some("delete="));
        let token = format!("{prefix}{MOUNT_TOKEN}");
        loop {
            // Deleting objects can invalidate a provider's continuation token.
            let keys = self.list(prefix, 1000, deadline).await?;
            if keys.is_empty() {
                return Ok(());
            }
            if keys.iter().any(|key| key == &token) {
                return Err(InUse.into());
            }
            ensure!(
                keys.iter().all(|key| key.starts_with(prefix)),
                "storage returned an object outside the volume prefix"
            );
            let body = quick_xml::se::to_string(&DeleteRequest {
                quiet: true,
                objects: keys.into_iter().map(|key| Object { key }).collect(),
            })?
            .into_bytes();
            match self
                .request(Method::POST, url.clone(), body, deadline)
                .await?
            {
                S3Response::DeleteResult(result) if result.errors.is_empty() => {}
                S3Response::DeleteResult(result) => {
                    bail!(
                        "storage rejected volume object deletion: {}",
                        result.errors[0].code
                    );
                }
                S3Response::ListBucketResult(_) => bail!("expected a volume deletion result"),
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn handles_s3_list_and_delete_responses() {
        let response = quick_xml::de::from_str::<S3Response>(
            r#"<?xml version="1.0"?><ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Contents><Key>onlyboxes/key/a&amp;b</Key><Size>64</Size></Contents><Contents><Key>onlyboxes/key/c</Key></Contents></ListBucketResult>"#,
        ).unwrap();
        let S3Response::ListBucketResult(page) = response else {
            panic!("expected list response");
        };
        assert_eq!(
            page.contents
                .iter()
                .map(|obj| obj.key.as_str())
                .collect::<Vec<_>>(),
            ["onlyboxes/key/a&b", "onlyboxes/key/c"]
        );

        let response = quick_xml::de::from_str::<S3Response>(
            "<DeleteResult><Error><Key>a</Key><Code>AccessDenied</Code></Error></DeleteResult>",
        )
        .unwrap();
        let S3Response::DeleteResult(result) = response else {
            panic!("expected delete response");
        };
        assert_eq!(result.errors[0].code, "AccessDenied");
        assert!(
            quick_xml::de::from_str::<S3Response>("<Error><Code>AccessDenied</Code></Error>")
                .is_err()
        );
    }
}
