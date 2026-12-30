package workerbase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/volumeproto"
)

type CodedError struct {
	code    string
	message string
}

func NewCodedError(code, message string) *CodedError {
	return &CodedError{
		code:    strings.TrimSpace(code),
		message: strings.TrimSpace(message),
	}
}

func (e *CodedError) Error() string {
	if e == nil {
		return "execution failed"
	}
	return e.message
}

func (e *CodedError) Code() string {
	if e == nil {
		return ""
	}
	return e.code
}

type PythonExecPayload struct {
	Code string `json:"code"`
}

type PythonExecResult struct {
	Output   string `json:"output"`
	Stderr   string `json:"stderr"`
	ExitCode int    `json:"exit_code"`
}

type TerminalExecPayload struct {
	volumeproto.Mount
	Command         string `json:"command"`
	SessionID       string `json:"session_id,omitempty"`
	CreateIfMissing bool   `json:"create_if_missing,omitempty"`
	LeaseTTLSec     *int   `json:"lease_ttl_sec,omitempty"`
}

type TerminalExecResult struct {
	SessionID          string `json:"session_id"`
	Created            bool   `json:"created"`
	Stdout             string `json:"stdout"`
	Stderr             string `json:"stderr"`
	ExitCode           int    `json:"exit_code"`
	StdoutTruncated    bool   `json:"stdout_truncated"`
	StderrTruncated    bool   `json:"stderr_truncated"`
	LeaseExpiresUnixMS int64  `json:"lease_expires_unix_ms"`
}

type TerminalLeaseRenewPayload struct {
	SessionID   string `json:"session_id"`
	LeaseTTLSec int    `json:"lease_ttl_sec"`
}

type TerminalLeaseRenewResult struct {
	SessionID          string `json:"session_id"`
	LeaseExpiresUnixMS int64  `json:"lease_expires_unix_ms"`
}

type TerminalResourcePayload struct {
	SessionID string            `json:"session_id"`
	FilePath  string            `json:"file_path"`
	Action    string            `json:"action,omitempty"`
	SignedURL string            `json:"signed_url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
}

type TerminalResourceResult struct {
	SessionID string `json:"session_id"`
	FilePath  string `json:"file_path"`
	MIMEType  string `json:"mime_type"`
	SizeBytes int64  `json:"size_bytes"`
	Blob      []byte `json:"blob,omitempty"`
}

func CommandSuccessResult(commandID string, payload []byte) *registryv1.ConnectRequest {
	return &registryv1.ConnectRequest{
		Payload: &registryv1.ConnectRequest_CommandResult{
			CommandResult: &registryv1.CommandResult{
				CommandId:       commandID,
				PayloadJson:     payload,
				CompletedUnixMs: time.Now().UnixMilli(),
			},
		},
	}
}

func CommandErrorResult(commandID, code, message string) *registryv1.ConnectRequest {
	return &registryv1.ConnectRequest{
		Payload: &registryv1.ConnectRequest_CommandResult{
			CommandResult: &registryv1.CommandResult{
				CommandId:       commandID,
				CompletedUnixMs: time.Now().UnixMilli(),
				Error: &registryv1.CommandError{
					Code:    code,
					Message: message,
				},
			},
		},
	}
}

func WithDispatchDeadline(baseCtx context.Context, dispatch *registryv1.CommandDispatch) (context.Context, context.CancelFunc) {
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	if deadlineUnixMS := dispatch.GetDeadlineUnixMs(); deadlineUnixMS > 0 {
		return context.WithDeadline(baseCtx, time.UnixMilli(deadlineUnixMS))
	}
	return baseCtx, func() {}
}

func DispatchCommand(
	baseCtx context.Context,
	dispatch *registryv1.CommandDispatch,
	route func(ctx context.Context, commandID, capability string, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest,
) *registryv1.ConnectRequest {
	commandID := strings.TrimSpace(dispatch.GetCommandId())
	if commandID == "" {
		return CommandErrorResult(commandID, "invalid_command_id", "command_id is required")
	}
	if deadline := dispatch.GetDeadlineUnixMs(); deadline > 0 && time.Now().UnixMilli() > deadline {
		return CommandErrorResult(commandID, "deadline_exceeded", "command deadline exceeded")
	}
	capability := strings.ToLower(strings.TrimSpace(dispatch.GetCapability()))
	if result := route(baseCtx, commandID, capability, dispatch); result != nil {
		return result
	}
	return CommandErrorResult(commandID, "unsupported_capability", fmt.Sprintf("capability %q is not supported", dispatch.GetCapability()))
}

func HandleEcho(commandID string, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
	payload := append([]byte(nil), dispatch.GetPayloadJson()...)
	if len(payload) == 0 {
		return CommandErrorResult(commandID, CodeInvalidPayload, "echo payload is required")
	}
	var decoded struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return CommandErrorResult(commandID, CodeInvalidPayload, "payload_json is not valid echo payload")
	}
	if strings.TrimSpace(decoded.Message) == "" {
		return CommandErrorResult(commandID, CodeInvalidPayload, "echo payload is required")
	}
	return CommandSuccessResult(commandID, payload)
}

func HandleJSON[Req any, Res any](
	baseCtx context.Context,
	commandID string,
	dispatch *registryv1.CommandDispatch,
	capName string,
	validate func(*Req) string,
	exec func(context.Context, Req) (Res, error),
) *registryv1.ConnectRequest {
	payload := dispatch.GetPayloadJson()
	if len(payload) == 0 {
		return CommandErrorResult(commandID, CodeInvalidPayload, capName+" payload is required")
	}
	var decoded Req
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return CommandErrorResult(commandID, CodeInvalidPayload, "payload_json is not valid "+capName+" payload")
	}
	if validate != nil {
		if msg := validate(&decoded); msg != "" {
			return CommandErrorResult(commandID, CodeInvalidPayload, msg)
		}
	}

	commandCtx, cancel := WithDispatchDeadline(baseCtx, dispatch)
	defer cancel()

	res, err := exec(commandCtx, decoded)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return CommandErrorResult(commandID, "deadline_exceeded", "command deadline exceeded")
		}
		var coded *CodedError
		if errors.As(err, &coded) {
			return CommandErrorResult(commandID, coded.Code(), coded.Error())
		}
		return CommandErrorResult(commandID, "execution_failed", fmt.Sprintf("%s execution failed: %v", capName, err))
	}

	encoded, err := json.Marshal(res)
	if err != nil {
		return CommandErrorResult(commandID, "encode_failed", "failed to encode "+capName+" payload")
	}
	return CommandSuccessResult(commandID, encoded)
}

type TerminalHandlers struct {
	PythonExec         func(context.Context, string) (PythonExecResult, error)
	TerminalExec       func(context.Context, TerminalExecPayload) (TerminalExecResult, error)
	TerminalLeaseRenew func(context.Context, TerminalLeaseRenewPayload) (TerminalLeaseRenewResult, error)
	TerminalResource   func(context.Context, TerminalResourcePayload) (TerminalResourceResult, error)
}

// DispatchTerminalCommand routes the 5 standard sandbox capabilities and
// delegates any worker-specific capabilities to extraRoute.
func DispatchTerminalCommand(
	baseCtx context.Context,
	dispatch *registryv1.CommandDispatch,
	handlers TerminalHandlers,
	extraRoute func(ctx context.Context, commandID, capability string, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest,
) *registryv1.ConnectRequest {
	return DispatchCommand(baseCtx, dispatch, func(ctx context.Context, commandID, capability string, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
		switch capability {
		case CapEcho:
			return HandleEcho(commandID, dispatch)
		case CapPythonExec:
			return HandleJSON(ctx, commandID, dispatch, CapPythonExecDeclared, func(req *PythonExecPayload) string {
				if strings.TrimSpace(req.Code) == "" {
					return "pythonExec code is required"
				}
				return ""
			}, func(ctx context.Context, req PythonExecPayload) (PythonExecResult, error) {
				if handlers.PythonExec == nil {
					return PythonExecResult{}, NewCodedError("execution_failed", "pythonExec executor is unavailable")
				}
				return handlers.PythonExec(ctx, req.Code)
			})
		case CapTerminalExec:
			return HandleJSON(ctx, commandID, dispatch, CapTerminalExecDeclared, func(req *TerminalExecPayload) string {
				if strings.TrimSpace(req.Command) == "" {
					return "terminalExec command is required"
				}
				return ""
			}, func(ctx context.Context, req TerminalExecPayload) (TerminalExecResult, error) {
				if handlers.TerminalExec == nil {
					return TerminalExecResult{}, NewCodedError("execution_failed", "terminal executor is unavailable")
				}
				return handlers.TerminalExec(ctx, req)
			})
		case CapTerminalLeaseRenew:
			return HandleJSON(ctx, commandID, dispatch, CapTerminalLeaseRenewDeclared, func(req *TerminalLeaseRenewPayload) string {
				if strings.TrimSpace(req.SessionID) == "" || req.LeaseTTLSec <= 0 {
					return "payload_json is not valid terminalLeaseRenew payload"
				}
				return ""
			}, func(ctx context.Context, req TerminalLeaseRenewPayload) (TerminalLeaseRenewResult, error) {
				if handlers.TerminalLeaseRenew == nil {
					return TerminalLeaseRenewResult{}, NewCodedError("execution_failed", "terminal executor is unavailable")
				}
				return handlers.TerminalLeaseRenew(ctx, req)
			})
		case CapTerminalResource:
			return HandleJSON(ctx, commandID, dispatch, CapTerminalResourceDeclared, func(req *TerminalResourcePayload) string {
				if strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.FilePath) == "" {
					return "terminalResource session_id and file_path are required"
				}
				if strings.EqualFold(strings.TrimSpace(req.Action), ActionExport) && strings.TrimSpace(req.SignedURL) == "" {
					return "terminalResource signed_url is required for export"
				}
				return ""
			}, func(ctx context.Context, req TerminalResourcePayload) (TerminalResourceResult, error) {
				if handlers.TerminalResource == nil {
					return TerminalResourceResult{}, NewCodedError("execution_failed", "terminal executor is unavailable")
				}
				return handlers.TerminalResource(ctx, req)
			})
		default:
			if extraRoute != nil {
				return extraRoute(ctx, commandID, capability, dispatch)
			}
			return nil
		}
	})
}
