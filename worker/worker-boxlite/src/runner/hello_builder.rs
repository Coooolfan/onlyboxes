use std::collections::HashMap;

use crate::config::Config;
use crate::proto::registryv1::{CapabilityDeclaration, ConnectHello, TerminalSessionCapacity};

use super::{
    validate_terminal_max_active_sessions, RunnerError, ECHO_CAPABILITY_NAME,
    PYTHON_EXEC_CAPABILITY_DECLARED, TERMINAL_EXEC_CAPABILITY_DECLARED,
    TERMINAL_LEASE_RENEW_CAPABILITY_DECLARED, TERMINAL_RESOURCE_CAPABILITY_DECLARED,
};

pub(crate) fn build_hello(
    cfg: &Config,
    active_session_count: i32,
) -> Result<ConnectHello, RunnerError> {
    validate_terminal_max_active_sessions(cfg.terminal_max_active_sessions)?;
    if active_session_count < 0 {
        return Err(RunnerError::Message(
            "terminal active session count must be non-negative".to_owned(),
        ));
    }

    let node_name = if cfg.node_name.trim().is_empty() {
        let suffix = cfg.worker_id.chars().take(8).collect::<String>();
        format!("worker-boxlite-{suffix}")
    } else {
        cfg.node_name.trim().to_owned()
    };

    let mut labels = HashMap::with_capacity(cfg.labels.len());
    for (key, value) in &cfg.labels {
        if key.trim() == super::PROXY_ENDPOINT_LABEL {
            continue;
        }
        labels.insert(key.clone(), value.clone());
    }
    if cfg.proxy_enabled {
        labels.insert(
            super::PROXY_ENDPOINT_LABEL.to_owned(),
            cfg.proxy_advertise_addr.trim().to_owned(),
        );
    }

    let capabilities = [
        (ECHO_CAPABILITY_NAME, cfg.echo_max_inflight),
        (
            PYTHON_EXEC_CAPABILITY_DECLARED,
            cfg.python_exec_max_inflight,
        ),
        (
            TERMINAL_EXEC_CAPABILITY_DECLARED,
            cfg.terminal_exec_max_inflight,
        ),
        (
            TERMINAL_LEASE_RENEW_CAPABILITY_DECLARED,
            cfg.terminal_exec_max_inflight,
        ),
        (
            TERMINAL_RESOURCE_CAPABILITY_DECLARED,
            cfg.terminal_resource_max_inflight,
        ),
    ]
    .into_iter()
    .map(|(name, max_inflight)| CapabilityDeclaration {
        name: name.to_owned(),
        max_inflight,
    })
    .collect();
    Ok(ConnectHello {
        supports_managed_volumes: cfg.persistent_volume_enabled,
        node_id: cfg.worker_id.clone(),
        node_name,
        executor_kind: crate::config::EXECUTOR_KIND.to_owned(),
        labels,
        version: crate::buildinfo::version().to_owned(),
        capabilities,
        worker_secret: cfg.worker_secret.clone(),
        terminal_session_capacity: Some(TerminalSessionCapacity {
            max_active_sessions: cfg.terminal_max_active_sessions as i32,
            active_session_count,
        }),
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::config::Config;

    #[test]
    fn build_hello_contains_expected_capabilities_and_capacity() {
        let cfg = Config {
            terminal_max_active_sessions: 12,
            ..Default::default()
        };
        let hello = build_hello(&cfg, 7).expect("build hello");
        assert_eq!(hello.node_name, "worker-boxlite-worker-1");
        assert_eq!(hello.capabilities.len(), 5);
        assert_eq!(hello.capabilities[0].name, "echo");
        assert_eq!(hello.capabilities[1].name, "pythonExec");
        assert_eq!(hello.capabilities[2].name, "terminalExec");
        assert_eq!(hello.capabilities[3].name, "terminalLeaseRenew");
        assert_eq!(hello.capabilities[4].name, "terminalResource");
        let capacity = hello
            .terminal_session_capacity
            .expect("terminal capacity declaration");
        assert_eq!(capacity.max_active_sessions, 12);
        assert_eq!(capacity.active_session_count, 7);
    }

    #[test]
    fn hello_advertises_storage_only_when_enabled() {
        let mut cfg = Config::default();
        assert!(!build_hello(&cfg, 0).unwrap().supports_managed_volumes);
        cfg.persistent_volume_enabled = true;
        assert!(build_hello(&cfg, 0).unwrap().supports_managed_volumes);
    }

    #[test]
    fn build_hello_advertises_explicit_unlimited_capacity() {
        let hello = build_hello(&Config::default(), 0).expect("build hello");
        let capacity = hello
            .terminal_session_capacity
            .expect("terminal capacity declaration");
        assert_eq!(capacity.max_active_sessions, 0);
    }

    #[test]
    fn build_hello_advertises_proxy_endpoint_when_enabled() {
        let mut cfg = Config {
            proxy_enabled: true,
            proxy_advertise_addr: "10.0.2.16:8091".to_owned(),
            ..Default::default()
        };
        cfg.labels.insert(
            super::super::PROXY_ENDPOINT_LABEL.to_owned(),
            "forged:1".to_owned(),
        );
        let hello = build_hello(&cfg, 0).expect("build hello");
        assert_eq!(
            hello
                .labels
                .get(super::super::PROXY_ENDPOINT_LABEL)
                .map(String::as_str),
            Some("10.0.2.16:8091")
        );
    }

    #[test]
    fn build_hello_rejects_invalid_active_count() {
        assert!(build_hello(&Config::default(), -1).is_err());
    }
}
