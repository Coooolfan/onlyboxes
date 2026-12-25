use std::collections::BTreeMap;
use std::time::Duration;

use crate::config_source::Source;

const DEFAULT_CONSOLE_TARGET: &str = "127.0.0.1:50051";
const DEFAULT_HEARTBEAT_INTERVAL_SEC: u64 = 5;
const DEFAULT_HEARTBEAT_JITTER_PCT: u8 = 20;
pub(crate) const EXECUTOR_KIND: &str = "boxlite";
const DEFAULT_PYTHON_EXEC_IMAGE: &str = "ghcr.io/astral-sh/uv:python3.12-bookworm-slim";
const DEFAULT_PYTHON_EXEC_MEMORY_MIB: u32 = 256;
const DEFAULT_PYTHON_EXEC_CPUS: u32 = 1;
const DEFAULT_PYTHON_EXEC_MAX_PROCESSES: u32 = 128;
/// Zero keeps BoxLite's default base-image rootfs size.
const DEFAULT_PYTHON_EXEC_DISK_SIZE_GB: u64 = 0;
const DEFAULT_TERMINAL_EXEC_IMAGE: &str = "coolfan1024/onlyboxes-runtime:default";
const DEFAULT_TERMINAL_EXEC_MEMORY_MIB: u32 = 256;
const DEFAULT_TERMINAL_EXEC_CPUS: u32 = 1;
const DEFAULT_TERMINAL_EXEC_MAX_PROCESSES: u32 = 128;
/// Zero keeps BoxLite's default base-image rootfs size.
const DEFAULT_TERMINAL_EXEC_DISK_SIZE_GB: u64 = 0;
const DEFAULT_TERMINAL_LEASE_MIN_SEC: u32 = 60;
const DEFAULT_TERMINAL_LEASE_MAX_SEC: u32 = 1800;
const DEFAULT_TERMINAL_LEASE_DEFAULT_SEC: u32 = 60;
const DEFAULT_TERMINAL_OUTPUT_LIMIT_BYTES: usize = 1024 * 1024;
const DEFAULT_MAX_INFLIGHT: u32 = 4;
/// One command per session, matching the behaviour before per-session
/// concurrency became configurable.
const DEFAULT_TERMINAL_SESSION_MAX_INFLIGHT: u32 = 1;
/// Zero keeps terminal session capacity unlimited.
const DEFAULT_TERMINAL_MAX_ACTIVE_SESSIONS: u32 = 0;
const DEFAULT_PROXY_LISTEN_ADDR: &str = "0.0.0.0:8091";
const DEFAULT_LOG_LEVEL: &str = "info";
const DEFAULT_LOG_FORMAT: &str = "json";
const DEFAULT_LOG_ADD_SOURCE: bool = false;

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Config {
    pub config_file: Option<String>,
    pub console_grpc_target: String,
    pub console_tls: bool,
    pub worker_id: String,
    pub worker_secret: String,
    pub heartbeat_interval: Duration,
    pub heartbeat_jitter_pct: u8,
    pub call_timeout: Duration,
    pub node_name: String,
    pub labels: BTreeMap<String, String>,
    pub boxlite_home: String,
    pub persistent_volume_enabled: bool,
    pub python_exec_image: String,
    pub python_exec_memory_mib: u32,
    pub python_exec_cpus: u32,
    pub python_exec_max_processes: u32,
    pub python_exec_disk_size_gb: u64,
    pub terminal_exec_image: String,
    pub terminal_exec_memory_mib: u32,
    pub terminal_exec_cpus: u32,
    pub terminal_exec_max_processes: u32,
    pub terminal_exec_disk_size_gb: u64,
    pub terminal_lease_min_sec: u32,
    pub terminal_lease_max_sec: u32,
    pub terminal_lease_default_sec: u32,
    pub terminal_output_limit_bytes: usize,
    pub terminal_export_max_bytes: usize,
    /// Caps concurrent commands per terminal session.
    pub terminal_session_max_inflight: u32,
    /// Caps terminal sandbox sessions managed by this worker. Zero is unlimited.
    pub terminal_max_active_sessions: u32,
    pub echo_max_inflight: i32,
    pub python_exec_max_inflight: i32,
    pub terminal_exec_max_inflight: i32,
    pub terminal_resource_max_inflight: i32,
    pub proxy_enabled: bool,
    pub proxy_listen_addr: String,
    pub proxy_advertise_addr: String,
    pub proxy_sandbox_ports: Vec<u16>,
    pub log_level: String,
    pub log_format: String,
    pub log_add_source: bool,
}

impl Config {
    pub fn load() -> Self {
        Self::from_source(&Source::load())
    }

    pub fn from_source(src: &Source) -> Self {

        let heartbeat_interval_sec = src.positive(
            "WORKER_HEARTBEAT_INTERVAL_SEC",
            DEFAULT_HEARTBEAT_INTERVAL_SEC,
        );
        let heartbeat_jitter_pct =
            src.percent_u8("WORKER_HEARTBEAT_JITTER_PCT", DEFAULT_HEARTBEAT_JITTER_PCT);
        let call_timeout_sec = src.positive(
            "WORKER_CALL_TIMEOUT_SEC",
            default_call_timeout_sec(heartbeat_interval_sec),
        );

        let terminal_lease_min_sec = src.positive(
            "WORKER_TERMINAL_LEASE_MIN_SEC",
            DEFAULT_TERMINAL_LEASE_MIN_SEC,
        );
        let terminal_lease_max_sec = src
            .positive(
                "WORKER_TERMINAL_LEASE_MAX_SEC",
                DEFAULT_TERMINAL_LEASE_MAX_SEC,
            )
            .max(terminal_lease_min_sec);
        let terminal_lease_default_sec = src
            .positive(
                "WORKER_TERMINAL_LEASE_DEFAULT_SEC",
                DEFAULT_TERMINAL_LEASE_DEFAULT_SEC,
            )
            .clamp(terminal_lease_min_sec, terminal_lease_max_sec);

        Self {
            config_file: src.path().map(str::to_owned),
            console_grpc_target: src
                .string_value("WORKER_CONSOLE_GRPC_TARGET", DEFAULT_CONSOLE_TARGET),
            console_tls: src.get("WORKER_CONSOLE_INSECURE") != "true",
            worker_id: src.get("WORKER_ID").trim().to_owned(),
            worker_secret: src.get("WORKER_SECRET").trim().to_owned(),
            heartbeat_interval: Duration::from_secs(heartbeat_interval_sec),
            heartbeat_jitter_pct,
            call_timeout: Duration::from_secs(call_timeout_sec),
            node_name: src.get("WORKER_NODE_NAME"),
            labels: parse_labels(&src.get("WORKER_LABELS")),
            persistent_volume_enabled: src.bool_value("WORKER_PERSISTENT_VOLUME_ENABLED", false),
            boxlite_home: src.get("WORKER_BOXLITE_HOME"),
            python_exec_image: src.string_value(
                "WORKER_PYTHON_EXEC_BOXLITE_IMAGE",
                DEFAULT_PYTHON_EXEC_IMAGE,
            ),
            python_exec_memory_mib: src.positive(
                "WORKER_PYTHON_EXEC_MEMORY_MIB",
                DEFAULT_PYTHON_EXEC_MEMORY_MIB,
            ),
            python_exec_cpus: src.positive("WORKER_PYTHON_EXEC_CPUS", DEFAULT_PYTHON_EXEC_CPUS),
            python_exec_max_processes: src.positive(
                "WORKER_PYTHON_EXEC_MAX_PROCESSES",
                DEFAULT_PYTHON_EXEC_MAX_PROCESSES,
            ),
            python_exec_disk_size_gb: src.positive(
                "WORKER_PYTHON_EXEC_DISK_SIZE_GB",
                DEFAULT_PYTHON_EXEC_DISK_SIZE_GB,
            ),
            terminal_exec_image: src.string_value(
                "WORKER_TERMINAL_EXEC_BOXLITE_IMAGE",
                DEFAULT_TERMINAL_EXEC_IMAGE,
            ),
            terminal_exec_memory_mib: src.positive(
                "WORKER_TERMINAL_EXEC_MEMORY_MIB",
                DEFAULT_TERMINAL_EXEC_MEMORY_MIB,
            ),
            terminal_exec_cpus: src
                .positive("WORKER_TERMINAL_EXEC_CPUS", DEFAULT_TERMINAL_EXEC_CPUS),
            terminal_exec_max_processes: src.positive(
                "WORKER_TERMINAL_EXEC_MAX_PROCESSES",
                DEFAULT_TERMINAL_EXEC_MAX_PROCESSES,
            ),
            terminal_exec_disk_size_gb: src.positive(
                "WORKER_TERMINAL_EXEC_DISK_SIZE_GB",
                DEFAULT_TERMINAL_EXEC_DISK_SIZE_GB,
            ),
            terminal_lease_min_sec,
            terminal_lease_max_sec,
            terminal_lease_default_sec,
            terminal_output_limit_bytes: src.positive(
                "WORKER_TERMINAL_OUTPUT_LIMIT_BYTES",
                DEFAULT_TERMINAL_OUTPUT_LIMIT_BYTES,
            ),
            terminal_export_max_bytes: src.positive("WORKER_TERMINAL_EXPORT_MAX_BYTES", 0),
            terminal_session_max_inflight: src.positive(
                "WORKER_TERMINAL_SESSION_MAX_INFLIGHT",
                DEFAULT_TERMINAL_SESSION_MAX_INFLIGHT,
            ),
            terminal_max_active_sessions: src.non_negative_u32(
                "WORKER_TERMINAL_MAX_ACTIVE_SESSIONS",
                DEFAULT_TERMINAL_MAX_ACTIVE_SESSIONS,
            ),
            echo_max_inflight: src.positive("WORKER_ECHO_MAX_INFLIGHT", DEFAULT_MAX_INFLIGHT)
                as i32,
            python_exec_max_inflight: src
                .positive("WORKER_PYTHON_EXEC_MAX_INFLIGHT", DEFAULT_MAX_INFLIGHT)
                as i32,
            terminal_exec_max_inflight: src
                .positive("WORKER_TERMINAL_EXEC_MAX_INFLIGHT", DEFAULT_MAX_INFLIGHT)
                as i32,
            terminal_resource_max_inflight: src.positive(
                "WORKER_TERMINAL_RESOURCE_MAX_INFLIGHT",
                DEFAULT_MAX_INFLIGHT,
            ) as i32,
            proxy_enabled: src.bool_value("WORKER_PROXY_ENABLED", false),
            proxy_listen_addr: src
                .string_value("WORKER_PROXY_LISTEN_ADDR", DEFAULT_PROXY_LISTEN_ADDR),
            proxy_advertise_addr: src.get("WORKER_PROXY_ADVERTISE_ADDR").trim().to_owned(),
            proxy_sandbox_ports: parse_proxy_ports(&src.get("WORKER_PROXY_SANDBOX_PORTS")),
            log_level: src.one_of(
                "WORKER_LOG_LEVEL",
                &["debug", "info", "warn", "error"],
                DEFAULT_LOG_LEVEL,
            ),
            log_format: src.one_of("WORKER_LOG_FORMAT", &["json", "text"], DEFAULT_LOG_FORMAT),
            log_add_source: src.bool_value("WORKER_LOG_ADD_SOURCE", DEFAULT_LOG_ADD_SOURCE),
        }
    }
}

fn parse_proxy_ports(raw: &str) -> Vec<u16> {
    let trimmed = raw.trim();
    let mut ports = if trimmed.starts_with('[') {
        match serde_json::from_str::<serde_json::Value>(trimmed) {
            Ok(serde_json::Value::Array(items)) => items
                .into_iter()
                .filter_map(parse_json_port)
                .collect::<Vec<_>>(),
            _ => Vec::new(),
        }
    } else {
        trimmed
            .split(',')
            .filter_map(|part| part.trim().parse::<u16>().ok())
            .filter(|port| *port > 0)
            .collect::<Vec<_>>()
    };
    ports.retain(|port| *port > 0);
    ports.sort_unstable();
    ports.dedup();
    ports
}

fn parse_json_port(value: serde_json::Value) -> Option<u16> {
    match value {
        serde_json::Value::Number(num) => num
            .as_u64()
            .and_then(|port| u16::try_from(port).ok())
            .filter(|port| *port > 0),
        serde_json::Value::String(text) => text.trim().parse::<u16>().ok().filter(|port| *port > 0),
        _ => None,
    }
}

fn parse_labels(raw: &str) -> BTreeMap<String, String> {
    if raw.trim_start().starts_with('{') {
        if let Ok(decoded) = serde_json::from_str::<BTreeMap<String, String>>(raw) {
            return decoded
                .into_iter()
                .filter_map(|(key, value)| {
                    let key = key.trim();
                    (!key.is_empty()).then(|| (key.to_owned(), value.trim().to_owned()))
                })
                .collect();
        }
    }

    let mut labels = BTreeMap::new();
    for part in raw.split(',') {
        let entry = part.trim();
        if entry.is_empty() {
            continue;
        }
        let Some((key, value)) = entry.split_once('=') else {
            continue;
        };
        let key = key.trim();
        if key.is_empty() {
            continue;
        }
        labels.insert(key.to_owned(), value.trim().to_owned());
    }
    labels
}

fn default_call_timeout_sec(heartbeat_interval_sec: u64) -> u64 {
    let heartbeat = heartbeat_interval_sec.max(DEFAULT_HEARTBEAT_INTERVAL_SEC);
    (heartbeat * 5).div_ceil(2)
}

#[cfg(test)]
impl Default for Config {
    fn default() -> Self {
        Self {
            config_file: None,
            console_grpc_target: DEFAULT_CONSOLE_TARGET.to_owned(),
            console_tls: false,
            worker_id: "worker-12345678".to_owned(),
            worker_secret: "secret".to_owned(),
            heartbeat_interval: Duration::from_secs(DEFAULT_HEARTBEAT_INTERVAL_SEC),
            heartbeat_jitter_pct: DEFAULT_HEARTBEAT_JITTER_PCT,
            call_timeout: Duration::from_secs(default_call_timeout_sec(
                DEFAULT_HEARTBEAT_INTERVAL_SEC,
            )),
            node_name: String::new(),
            labels: BTreeMap::new(),
            persistent_volume_enabled: false,
            boxlite_home: String::new(),
            python_exec_image: DEFAULT_PYTHON_EXEC_IMAGE.to_owned(),
            python_exec_memory_mib: DEFAULT_PYTHON_EXEC_MEMORY_MIB,
            python_exec_cpus: DEFAULT_PYTHON_EXEC_CPUS,
            python_exec_max_processes: DEFAULT_PYTHON_EXEC_MAX_PROCESSES,
            python_exec_disk_size_gb: DEFAULT_PYTHON_EXEC_DISK_SIZE_GB,
            terminal_exec_image: DEFAULT_TERMINAL_EXEC_IMAGE.to_owned(),
            terminal_exec_memory_mib: DEFAULT_TERMINAL_EXEC_MEMORY_MIB,
            terminal_exec_cpus: DEFAULT_TERMINAL_EXEC_CPUS,
            terminal_exec_max_processes: DEFAULT_TERMINAL_EXEC_MAX_PROCESSES,
            terminal_exec_disk_size_gb: DEFAULT_TERMINAL_EXEC_DISK_SIZE_GB,
            terminal_lease_min_sec: DEFAULT_TERMINAL_LEASE_MIN_SEC,
            terminal_lease_max_sec: DEFAULT_TERMINAL_LEASE_MAX_SEC,
            terminal_lease_default_sec: DEFAULT_TERMINAL_LEASE_DEFAULT_SEC,
            terminal_output_limit_bytes: DEFAULT_TERMINAL_OUTPUT_LIMIT_BYTES,
            terminal_export_max_bytes: 0,
            terminal_session_max_inflight: DEFAULT_TERMINAL_SESSION_MAX_INFLIGHT,
            terminal_max_active_sessions: DEFAULT_TERMINAL_MAX_ACTIVE_SESSIONS,
            echo_max_inflight: DEFAULT_MAX_INFLIGHT as i32,
            python_exec_max_inflight: DEFAULT_MAX_INFLIGHT as i32,
            terminal_exec_max_inflight: DEFAULT_MAX_INFLIGHT as i32,
            terminal_resource_max_inflight: DEFAULT_MAX_INFLIGHT as i32,
            proxy_enabled: false,
            proxy_listen_addr: DEFAULT_PROXY_LISTEN_ADDR.to_owned(),
            proxy_advertise_addr: String::new(),
            proxy_sandbox_ports: Vec::new(),
            log_level: DEFAULT_LOG_LEVEL.to_owned(),
            log_format: DEFAULT_LOG_FORMAT.to_owned(),
            log_add_source: DEFAULT_LOG_ADD_SOURCE,
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn config_from_env(vars: &[(&str, &str)]) -> Config {
        Config::from_source(&Source::from_env_map(vars.iter().copied()))
    }

    #[test]
    fn load_uses_dynamic_call_timeout_by_default() {
        let cfg = config_from_env(&[("WORKER_HEARTBEAT_INTERVAL_SEC", "7")]);
        assert_eq!(cfg.call_timeout, Duration::from_secs(18));
    }

    #[test]
    fn load_parses_and_clamps_terminal_lease_values() {
        let cfg = config_from_env(&[
            ("WORKER_TERMINAL_LEASE_MIN_SEC", "120"),
            ("WORKER_TERMINAL_LEASE_MAX_SEC", "90"),
            ("WORKER_TERMINAL_LEASE_DEFAULT_SEC", "500"),
        ]);
        assert_eq!(cfg.terminal_lease_min_sec, 120);
        assert_eq!(cfg.terminal_lease_max_sec, 120);
        assert_eq!(cfg.terminal_lease_default_sec, 120);
    }

    #[test]
    fn load_uses_boxlite_specific_defaults() {
        let cfg = config_from_env(&[("WORKER_LABELS", "region=cn, owner = team-a, invalid")]);
        assert_eq!(cfg.python_exec_image, DEFAULT_PYTHON_EXEC_IMAGE);
        assert_eq!(cfg.terminal_exec_image, DEFAULT_TERMINAL_EXEC_IMAGE);
        assert_eq!(cfg.labels.get("region"), Some(&"cn".to_owned()));
        assert_eq!(cfg.labels.get("owner"), Some(&"team-a".to_owned()));
    }

    #[test]
    fn load_parses_terminal_max_active_sessions() {
        assert_eq!(
            config_from_env(&[("WORKER_TERMINAL_MAX_ACTIVE_SESSIONS", "0")])
                .terminal_max_active_sessions,
            0
        );
        assert_eq!(
            config_from_env(&[("WORKER_TERMINAL_MAX_ACTIVE_SESSIONS", "12")])
                .terminal_max_active_sessions,
            12
        );
        assert_eq!(
            config_from_env(&[("WORKER_TERMINAL_MAX_ACTIVE_SESSIONS", "-1")])
                .terminal_max_active_sessions,
            DEFAULT_TERMINAL_MAX_ACTIVE_SESSIONS
        );
    }

    #[test]
    fn load_parses_disk_size_gb() {
        let defaults = config_from_env(&[]);
        assert_eq!(defaults.python_exec_disk_size_gb, 0);
        assert_eq!(defaults.terminal_exec_disk_size_gb, 0);

        let configured = config_from_env(&[
            ("WORKER_PYTHON_EXEC_DISK_SIZE_GB", "2"),
            ("WORKER_TERMINAL_EXEC_DISK_SIZE_GB", "10"),
        ]);
        assert_eq!(configured.python_exec_disk_size_gb, 2);
        assert_eq!(configured.terminal_exec_disk_size_gb, 10);

        let fallback = config_from_env(&[
            ("WORKER_PYTHON_EXEC_DISK_SIZE_GB", "0"),
            ("WORKER_TERMINAL_EXEC_DISK_SIZE_GB", "-4"),
        ]);
        assert_eq!(fallback.python_exec_disk_size_gb, 0);
        assert_eq!(fallback.terminal_exec_disk_size_gb, 0);
    }

    #[test]
    fn parse_labels_preserves_commas_in_json_values() {
        let labels = parse_labels(r#"{"description":"gpu,shared","region":"cn"}"#);

        assert_eq!(labels.get("description"), Some(&"gpu,shared".to_owned()));
        assert_eq!(labels.get("region"), Some(&"cn".to_owned()));
    }

    #[test]
    fn parse_proxy_ports_accepts_toml_array_encoding_and_csv() {
        assert_eq!(parse_proxy_ports("[8080,3000,8080,0]"), vec![3000, 8080]);
        assert_eq!(parse_proxy_ports("[3000, 8080, 70000]"), vec![3000, 8080]);
        assert_eq!(parse_proxy_ports(r#"["3000", "8080"]"#), vec![3000, 8080]);
        assert_eq!(
            parse_proxy_ports(r#"[3000, "bad", 8080, -1, null, true, 0]"#),
            vec![3000, 8080]
        );
        assert_eq!(parse_proxy_ports("3000, 8080"), vec![3000, 8080]);
        assert_eq!(
            parse_proxy_ports("8080, 3000,invalid,8080"),
            vec![3000, 8080]
        );
    }

    #[test]
    fn load_parses_proxy_sandbox_ports_from_toml_file() {
        let path = std::env::temp_dir().join(format!(
            "obx-boxlite-config-ports-{}.toml",
            uuid::Uuid::new_v4()
        ));
        std::fs::write(&path, "proxy_sandbox_ports = [8080, 3000]\n").expect("write toml");

        let source = Source::from_file(&path)
            .expect("load toml")
            .with_empty_env();
        let cfg = Config::from_source(&source);

        let _ = std::fs::remove_file(&path);
        assert_eq!(cfg.config_file, Some(path.to_string_lossy().into_owned()));
        assert_eq!(cfg.proxy_sandbox_ports, vec![3000, 8080]);
    }
}
