use serde::{de::DeserializeOwned, Deserialize, Serialize};

use crate::boxlite_runtime::{self, BoxliteCommandError, PythonExecRunResult};
use crate::config::Config;
use crate::proto::registryv1::{
    connect_request, CommandDispatch, CommandError, CommandResult, ConnectRequest,
};

use super::terminal_session_manager::{
    normalize_terminal_resource_action, shared_terminal_session_manager, TerminalExecRequest,
    TerminalLeaseRenewRequest, TerminalOperationError, TerminalResourceRequest,
    TERMINAL_RESOURCE_ACTION_EXPORT,
};
use super::{
    ECHO_CAPABILITY_NAME, PYTHON_EXEC_CAPABILITY_NAME, TERMINAL_EXEC_CAPABILITY_NAME,
    TERMINAL_LEASE_RENEW_CAPABILITY_NAME, TERMINAL_RESOURCE_CAPABILITY_NAME,
};

const VOLUME_LIFECYCLE_CAPABILITY_NAME: &str = "volumelifecycle";

#[derive(Debug, Deserialize, Serialize)]
struct EchoPayload {
    message: String,
}

#[derive(Debug, Deserialize)]
struct PythonExecPayload {
    code: String,
}

pub(crate) async fn build_command_result(
    cfg: &Config,
    dispatch: CommandDispatch,
) -> ConnectRequest {
    let command_id = dispatch.command_id.trim().to_owned();
    if command_id.is_empty() {
        return command_error_result("", "invalid_command_id", "command_id is required");
    }

    if boxlite_runtime::remaining_until_deadline(dispatch.deadline_unix_ms)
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
            )
            .await
        }
        TERMINAL_EXEC_CAPABILITY_NAME => {
            build_terminal_exec_result(
                cfg,
                &command_id,
                &dispatch.payload_json,
                dispatch.deadline_unix_ms,
            )
            .await
        }
        TERMINAL_LEASE_RENEW_CAPABILITY_NAME => {
            build_terminal_lease_renew_result(cfg, &command_id, &dispatch.payload_json).await
        }
        TERMINAL_RESOURCE_CAPABILITY_NAME => {
            build_terminal_resource_result(
                cfg,
                &command_id,
                &dispatch.payload_json,
                dispatch.deadline_unix_ms,
            )
            .await
        }
        VOLUME_LIFECYCLE_CAPABILITY_NAME => {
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

fn finish_python_exec_result(
    command_id: &str,
    result: Result<PythonExecRunResult, BoxliteCommandError>,
) -> ConnectRequest {
    match result {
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

async fn build_terminal_lease_renew_result(
    cfg: &Config,
    command_id: &str,
    payload: &[u8],
) -> ConnectRequest {
    let decoded = match parse_terminal_lease_renew_payload(payload) {
        Ok(decoded) => decoded,
        Err(msg) => return command_error_result(command_id, "invalid_payload", msg),
    };
    finish_terminal_op(
        command_id,
        "terminalLeaseRenew",
        "terminalLeaseRenew failed",
        shared_terminal_session_manager(cfg)
            .renew_lease(decoded)
            .await,
    )
}

async fn build_python_exec_result(
    cfg: &Config,
    command_id: &str,
    payload: &[u8],
    deadline_unix_ms: i64,
) -> ConnectRequest {
    let decoded = match parse_python_exec_payload(payload) {
        Ok(decoded) => decoded,
        Err(msg) => return command_error_result(command_id, "invalid_payload", msg),
    };

    finish_python_exec_result(
        command_id,
        boxlite_runtime::run_python_exec(cfg, &decoded.code, deadline_unix_ms).await,
    )
}

async fn build_terminal_exec_result(
    cfg: &Config,
    command_id: &str,
    payload: &[u8],
    deadline_unix_ms: i64,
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
        shared_terminal_session_manager(cfg).execute(decoded).await,
    )
}

async fn build_terminal_resource_result(
    cfg: &Config,
    command_id: &str,
    payload: &[u8],
    deadline_unix_ms: i64,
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
        shared_terminal_session_manager(cfg)
            .resolve_resource(decoded)
            .await,
    )
}

fn build_echo_result(command_id: &str, payload: &[u8]) -> ConnectRequest {
    let decoded = match parse_echo_payload(payload) {
        Ok(decoded) => decoded,
        Err(msg) => return command_error_result(command_id, "invalid_payload", msg),
    };

    command_json_result(command_id, &decoded, "echo")
}

fn parse_echo_payload(payload: &[u8]) -> Result<EchoPayload, &'static str> {
    let decoded: EchoPayload =
        serde_json::from_slice(payload).map_err(|_| "payload_json is not valid echo payload")?;
    if decoded.message.trim().is_empty() {
        return Err("echo payload is required");
    }
    Ok(decoded)
}

fn parse_terminal_lease_renew_payload(
    payload: &[u8],
) -> Result<TerminalLeaseRenewRequest, &'static str> {
    let decoded: TerminalLeaseRenewRequest = serde_json::from_slice(payload)
        .map_err(|_| "payload_json is not valid terminalLeaseRenew payload")?;
    if decoded.session_id.trim().is_empty() || decoded.lease_ttl_sec <= 0 {
        return Err("payload_json is not valid terminalLeaseRenew payload");
    }
    Ok(decoded)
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
    if normalize_terminal_resource_action(&decoded.action) == Some(TERMINAL_RESOURCE_ACTION_EXPORT)
        && decoded.signed_url.trim().is_empty()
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
        ECHO_CAPABILITY_NAME => match parse_echo_payload(payload) {
            Ok(decoded) => format!("message_len={}", decoded.message.len()),
            Err(_) => parse_failed(),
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
        TERMINAL_LEASE_RENEW_CAPABILITY_NAME => match parse_terminal_lease_renew_payload(payload) {
            Ok(decoded) => format!(
                "session_id_present=true lease_ttl_sec={}",
                decoded.lease_ttl_sec
            ),
            Err(_) => parse_failed(),
        },
        TERMINAL_RESOURCE_CAPABILITY_NAME => match parse_terminal_resource_payload(payload) {
            Ok(decoded) => {
                let action = if decoded.action.trim().is_empty() {
                    "default"
                } else {
                    normalize_terminal_resource_action(&decoded.action).unwrap_or("invalid")
                };
                format!(
                    "action={} session_id_present=true file_path_len={}",
                    action,
                    decoded.file_path.len()
                )
            }
            Err(_) => parse_failed(),
        },
        VOLUME_LIFECYCLE_CAPABILITY_NAME => {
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

#[cfg(test)]
mod tests {
    use super::super::terminal_session_manager::{
        TerminalExecError, TerminalExecRunResult, TerminalLeaseRenewResult,
        TerminalResourceRunResult, TERMINAL_EXEC_CAPACITY_MESSAGE,
        TERMINAL_EXEC_CODE_SESSION_CAPACITY_EXCEEDED,
    };
    use super::*;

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
    async fn build_command_result_rejects_empty_command_id() {
        for command_id in ["", "   "] {
            let result = unwrap_command_result(
                build_command_result(
                    &Config::default(),
                    dispatch(command_id, "echo", br#"{"message":"hello"}"#),
                )
                .await,
            );
            assert_eq!(result.command_id, "");
            assert_eq!(result.error.unwrap().code, "invalid_command_id");
        }
    }

    #[tokio::test]
    async fn build_command_result_rejects_expired_deadline() {
        let mut req = dispatch("cmd-expired", "echo", br#"{"message":"hello"}"#);
        req.deadline_unix_ms = boxlite_runtime::now_unix_ms() - 1;
        let result = unwrap_command_result(build_command_result(&Config::default(), req).await);
        assert_eq!(result.command_id, "cmd-expired");
        assert_eq!(result.error.unwrap().code, "deadline_exceeded");
    }

    #[tokio::test]
    async fn build_command_result_rejects_unsupported_capability() {
        let result = unwrap_command_result(
            build_command_result(
                &Config::default(),
                dispatch("cmd-unknown", "unknownCap", b"{}"),
            )
            .await,
        );
        let err = result.error.expect("expected error");
        assert_eq!(err.code, "unsupported_capability");
        assert!(err.message.contains("unknownCap"));
    }

    #[tokio::test]
    async fn build_command_result_rejects_invalid_payloads_for_all_capabilities() {
        let cfg = Config::default();
        let future_deadline = boxlite_runtime::now_unix_ms() + 60_000;

        let cases: &[(&str, &[u8], i64)] = &[
            ("echo", b"{}", 0),
            ("echo", br#"{"message":"  "}"#, 0),
            ("pythonExec", b"", 0),
            ("pythonExec", b"not-json", 0),
            ("terminalExec", b"", 0),
            ("terminalExec", b"not-json", 0),
            ("terminalExec", br#"{"command":"   "}"#, 0),
            ("terminalLeaseRenew", b"not-json", 0),
            (
                "terminalLeaseRenew",
                br#"{"session_id":" ","lease_ttl_sec":60}"#,
                0,
            ),
            (
                "terminalLeaseRenew",
                br#"{"session_id":"sess-1","lease_ttl_sec":0}"#,
                0,
            ),
            ("terminalResource", b"", 0),
            ("terminalResource", b"not-json", 0),
            (
                "terminalResource",
                br#"{"session_id":"","file_path":"/a"}"#,
                0,
            ),
            (
                "terminalResource",
                br#"{"session_id":"sess-1","file_path":" "}"#,
                0,
            ),
            (
                "terminalResource",
                br#"{"session_id":"sess-1","file_path":"/a","action":"export"}"#,
                0,
            ),
            ("volumeLifecycle", br#"{"operation":"create"}"#, 0),
            ("volumeLifecycle", b"not-json", future_deadline),
        ];

        for (index, &(capability, payload, deadline_unix_ms)) in cases.iter().enumerate() {
            let mut req = dispatch(&format!("cmd-invalid-{index}"), capability, payload);
            req.deadline_unix_ms = deadline_unix_ms;
            let result = unwrap_command_result(build_command_result(&cfg, req).await);
            assert_eq!(
                result.error.expect("expected invalid_payload").code,
                "invalid_payload",
                "case {index} capability={capability}"
            );
        }
    }

    #[tokio::test]
    async fn build_command_result_routes_capabilities_case_insensitively() {
        let cfg = Config::default();
        let future_deadline = boxlite_runtime::now_unix_ms() + 60_000;

        // Trimmed + case-insensitive echo
        let echo = unwrap_command_result(
            build_command_result(
                &cfg,
                dispatch(" cmd-echo ", "  ECHO  ", br#"{"message":"ok"}"#),
            )
            .await,
        );
        assert_eq!(echo.command_id, "cmd-echo");
        assert!(echo.error.is_none());
        assert_eq!(echo.payload_json, br#"{"message":"ok"}"#.to_vec());

        // terminalExec routes to volume_backend verification and terminal manager
        let vol_err = unwrap_command_result(
            build_command_result(
                &cfg,
                dispatch(
                    "cmd-term-vol",
                    "TerminalExec",
                    br#"{"command":"echo hi","volume_backend":"s3"}"#,
                ),
            )
            .await,
        );
        assert_eq!(vol_err.error.unwrap().code, "volume_unavailable");

        let term_missing = unwrap_command_result(
            build_command_result(
                &cfg,
                dispatch(
                    "cmd-term-missing",
                    "TERMINALEXEC",
                    br#"{"command":"echo hi","session_id":"missing-cap-test","create_if_missing":false}"#,
                ),
            )
            .await,
        );
        assert_eq!(term_missing.error.unwrap().code, "session_not_found");

        // terminalLeaseRenew routes to terminal manager
        let renew_missing = unwrap_command_result(
            build_command_result(
                &cfg,
                dispatch(
                    "cmd-renew-missing",
                    "TerminalLeaseRenew",
                    br#"{"session_id":"missing-cap-test","lease_ttl_sec":60}"#,
                ),
            )
            .await,
        );
        assert_eq!(renew_missing.error.unwrap().code, "session_not_found");

        // terminalResource routes to terminal manager
        let res_disallowed = unwrap_command_result(
            build_command_result(
                &cfg,
                dispatch(
                    "cmd-res-tmp",
                    "TerminalResource",
                    br#"{"session_id":"missing-cap-test","file_path":"/tmp/x","action":"export","signed_url":"https://example.com/put"}"#,
                ),
            )
            .await,
        );
        assert_eq!(res_disallowed.error.unwrap().code, "path_not_allowed");

        let res_missing = unwrap_command_result(
            build_command_result(
                &cfg,
                dispatch(
                    "cmd-res-missing",
                    "terminalResource",
                    br#"{"session_id":"missing-cap-test","file_path":"/workspace/a.txt","action":"validate"}"#,
                ),
            )
            .await,
        );
        assert_eq!(res_missing.error.unwrap().code, "session_not_found");

        // volumeLifecycle routes to volume::manage
        let mut vol_req = dispatch("cmd-vol", "VolumeLifecycle", br#"{"operation":"delete"}"#);
        vol_req.deadline_unix_ms = future_deadline;
        let vol_res = unwrap_command_result(build_command_result(&cfg, vol_req).await);
        assert_eq!(vol_res.error.unwrap().code, "volume_operation_failed");
    }

    #[test]
    fn finish_python_exec_result_encodes_success_and_maps_errors() {
        let ok = unwrap_command_result(finish_python_exec_result(
            "cmd-py-1",
            Ok(PythonExecRunResult {
                output: "hi\n".to_owned(),
                stderr: "warn\n".to_owned(),
                exit_code: 0,
            }),
        ));
        assert!(ok.error.is_none());
        assert_eq!(
            serde_json::from_slice::<serde_json::Value>(&ok.payload_json).unwrap(),
            serde_json::json!({
                "output": "hi\n",
                "stderr": "warn\n",
                "exit_code": 0
            })
        );

        let non_zero = unwrap_command_result(finish_python_exec_result(
            "cmd-py-2",
            Ok(PythonExecRunResult {
                output: String::new(),
                stderr: "boom\n".to_owned(),
                exit_code: 2,
            }),
        ));
        assert!(non_zero.error.is_none());
        assert_eq!(
            serde_json::from_slice::<serde_json::Value>(&non_zero.payload_json).unwrap(),
            serde_json::json!({
                "output": "",
                "stderr": "boom\n",
                "exit_code": 2
            })
        );

        let deadline = unwrap_command_result(finish_python_exec_result(
            "cmd-py-3",
            Err(BoxliteCommandError::DeadlineExceeded),
        ))
        .error
        .expect("expected deadline error");
        assert_eq!(deadline.code, "deadline_exceeded");
        assert_eq!(deadline.message, "command deadline exceeded");

        let missing = unwrap_command_result(finish_python_exec_result(
            "cmd-py-4",
            Err(BoxliteCommandError::MissingBox),
        ))
        .error
        .expect("expected execution_failed");
        assert_eq!(missing.code, "execution_failed");
        assert_eq!(
            missing.message,
            "pythonExec execution failed: pythonExec box not found"
        );

        let failed = unwrap_command_result(finish_python_exec_result(
            "cmd-py-5",
            Err(BoxliteCommandError::ExecutionFailed(
                "python crashed".to_owned(),
            )),
        ))
        .error
        .expect("expected execution_failed");
        assert_eq!(failed.code, "execution_failed");
        assert_eq!(
            failed.message,
            "pythonExec execution failed: python crashed"
        );
    }

    #[test]
    fn finish_terminal_op_encodes_results_and_maps_errors() {
        let exec = unwrap_command_result(finish_terminal_op(
            "cmd-term-1",
            "terminalExec",
            "terminalExec execution failed",
            Ok(TerminalExecRunResult {
                session_id: "sess-1".to_owned(),
                created: true,
                stdout: "hello\n".to_owned(),
                stderr: String::new(),
                exit_code: 0,
                stdout_truncated: false,
                stderr_truncated: false,
                lease_expires_unix_ms: 123456789,
            }),
        ));
        assert!(exec.error.is_none());
        let decoded: TerminalExecRunResult = serde_json::from_slice(&exec.payload_json).unwrap();
        assert_eq!(decoded.session_id, "sess-1");
        assert_eq!(decoded.stdout, "hello\n");

        let renew = unwrap_command_result(finish_terminal_op(
            "cmd-renew-1",
            "terminalLeaseRenew",
            "terminalLeaseRenew failed",
            Ok(TerminalLeaseRenewResult {
                session_id: "sess-1".to_owned(),
                lease_expires_unix_ms: 123456789,
            }),
        ));
        assert!(renew.error.is_none());
        let decoded: TerminalLeaseRenewResult =
            serde_json::from_slice(&renew.payload_json).unwrap();
        assert_eq!(decoded.session_id, "sess-1");
        assert_eq!(decoded.lease_expires_unix_ms, 123456789);

        let capacity_err = unwrap_command_result(finish_terminal_op::<TerminalExecRunResult>(
            "cmd-term-capacity",
            "terminalExec",
            "terminalExec execution failed",
            Err(TerminalExecError::new(
                TERMINAL_EXEC_CODE_SESSION_CAPACITY_EXCEEDED,
                TERMINAL_EXEC_CAPACITY_MESSAGE,
            )
            .into()),
        ))
        .error
        .expect("expected capacity error");
        assert_eq!(capacity_err.code, "session_capacity_exceeded");
        assert_eq!(capacity_err.message, "terminal session capacity exceeded");

        let resource = unwrap_command_result(finish_terminal_op(
            "cmd-term-res-1",
            "terminalResource",
            "terminalResource execution failed",
            Ok(TerminalResourceRunResult {
                session_id: "sess-1".to_owned(),
                file_path: "app/main.py".to_owned(),
                mime_type: "text/plain".to_owned(),
                size_bytes: 3,
                blob: b"abc".to_vec(),
            }),
        ));
        assert!(resource.error.is_none());
        assert_eq!(
            serde_json::from_slice::<serde_json::Value>(&resource.payload_json).unwrap(),
            serde_json::json!({
                "session_id": "sess-1",
                "file_path": "app/main.py",
                "mime_type": "text/plain",
                "size_bytes": 3,
                "blob": "YWJj"
            })
        );
        let decoded: TerminalResourceRunResult =
            serde_json::from_slice(&resource.payload_json).unwrap();
        assert_eq!(decoded.session_id, "sess-1");
        assert_eq!(decoded.file_path, "app/main.py");
        assert_eq!(decoded.blob, b"abc");
    }

    #[test]
    fn parse_payloads_validate_required_fields_and_headers() {
        assert_eq!(
            parse_echo_payload(br#"{"message":"hi"}"#).unwrap().message,
            "hi"
        );
        assert!(parse_echo_payload(br#"{"message":"   "}"#).is_err());

        assert_eq!(
            parse_python_exec_payload(br#"{"code":"print(1)"}"#)
                .unwrap()
                .code,
            "print(1)"
        );
        assert!(parse_python_exec_payload(b"").is_err());

        assert_eq!(
            parse_terminal_exec_payload(br#"{"command":"echo hi"}"#)
                .unwrap()
                .command,
            "echo hi"
        );
        assert!(parse_terminal_exec_payload(br#"{"command":" "}"#).is_err());

        let renew =
            parse_terminal_lease_renew_payload(br#"{"session_id":"sess-1","lease_ttl_sec":300}"#)
                .unwrap();
        assert_eq!(renew.session_id, "sess-1");
        assert_eq!(renew.lease_ttl_sec, 300);
        assert!(parse_terminal_lease_renew_payload(
            br#"{"session_id":"sess-1","lease_ttl_sec":0}"#
        )
        .is_err());

        let resource = parse_terminal_resource_payload(
            br#"{"session_id":"sess-1","file_path":"/with-headers","action":"export","signed_url":"https://uploads.example.com/put","headers":{"x-amz-acl":"public-read"}}"#,
        )
        .unwrap();
        assert_eq!(
            resource.headers.get("x-amz-acl").map(String::as_str),
            Some("public-read")
        );
        assert!(parse_terminal_resource_payload(
            br#"{"session_id":"sess-1","file_path":"/a","action":"export"}"#,
        )
        .is_err());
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
