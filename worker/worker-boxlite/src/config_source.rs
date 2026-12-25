use std::collections::BTreeMap;
use std::env;
use std::fs;
use std::path::{Path, PathBuf};

const CONFIG_FILE_NAME: &str = "config.toml";
const CONFIG_FILE_ENV_KEY: &str = "WORKER_CONFIG_FILE";
const ENV_PREFIX: &str = "WORKER_";

/// Resolves configuration values from environment variables first and falls
/// back to the values declared in `config.toml`.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Source {
    path: Option<String>,
    values: BTreeMap<String, String>,
    #[cfg(test)]
    env_overrides: Option<BTreeMap<String, String>>,
}

impl Source {
    pub fn load() -> Self {
        let Some((path, explicit)) = config_file_path() else {
            return Self::default();
        };

        match Self::from_file(&path) {
            Ok(source) => source,
            Err(LoadFileError::NotFound(_)) if !explicit => Self::default(),
            Err(err) => {
                eprintln!("{err}");
                std::process::exit(1);
            }
        }
    }

    pub fn from_file(path: &Path) -> Result<Self, LoadFileError> {
        let raw = fs::read_to_string(path).map_err(|err| {
            if err.kind() == std::io::ErrorKind::NotFound {
                LoadFileError::NotFound(format!("failed to read config file {}: {err}", path.display()))
            } else {
                LoadFileError::Other(format!("failed to read config file {}: {err}", path.display()))
            }
        })?;

        let parsed = match raw.parse::<toml::Value>() {
            Ok(toml::Value::Table(table)) => table,
            Ok(_) => {
                return Err(LoadFileError::Other(format!(
                    "config file {} must be a TOML table",
                    path.display()
                )));
            }
            Err(err) => {
                return Err(LoadFileError::Other(format!(
                    "failed to parse config file {}: {err}",
                    path.display()
                )));
            }
        };

        Ok(Self {
            path: Some(path.to_string_lossy().into_owned()),
            values: flatten(parsed),
            #[cfg(test)]
            env_overrides: None,
        })
    }

    #[cfg(test)]
    pub(crate) fn from_env_map<K, V>(vars: impl IntoIterator<Item = (K, V)>) -> Self
    where
        K: Into<String>,
        V: Into<String>,
    {
        Self {
            path: None,
            values: BTreeMap::new(),
            env_overrides: Some(
                vars.into_iter()
                    .map(|(k, v)| (k.into(), v.into()))
                    .collect(),
            ),
        }
    }

    #[cfg(test)]
    pub(crate) fn with_empty_env(mut self) -> Self {
        self.env_overrides = Some(BTreeMap::new());
        self
    }

    /// Returns the loaded config file path, `None` when no file was used.
    pub fn path(&self) -> Option<&str> {
        self.path.as_deref()
    }

    /// Returns the value for an environment variable key, falling back to the
    /// matching config file key (env key without the `WORKER_` prefix, lowercased).
    pub fn get(&self, env_key: &str) -> String {
        #[cfg(test)]
        if let Some(env_overrides) = &self.env_overrides {
            return match env_overrides.get(env_key) {
                Some(value) => value.clone(),
                None => self
                    .values
                    .get(&file_key(env_key))
                    .cloned()
                    .unwrap_or_default(),
            };
        }

        match env::var(env_key) {
            Ok(value) => value,
            Err(_) => self
                .values
                .get(&file_key(env_key))
                .cloned()
                .unwrap_or_default(),
        }
    }

    pub fn string_value(&self, env_key: &str, default_value: &str) -> String {
        let value = self.get(env_key);
        if value.is_empty() {
            default_value.to_owned()
        } else {
            value
        }
    }

    pub fn positive<T>(&self, env_key: &str, default_value: T) -> T
    where
        T: std::str::FromStr + PartialOrd + Default,
    {
        self.get(env_key)
            .trim()
            .parse::<T>()
            .ok()
            .filter(|value| *value > T::default())
            .unwrap_or(default_value)
    }

    pub fn non_negative_u32(&self, env_key: &str, default_value: u32) -> u32 {
        self.get(env_key)
            .trim()
            .parse::<u32>()
            .unwrap_or(default_value)
    }

    pub fn percent_u8(&self, env_key: &str, default_value: u8) -> u8 {
        self.get(env_key)
            .trim()
            .parse::<u8>()
            .ok()
            .filter(|value| *value <= 100)
            .unwrap_or(default_value)
    }

    pub fn bool_value(&self, env_key: &str, default_value: bool) -> bool {
        match self.get(env_key).trim().to_ascii_lowercase().as_str() {
            "1" | "true" | "yes" | "on" => true,
            "0" | "false" | "no" | "off" => false,
            _ => default_value,
        }
    }

    pub fn one_of(&self, env_key: &str, allowed: &[&str], default_value: &str) -> String {
        let value = self.get(env_key).trim().to_ascii_lowercase();
        if allowed.contains(&value.as_str()) {
            value
        } else {
            default_value.to_owned()
        }
    }
}

/// Returns the config file to load and whether it was requested explicitly
/// through `WORKER_CONFIG_FILE`.
fn config_file_path() -> Option<(PathBuf, bool)> {
    if let Ok(explicit) = env::var(CONFIG_FILE_ENV_KEY) {
        let explicit = explicit.trim();
        if !explicit.is_empty() {
            return Some((PathBuf::from(explicit), true));
        }
    }

    if let Ok(executable) = env::current_exe() {
        let executable = fs::canonicalize(&executable).unwrap_or(executable);
        if let Some(dir) = executable.parent() {
            let candidate = dir.join(CONFIG_FILE_NAME);
            if candidate.is_file() {
                return Some((candidate, false));
            }
        }
    }

    let candidate = PathBuf::from(CONFIG_FILE_NAME);
    if candidate.is_file() {
        return Some((candidate, false));
    }

    None
}

fn file_key(env_key: &str) -> String {
    env_key
        .strip_prefix(ENV_PREFIX)
        .unwrap_or(env_key)
        .to_ascii_lowercase()
}

/// Converts TOML values into the same string form accepted by the environment
/// variable parsers.
fn encode_value(value: &toml::Value) -> Option<String> {
    match value {
        toml::Value::String(value) => Some(value.clone()),
        toml::Value::Integer(value) => Some(value.to_string()),
        toml::Value::Float(value) => Some(value.to_string()),
        toml::Value::Boolean(value) => Some(value.to_string()),
        toml::Value::Array(items) => {
            let encoded = items.iter().map(toml_to_json).collect::<Option<Vec<_>>>()?;
            serde_json::to_string(&encoded).ok()
        }
        toml::Value::Table(table) => {
            let encoded = table
                .iter()
                .filter_map(|(key, value)| encode_value(value).map(|value| (key.clone(), value)))
                .collect::<BTreeMap<String, String>>();
            serde_json::to_string(&encoded).ok()
        }
        toml::Value::Datetime(_) => None,
    }
}

fn toml_to_json(value: &toml::Value) -> Option<serde_json::Value> {
    match value {
        toml::Value::String(value) => Some(serde_json::Value::String(value.clone())),
        toml::Value::Integer(value) => Some(serde_json::Value::from(*value)),
        toml::Value::Float(value) => {
            serde_json::Number::from_f64(*value).map(serde_json::Value::Number)
        }
        toml::Value::Boolean(value) => Some(serde_json::Value::Bool(*value)),
        toml::Value::Array(items) => items
            .iter()
            .map(toml_to_json)
            .collect::<Option<Vec<_>>>()
            .map(serde_json::Value::Array),
        toml::Value::Table(table) => {
            let mut map = serde_json::Map::new();
            for (key, value) in table {
                if let Some(json_value) = toml_to_json(value) {
                    map.insert(key.clone(), json_value);
                }
            }
            Some(serde_json::Value::Object(map))
        }
        toml::Value::Datetime(_) => None,
    }
}

/// Flattens a TOML table into the string values used by the parsers. Nested
/// tables are additionally exposed as `parent_child` keys so that grouped
/// sections map onto flat env names.
fn flatten(table: toml::value::Table) -> BTreeMap<String, String> {
    let mut values = BTreeMap::new();
    flatten_into(&mut values, "", &table);
    values
}

fn flatten_into(values: &mut BTreeMap<String, String>, prefix: &str, table: &toml::value::Table) {
    for (key, value) in table {
        let full_key = if prefix.is_empty() {
            key.to_ascii_lowercase()
        } else {
            format!("{prefix}_{}", key.to_ascii_lowercase())
        };
        if let toml::Value::Table(nested) = value {
            flatten_into(values, &full_key, nested);
        }
        if let Some(encoded) = encode_value(value) {
            values.insert(full_key, encoded);
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub enum LoadFileError {
    #[error("{0}")]
    NotFound(String),
    #[error("{0}")]
    Other(String),
}

#[cfg(test)]
mod tests {
    use super::*;

    fn source_from_toml(raw: &str) -> Source {
        let table = match raw.parse::<toml::Value>().expect("valid toml") {
            toml::Value::Table(table) => table,
            _ => panic!("expected table"),
        };
        Source {
            path: None,
            values: flatten(table),
            env_overrides: Some(BTreeMap::new()),
        }
    }

    #[test]
    fn file_key_strips_worker_prefix() {
        assert_eq!(file_key("WORKER_LOG_LEVEL"), "log_level");
        assert_eq!(file_key("LOG_LEVEL"), "log_level");
    }

    #[test]
    fn encodes_scalars_arrays_and_tables() {
        let src = source_from_toml(
            r#"
console_grpc_target = "10.0.0.1:50051"
heartbeat_interval_sec = 7
console_insecure = true
read_image_allowed_paths = ["/tmp", "/var"]
proxy_sandbox_ports = [3000, 8080]

[labels]
owner = "team-a"
region = "cn"
"#,
        );

        // Asserted on the file values directly: process-wide environment
        // variables would otherwise take precedence.
        assert_eq!(
            src.values.get("console_grpc_target").map(String::as_str),
            Some("10.0.0.1:50051")
        );
        assert_eq!(
            src.values.get("heartbeat_interval_sec").map(String::as_str),
            Some("7")
        );
        assert_eq!(
            src.values.get("console_insecure").map(String::as_str),
            Some("true")
        );
        assert_eq!(
            src.values
                .get("read_image_allowed_paths")
                .map(String::as_str),
            Some(r#"["/tmp","/var"]"#)
        );
        assert_eq!(
            src.values.get("proxy_sandbox_ports").map(String::as_str),
            Some("[3000,8080]")
        );
        assert_eq!(
            src.values.get("labels").map(String::as_str),
            Some(r#"{"owner":"team-a","region":"cn"}"#)
        );
    }

    #[test]
    fn falls_back_to_defaults_for_missing_keys() {
        let src = source_from_toml("log_level = \"nope\"\n");

        assert_eq!(src.string_value("WORKER_NODE_NAME", "local"), "local");
        assert_eq!(
            src.one_of(
                "WORKER_LOG_LEVEL",
                &["debug", "info", "warn", "error"],
                "info"
            ),
            "info"
        );
        assert_eq!(
            src.one_of("WORKER_LOG_FORMAT", &["json", "text"], "json"),
            "json"
        );
        assert_eq!(src.percent_u8("WORKER_HEARTBEAT_JITTER_PCT", 20), 20);
    }

    #[test]
    fn non_negative_u32_accepts_zero_and_falls_back_for_invalid_values() {
        let src = source_from_toml("limit = 7\n");
        assert_eq!(src.non_negative_u32("WORKER_LIMIT", 0), 7);

        let mut zero = Source::default().with_empty_env();
        zero.values.insert("limit".to_owned(), "0".to_owned());
        assert_eq!(zero.non_negative_u32("WORKER_LIMIT", 9), 0);

        let mut invalid = Source::default().with_empty_env();
        invalid.values.insert("limit".to_owned(), "-1".to_owned());
        assert_eq!(invalid.non_negative_u32("WORKER_LIMIT", 9), 9);
    }

    #[test]
    fn from_file_reads_toml_and_reports_errors() {
        let path = env::temp_dir().join(format!(
            "obx-boxlite-source-file-{}.toml",
            uuid::Uuid::new_v4()
        ));
        fs::write(&path, "proxy_sandbox_ports = [8080, 3000]\n").expect("write toml");

        let src = Source::from_file(&path)
            .expect("load config file")
            .with_empty_env();
        assert_eq!(src.path(), Some(path.to_string_lossy().as_ref()));
        assert_eq!(src.get("WORKER_PROXY_SANDBOX_PORTS"), "[8080,3000]");

        let _ = fs::remove_file(&path);
        assert!(matches!(
            Source::from_file(&path),
            Err(LoadFileError::NotFound(_))
        ));
    }

    #[test]
    fn empty_env_overrides_config_file_value() {
        let key = "WORKER_CONFIG_SOURCE_EMPTY_OVERRIDE_TEST";
        let mut src = Source::default();
        src.values.insert(file_key(key), "from-file".to_owned());
        env::set_var(key, "");

        assert_eq!(src.get(key), "");

        env::remove_var(key);
    }
}
