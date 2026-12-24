use serde::{de::DeserializeOwned, Deserialize, Serialize};

use crate::boxlite_runtime::{self, BoxliteCommandError, PythonExecRunResult};
use crate::config::Config;
use crate::proto::registryv1::{
    connect_request, CommandDispatch, CommandError, CommandResult, ConnectRequest,
};

use super::terminal_session_manager::{
    shared_terminal_session_manager, TerminalExecRequest, TerminalExecRunResult,
    TerminalLeaseRenewRequest, TerminalLeaseRenewResult, TerminalOperationError,
    TerminalResourceRequest, TerminalResourceRunResult,
};
use super::{
    ECHO_CAPABILITY_NAME, PYTHON_EXEC_CAPABILITY_NAME, TERMINAL_EXEC_CAPABILITY_NAME,
    TERMINAL_LEASE_RENEW_CAPABILITY_NAME, TERMINAL_RESOURCE_CAPABILITY_NAME,
};

#[derive(Debug, Deserialize, Serialize)]
struct EchoPayload {
    message: String,
}

#[derive(Debug, Deserialize)]
struct PythonExecPayload {
    code: String,
}

static DEFAULT_CAPABILITY_RUNTIME: DefaultCapabilityRuntime = DefaultCapabilityRuntime;

pub(crate) async fn build_command_result(
    cfg: &Config,
    dispatch: CommandDispatch,
) -> ConnectRequest {
    build_command_result_with_runtime(cfg, dispatch, &DEFAULT_CAPABILITY_RUNTIME).await
}

async fn build_command_result_with_runtime<R>(
    cfg: &Config,
    dispatch: CommandDispatch,
    runtime: &R,
) -> ConnectRequest
where
    R: CapabilityRuntime + Sync,
{
    let command_id = dispatch.command_id.trim().to_owned();
    if command_id.is_empty() {
        return command_error_result("", "invalid_command_id", "command_id is required");
    }

    if dispatch.deadline_unix_ms > 0
        && boxlite_runtime::remaining_until_deadline(dispatch.deadline_unix_ms)
            .is_some_and(|duration| duration.is_zero())
    {
        return command_error_result(
            &command_id,
            "deadline_exceeded",
            "command deadline exceeded",
        );
    }

    let capability = dispatch.capability.trim().to_ascii_lowercase();
    match capability.as_str() {
        ECHO_CAPABILITY_NAME => build_echo_result(&command_id, &dispatch.payload_json),
        PYTHON_EXEC_CAPABILITY_NAME => {
            build_python_exec_result(
                cfg,
                &command_id,
                &dispatch.payload_json,
                dispatch.deadline_unix_ms,
                runtime,
            )
            .await
        }
        TERMINAL_EXEC_CAPABILITY_NAME => {
            build_terminal_exec_result(
                cfg,
                &command_id,
                &dispatch.payload_json,
                dispatch.deadline_unix_ms,
                runtime,
            )
            .await
        }
        TERMINAL_LEASE_RENEW_CAPABILITY_NAME => {
            build_terminal_lease_renew_result(cfg, &command_id, &dispatch.payload_json, runtime)
                .await
        }
        TERMINAL_RESOURCE_CAPABILITY_NAME => {
            build_terminal_resource_result(
                cfg,
                &command_id,
                &dispatch.payload_json,
                dispatch.deadline_unix_ms,
                runtime,
            )
            .await
        }
        "volumelifecycle" => {
            if dispatch.deadline_unix_ms <= 0
                || serde_json::from_slice::<serde::de::IgnoredAny>(&dispatch.payload_json).is_err()
            {
                return command_error_result(
                    &command_id,
                    "invalid_payload",
                    "invalid volume operation",
                );
            }
            match crate::volume::manage(&dispatch.payload_json, dispatch.deadline_unix_ms).await {
                Ok(payload_json) => command_raw_json_result(&command_id, payload_json),
                Err(crate::volume::VolumeError::InUse) => {
                    command_error_result(&command_id, "volume_in_use", "volume is in use")
                }
                Err(err @ crate::volume::VolumeError::NoNbdDevice) => {
                    command_error_result(&command_id, "volume_no_nbd_device", &err.to_string())
                }
                Err(error) => {
                    tracing::warn!(%error, "volume operation failed");
                    command_error_result(
                        &command_id,
                        "volume_operation_failed",
                        "storage operation could not be completed",
                    )
                }
            }
        }
        _ => command_error_result(
            &command_id,
            "unsupported_capability",
            &format!("capability {:?} is not supported", dispatch.capability),
        ),
    }
}

fn finish_terminal_op<T: Serialize>(
    command_id: &str,
    label: &str,
    fail_prefix: &str,
    result: Result<T, TerminalOperationError>,
) -> ConnectRequest {
    match result {
        Ok(value) => command_json_result(command_id, &value, label),
        Err(TerminalOperationError::DeadlineExceeded) => {
            command_error_result(command_id, "deadline_exceeded", "command deadline exceeded")
        }
        Err(TerminalOperationError::Terminal(err)) => {
            command_error_result(command_id, err.code(), &err.to_string())
        }
        Err(TerminalOperationError::ExecutionFailed(message)) => command_error_result(
            command_id,
            "execution_failed",
            &format!("{fail_prefix}: {message}"),
        ),
    }
}

async fn build_terminal_lease_renew_result<R: CapabilityRuntime + Sync>(
    cfg: &Config,
    command_id: &str,
    payload: &[u8],
    runtime: &R,
) -> ConnectRequest {
    let decoded = match serde_json::from_slice::<TerminalLeaseRenewRequest>(payload) {
        Ok(decoded) if !decoded.session_id.trim().is_empty() && decoded.lease_ttl_sec > 0 => {
            decoded
        }
        _ => {
            return command_error_result(
                command_id,
                "invalid_payload",
                "payload_json is not valid terminalLeaseRenew payload",
            )
        }
    };
    finish_terminal_op(
        command_id,
        "terminalLeaseRenew",
        "terminalLeaseRenew failed",
        runtime.run_terminal_lease_renew(cfg, decoded).await,
    )
}

async fn build_python_exec_result<R: CapabilityRuntime + Sync>(
    cfg: &Config,
    command_id: &str,
    payload: &[u8],
    deadline_unix_ms: i64,
    runtime: &R,
) -> ConnectRequest {
    let decoded = match parse_python_exec_payload(payload) {
        Ok(decoded) => decoded,
        Err(msg) => return command_error_result(command_id, "invalid_payload", msg),
    };

    match runtime
        .run_python_exec(cfg, &decoded.code, deadline_unix_ms)
        .await
    {
        Ok(exec_result) => command_json_result(command_id, &exec_result, "pythonExec"),
        Err(BoxliteCommandError::DeadlineExceeded) => {
            command_error_result(command_id, "deadline_exceeded", "command deadline exceeded")
        }
        Err(BoxliteCommandError::MissingBox) => command_error_result(
            command_id,
            "execution_failed",
            "pythonExec execution failed: pythonExec box not found",
        ),
        Err(BoxliteCommandError::ExecutionFailed(message)) => command_error_result(
            command_id,
            "execution_failed",
            &format!("pythonExec execution failed: {message}"),
        ),
    }
}

async fn build_terminal_exec_result<R: CapabilityRuntime + Sync>(
    cfg: &Config,
    command_id: &str,
    payload: &[u8],
    deadline_unix_ms: i64,
    runtime: &R,
) -> ConnectRequest {
    let mut decoded = match parse_terminal_exec_payload(payload) {
        Ok(decoded) => decoded,
        Err(msg) => return command_error_result(command_id, "invalid_payload", msg),
    };

    if let Err(error) = crate::volume::verify_backend(&decoded.volume_backend) {
        tracing::warn!(%error, "volume backend verification failed");
        return command_error_result(
            command_id,
            "volume_unavailable",
            "persistent storage is unavailable",
        );
    }

    decoded.deadline_unix_ms = deadline_unix_ms;
    finish_terminal_op(
        command_id,
        "terminalExec",
        "terminalExec execution failed",
        runtime.run_terminal_exec(cfg, decoded).await,
    )
}

async fn build_terminal_resource_result<R: CapabilityRuntime + Sync>(
    cfg: &Config,
    command_id: &str,
    payload: &[u8],
    deadline_unix_ms: i64,
    runtime: &R,
) -> ConnectRequest {
    let mut decoded = match parse_terminal_resource_payload(payload) {
        Ok(decoded) => decoded,
        Err(msg) => return command_error_result(command_id, "invalid_payload", msg),
    };

    decoded.deadline_unix_ms = deadline_unix_ms;
    finish_terminal_op(
        command_id,
        "terminalResource",
        "terminalResource execution failed",
        runtime.run_terminal_resource(cfg, decoded).await,
    )
}

fn build_echo_result(command_id: &str, payload: &[u8]) -> ConnectRequest {
    let decoded: EchoPayload = match serde_json::from_slice(payload) {
        Ok(decoded) => decoded,
        Err(_) => {
            return command_error_result(
                command_id,
                "invalid_payload",
                "payload_json is not valid echo payload",
            )
        }
    };
    if decoded.message.trim().is_empty() {
        return command_error_result(command_id, "invalid_payload", "echo payload is required");
    }

    command_json_result(command_id, &decoded, "echo")
}

fn decode_json_payload<T: DeserializeOwned>(
    payload: &[u8],
    empty_err: &'static str,
    invalid_err: &'static str,
) -> Result<T, &'static str> {
    if payload.is_empty() {
        return Err(empty_err);
    }
    serde_json::from_slice(payload).map_err(|_| invalid_err)
}

fn parse_python_exec_payload(payload: &[u8]) -> Result<PythonExecPayload, &'static str> {
    let decoded: PythonExecPayload = decode_json_payload(
        payload,
        "pythonExec payload is required",
        "payload_json is not valid pythonExec payload",
    )?;
    if decoded.code.trim().is_empty() {
        return Err("pythonExec code is required");
    }
    Ok(decoded)
}

fn parse_terminal_exec_payload(payload: &[u8]) -> Result<TerminalExecRequest, &'static str> {
    let decoded: TerminalExecRequest = decode_json_payload(
        payload,
        "terminalExec payload is required",
        "payload_json is not valid terminalExec payload",
    )?;
    if decoded.command.trim().is_empty() {
        return Err("terminalExec command is required");
    }
    Ok(decoded)
}

fn parse_terminal_resource_payload(
    payload: &[u8],
) -> Result<TerminalResourceRequest, &'static str> {
    let decoded: TerminalResourceRequest = decode_json_payload(
        payload,
        "terminalResource payload is required",
        "payload_json is not valid terminalResource payload",
    )?;
    if decoded.session_id.trim().is_empty() || decoded.file_path.trim().is_empty() {
        return Err("terminalResource session_id and file_path are required");
    }
    if decoded.action.trim().eq_ignore_ascii_case("export") && decoded.signed_url.trim().is_empty()
    {
        return Err("terminalResource signed_url is required for export");
    }
    Ok(decoded)
}

fn connect_request_from_result(result: CommandResult) -> ConnectRequest {
    ConnectRequest {
        payload: Some(connect_request::Payload::CommandResult(result)),
    }
}

fn command_raw_json_result(command_id: &str, payload_json: Vec<u8>) -> ConnectRequest {
    connect_request_from_result(CommandResult {
        command_id: command_id.to_owned(),
        error: None,
        payload_json,
        completed_unix_ms: boxlite_runtime::now_unix_ms(),
    })
}

fn command_json_result<T: Serialize>(command_id: &str, value: &T, label: &str) -> ConnectRequest {
    match serde_json::to_vec(value) {
        Ok(encoded) => command_raw_json_result(command_id, encoded),
        Err(_) => command_error_result(
            command_id,
            "encode_failed",
            &format!("failed to encode {label} payload"),
        ),
    }
}

fn command_error_result(command_id: &str, code: &str, message: &str) -> ConnectRequest {
    connect_request_from_result(CommandResult {
        command_id: command_id.to_owned(),
        error: Some(CommandError {
            code: code.to_owned(),
            message: message.to_owned(),
        }),
        payload_json: Vec::new(),
        completed_unix_ms: boxlite_runtime::now_unix_ms(),
    })
}

pub(crate) fn command_dispatch_summary_for_log(capability: &str, payload: &[u8]) -> String {
    let parse_failed = || format!("payload_len={} summary=parse_failed", payload.len());

    match capability.trim().to_ascii_lowercase().as_str() {
        ECHO_CAPABILITY_NAME => match serde_json::from_slice::<EchoPayload>(payload) {
            Ok(decoded) if !decoded.message.trim().is_empty() => {
                format!("message_len={}", decoded.message.len())
            }
            _ => parse_failed(),
        },
        PYTHON_EXEC_CAPABILITY_NAME => match parse_python_exec_payload(payload) {
            Ok(decoded) => format!("code_len={}", decoded.code.len()),
            Err(_) => parse_failed(),
        },
        TERMINAL_EXEC_CAPABILITY_NAME => match parse_terminal_exec_payload(payload) {
            Ok(decoded) => {
                let lease_ttl = decoded
                    .lease_ttl_sec
                    .map(|value| value.to_string())
                    .unwrap_or_else(|| "default".to_owned());
                format!(
                    "command_len={} session_id_present={} create_if_missing={} lease_ttl_sec={}",
                    decoded.command.len(),
                    !decoded.session_id.trim().is_empty(),
                    decoded.create_if_missing,
                    lease_ttl
                )
            }
            Err(_) => parse_failed(),
        },
        TERMINAL_LEASE_RENEW_CAPABILITY_NAME => {
            match serde_json::from_slice::<TerminalLeaseRenewRequest>(payload) {
                Ok(decoded)
                    if !decoded.session_id.trim().is_empty() && decoded.lease_ttl_sec > 0 =>
                {
                    format!(
                        "session_id_present=true lease_ttl_sec={}",
                        decoded.lease_ttl_sec
                    )
                }
                _ => parse_failed(),
            }
        }
        TERMINAL_RESOURCE_CAPABILITY_NAME => {
            match serde_json::from_slice::<TerminalResourceRequest>(payload) {
                Ok(decoded)
                    if !decoded.session_id.trim().is_empty()
                        && !decoded.file_path.trim().is_empty() =>
                {
                    let action = match decoded.action.trim().to_ascii_lowercase().as_str() {
                        "" => "default",
                        "validate" => "validate",
                        "read" => "read",
                        "export" => "export",
                        _ => "invalid",
                    };
                    format!(
                        "action={} session_id_present=true file_path_len={}",
                        action,
                        decoded.file_path.len()
                    )
                }
                _ => parse_failed(),
            }
        }
        "volumelifecycle" => {
            #[derive(Deserialize)]
            struct VolumeOperation {
                operation: String,
            }
            match serde_json::from_slice::<VolumeOperation>(payload) {
                Ok(req) => format!("operation={:?}", req.operation),
                Err(_) => parse_failed(),
            }
        }
        _ => format!(
            "payload_len={} summary=unsupported_capability",
            payload.len()
        ),
    }
}

struct DefaultCapabilityRuntime;

trait CapabilityRuntime {
    async fn run_python_exec(
        &self,
        cfg: &Config,
        code: &str,
        deadline_unix_ms: i64,
    ) -> Result<PythonExecRunResult, BoxliteCommandError>;

    async fn run_terminal_exec(
        &self,
        cfg: &Config,
        req: TerminalExecRequest,
    ) -> Result<TerminalExecRunResult, TerminalOperationError>;

    async fn run_terminal_lease_renew(
        &self,
        cfg: &Config,
        req: TerminalLeaseRenewRequest,
    ) -> Result<TerminalLeaseRenewResult, TerminalOperationError> {
        shared_terminal_session_manager(cfg).renew_lease(req).await
    }

    async fn run_terminal_resource(
        &self,
        cfg: &Config,
        req: TerminalResourceRequest,
    ) -> Result<TerminalResourceRunResult, TerminalOperationError>;
}

impl CapabilityRuntime for DefaultCapabilityRuntime {
    async fn run_python_exec(
        &self,
        cfg: &Config,
        code: &str,
        deadline_unix_ms: i64,
    ) -> Result<PythonExecRunResult, BoxliteCommandError> {
        boxlite_runtime::run_python_exec(cfg, code, deadline_unix_ms).await
    }

    async fn run_terminal_exec(
        &self,
        cfg: &Config,
        req: TerminalExecRequest,
    ) -> Result<TerminalExecRunResult, TerminalOperationError> {
        shared_terminal_session_manager(cfg).execute(req).await
    }

    async fn run_terminal_resource(
        &self,
        cfg: &Config,
        req: TerminalResourceRequest,
    ) -> Result<TerminalResourceRunResult, TerminalOperationError> {
        shared_terminal_session_manager(cfg)
            .resolve_resource(req)
            .await
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[derive(Default)]
    struct MockCapabilityRuntime {
        python: Option<Result<PythonExecRunResult, BoxliteCommandError>>,
        terminal_err: Option<TerminalOperationError>,
    }

    impl CapabilityRuntime for MockCapabilityRuntime {
        async fn run_python_exec(
            &self,
            _cfg: &Config,
            code: &str,
            _deadline_unix_ms: i64,
        ) -> Result<PythonExecRunResult, BoxliteCommandError> {
            if let Some(result) = &self.python {
                return result.clone();
            }
            Ok(PythonExecRunResult {
                output: format!("ran:{code}"),
                stderr: String::new(),
                exit_code: 0,
            })
        }

        async fn run_terminal_exec(
            &self,
            _cfg: &Config,
            req: TerminalExecRequest,
        ) -> Result<TerminalExecRunResult, TerminalOperationError> {
            if let Some(err) = &self.terminal_err {
                return Err(err.clone());
            }
            Ok(TerminalExecRunResult {
                session_id: if req.session_id.is_empty() {
                    "sess-1".to_owned()
                } else {
                    req.session_id
                },
                created: true,
                stdout: "hello\n".to_owned(),
                stderr: String::new(),
                exit_code: 0,
                stdout_truncated: false,
                stderr_truncated: false,
                lease_expires_unix_ms: 123456789,
            })
        }

        async fn run_terminal_lease_renew(
            &self,
            _cfg: &Config,
            req: TerminalLeaseRenewRequest,
        ) -> Result<TerminalLeaseRenewResult, TerminalOperationError> {
            Ok(TerminalLeaseRenewResult {
                session_id: req.session_id,
                lease_expires_unix_ms: 123456789,
            })
        }

        async fn run_terminal_resource(
            &self,
            _cfg: &Config,
            req: TerminalResourceRequest,
        ) -> Result<TerminalResourceRunResult, TerminalOperationError> {
            if req.file_path == "/with-headers" {
                assert_eq!(
                    req.headers.get("x-amz-acl").map(String::as_str),
                    Some("public-read")
                );
            }
            Ok(TerminalResourceRunResult {
                session_id: req.session_id,
                file_path: req.file_path,
                mime_type: "text/plain".to_owned(),
                size_bytes: 3,
                blob: b"abc".to_vec(),
            })
        }
    }

    fn dispatch(command_id: &str, capability: &str, payload_json: &[u8]) -> CommandDispatch {
        CommandDispatch {
            command_id: command_id.to_owned(),
            capability: capability.to_owned(),
            payload_json: payload_json.to_vec(),
            deadline_unix_ms: 0,
        }
    }

    fn unwrap_command_result(request: ConnectRequest) -> CommandResult {
        let connect_request::Payload::CommandResult(result) = request.payload.unwrap() else {
            panic!("expected command_result payload");
        };
        result
    }

    #[tokio::test]
    async fn build_command_result_round_trips_echo_payload() {
        let request = build_command_result(
            &Config::default(),
            dispatch("cmd-1", "echo", br#"{"message":"hello"}"#),
        )
        .await;

        let result = unwrap_command_result(request);
        assert!(result.error.is_none());
        assert_eq!(result.payload_json, br#"{"message":"hello"}"#.to_vec());
    }

    #[tokio::test]
    async fn build_command_result_rejects_invalid_python_payload() {
        let request = build_command_result(
            &Config::default(),
            dispatch("cmd-2", "pythonExec", br#"{"code":"   "}"#),
        )
        .await;

        let result = unwrap_command_result(request);
        assert_eq!(result.error.unwrap().code, "invalid_payload");
    }

    #[tokio::test]
    async fn build_command_result_encodes_python_exec_success() {
        let runtime = MockCapabilityRuntime {
            python: Some(Ok(PythonExecRunResult {
                output: "hi\n".to_owned(),
                stderr: "warn\n".to_owned(),
                exit_code: 0,
            })),
            ..Default::default()
        };
        let request = build_command_result_with_runtime(
            &Config::default(),
            dispatch("cmd-py-1", "pythonExec", br#"{"code":"print('hi')"}"#),
            &runtime,
        )
        .await;

        let result = unwrap_command_result(request);
        assert!(result.error.is_none());
        assert_eq!(
            serde_json::from_slice::<serde_json::Value>(&result.payload_json).unwrap(),
            serde_json::json!({
                "output": "hi\n",
                "stderr": "warn\n",
                "exit_code": 0
            })
        );
    }

    #[tokio::test]
    async fn build_command_result_keeps_python_exec_non_zero_exit_in_payload() {
        let runtime = MockCapabilityRuntime {
            python: Some(Ok(PythonExecRunResult {
                output: String::new(),
                stderr: "boom\n".to_owned(),
                exit_code: 2,
            })),
            ..Default::default()
        };
        let request = build_command_result_with_runtime(
            &Config::default(),
            dispatch(
                "cmd-py-2",
                "pythonExec",
                br#"{"code":"raise SystemExit(2)"}"#,
            ),
            &runtime,
        )
        .await;

        let result = unwrap_command_result(request);
        assert!(result.error.is_none());
        assert_eq!(
            serde_json::from_slice::<serde_json::Value>(&result.payload_json).unwrap(),
            serde_json::json!({
                "output": "",
                "stderr": "boom\n",
                "exit_code": 2
            })
        );
    }

    #[tokio::test]
    async fn build_command_result_maps_python_exec_deadline_exceeded() {
        let runtime = MockCapabilityRuntime {
            python: Some(Err(BoxliteCommandError::DeadlineExceeded)),
            ..Default::default()
        };
        let request = build_command_result_with_runtime(
            &Config::default(),
            dispatch("cmd-py-3", "pythonExec", br#"{"code":"while True: pass"}"#),
            &runtime,
        )
        .await;

        let error = unwrap_command_result(request)
            .error
            .expect("expected deadline error");
        assert_eq!(error.code, "deadline_exceeded");
        assert_eq!(error.message, "command deadline exceeded");
    }

    #[tokio::test]
    async fn build_command_result_maps_python_exec_missing_box_to_execution_failed() {
        let runtime = MockCapabilityRuntime {
            python: Some(Err(BoxliteCommandError::MissingBox)),
            ..Default::default()
        };
        let request = build_command_result_with_runtime(
            &Config::default(),
            dispatch("cmd-py-4", "pythonExec", br#"{"code":"print('hi')"}"#),
            &runtime,
        )
        .await;

        let error = unwrap_command_result(request)
            .error
            .expect("expected execution_failed");
        assert_eq!(error.code, "execution_failed");
        assert_eq!(
            error.message,
            "pythonExec execution failed: pythonExec box not found"
        );
    }

    #[tokio::test]
    async fn build_command_result_maps_python_exec_execution_failed() {
        let runtime = MockCapabilityRuntime {
            python: Some(Err(BoxliteCommandError::ExecutionFailed(
                "python crashed".to_owned(),
            ))),
            ..Default::default()
        };
        let request = build_command_result_with_runtime(
            &Config::default(),
            dispatch("cmd-py-5", "pythonExec", br#"{"code":"print('hi')"}"#),
            &runtime,
        )
        .await;

        let error = unwrap_command_result(request)
            .error
            .expect("expected execution_failed");
        assert_eq!(error.code, "execution_failed");
        assert_eq!(error.message, "pythonExec execution failed: python crashed");
    }

    #[tokio::test]
    async fn build_command_result_encodes_terminal_exec_result() {
        let request = build_command_result_with_runtime(
            &Config::default(),
            dispatch("cmd-term-1", "terminalExec", br#"{"command":"echo hello"}"#),
            &MockCapabilityRuntime::default(),
        )
        .await;

        let result = unwrap_command_result(request);
        assert!(result.error.is_none());
        let decoded: TerminalExecRunResult = serde_json::from_slice(&result.payload_json).unwrap();
        assert_eq!(decoded.session_id, "sess-1");
        assert_eq!(decoded.stdout, "hello\n");
    }

    #[tokio::test]
    async fn build_command_result_encodes_terminal_lease_renew_result() {
        let request = build_command_result_with_runtime(
            &Config::default(),
            dispatch(
                "cmd-renew-1",
                "terminalLeaseRenew",
                br#"{"session_id":"sess-1","lease_ttl_sec":300}"#,
            ),
            &MockCapabilityRuntime::default(),
        )
        .await;

        let result = unwrap_command_result(request);
        assert!(result.error.is_none());
        let decoded: TerminalLeaseRenewResult =
            serde_json::from_slice(&result.payload_json).unwrap();
        assert_eq!(decoded.session_id, "sess-1");
        assert_eq!(decoded.lease_expires_unix_ms, 123456789);
    }

    #[tokio::test]
    async fn build_command_result_preserves_terminal_capacity_error() {
        let runtime = MockCapabilityRuntime {
            terminal_err: Some(
                super::super::terminal_session_manager::TerminalExecError::new(
                    super::super::terminal_session_manager::TERMINAL_EXEC_CODE_SESSION_CAPACITY_EXCEEDED,
                    super::super::terminal_session_manager::TERMINAL_EXEC_CAPACITY_MESSAGE,
                )
                .into(),
            ),
            ..Default::default()
        };
        let request = build_command_result_with_runtime(
            &Config::default(),
            dispatch(
                "cmd-term-capacity",
                "terminalExec",
                br#"{"command":"pwd","session_id":"new","create_if_missing":true}"#,
            ),
            &runtime,
        )
        .await;

        let error = unwrap_command_result(request)
            .error
            .expect("expected capacity error");
        assert_eq!(error.code, "session_capacity_exceeded");
        assert_eq!(error.message, "terminal session capacity exceeded");
    }

    #[tokio::test]
    async fn build_command_result_encodes_terminal_resource_result() {
        let request = build_command_result_with_runtime(
            &Config::default(),
            dispatch(
                "cmd-term-res-1",
                "terminalResource",
                br#"{"session_id":"sess-1","file_path":"app/main.py","action":"read"}"#,
            ),
            &MockCapabilityRuntime::default(),
        )
        .await;

        let result = unwrap_command_result(request);
        assert!(result.error.is_none());
        assert_eq!(
            serde_json::from_slice::<serde_json::Value>(&result.payload_json).unwrap(),
            serde_json::json!({
                "session_id": "sess-1",
                "file_path": "app/main.py",
                "mime_type": "text/plain",
                "size_bytes": 3,
                "blob": "YWJj"
            })
        );
        let decoded: TerminalResourceRunResult =
            serde_json::from_slice(&result.payload_json).unwrap();
        assert_eq!(decoded.session_id, "sess-1");
        assert_eq!(decoded.file_path, "app/main.py");
        assert_eq!(decoded.blob, b"abc");
    }

    #[tokio::test]
    async fn build_command_result_forwards_terminal_resource_headers() {
        let request = build_command_result_with_runtime(
            &Config::default(),
            dispatch(
                "cmd-term-res-headers",
                "terminalResource",
                br#"{"session_id":"sess-1","file_path":"/with-headers","action":"export","signed_url":"https://uploads.example.com/put","headers":{"x-amz-acl":"public-read"}}"#,
            ),
            &MockCapabilityRuntime::default(),
        )
        .await;

        let result = unwrap_command_result(request);
        assert!(result.error.is_none());
    }

    #[test]
    fn command_dispatch_summary_matches_terminal_exec_shape() {
        let summary = command_dispatch_summary_for_log(
            "terminalExec",
            br#"{"command":"pwd","session_id":"sess-1","create_if_missing":true,"lease_ttl_sec":90}"#,
        );
        assert_eq!(
            summary,
            "command_len=3 session_id_present=true create_if_missing=true lease_ttl_sec=90"
        );
    }
}
