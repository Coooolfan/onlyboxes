package httpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/onlyboxes/onlyboxes/console/internal/grpcserver"
)

type mcpTerminalResourcePayload struct {
	SessionID string            `json:"session_id"`
	FilePath  string            `json:"file_path"`
	Action    string            `json:"action,omitempty"`
	SignedURL string            `json:"signed_url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
}

type mcpTerminalResourceResult struct {
	SessionID string `json:"session_id"`
	FilePath  string `json:"file_path"`
	MIMEType  string `json:"mime_type"`
	SizeBytes int64  `json:"size_bytes"`
	Blob      []byte `json:"blob,omitempty"`
}

func parseBoundedMS(ptr *int, name string, def, minVal, maxVal int) (time.Duration, string) {
	value := def
	if ptr != nil {
		value = *ptr
	}
	if value < minVal || value > maxVal {
		return 0, fmt.Sprintf("%s must be between %d and %d", name, minVal, maxVal)
	}
	return time.Duration(value) * time.Millisecond, ""
}

func parseResourceToolInput(input mcpReadImageToolInput, computerUseSessionIDPrefix string) (sessionID, filePath, resourceCapability string, timeout time.Duration, err error) {
	sessionID = strings.TrimSpace(input.SessionID)
	if sessionID == "" {
		return "", "", "", 0, invalidParamsError("session_id is required")
	}
	filePath = strings.TrimSpace(input.FilePath)
	if filePath == "" {
		return "", "", "", 0, invalidParamsError("file_path is required")
	}
	timeout, errMsg := parseBoundedMS(input.TimeoutMS, "timeout_ms", defaultTaskTimeoutMS, 1, maxTaskTimeoutMS)
	if errMsg != "" {
		return "", "", "", 0, invalidParamsError(errMsg)
	}
	resourceCapability = terminalResourceCapabilityName
	if isComputerUseSessionID(sessionID, computerUseSessionIDPrefix) {
		resourceCapability = readImageCapabilityName
	}
	return sessionID, filePath, resourceCapability, timeout, nil
}

func runSyncMCPTask[T any](
	ctx context.Context,
	dispatcher CommandDispatcher,
	capability string,
	payload any,
	timeout time.Duration,
	requestID string,
) (T, error) {
	var zero T
	if dispatcher == nil {
		return zero, errors.New("task dispatcher is unavailable")
	}
	ownerID := requestOwnerIDFromContext(ctx)
	if ownerID == "" {
		return zero, errors.New("request owner is required")
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return zero, fmt.Errorf("failed to encode %s payload", capability)
	}

	result, err := dispatcher.SubmitTask(ctx, grpcserver.SubmitTaskRequest{
		Capability: capability,
		InputJSON:  payloadJSON,
		Mode:       grpcserver.TaskModeSync,
		Timeout:    timeout,
		RequestID:  strings.TrimSpace(requestID),
		OwnerID:    ownerID,
	})
	if err != nil {
		return zero, mapMCPToolTaskSubmitError(err)
	}
	if !result.Completed {
		return zero, fmt.Errorf("%s task did not complete", capability)
	}

	task := result.Task
	switch task.Status {
	case grpcserver.TaskStatusSucceeded:
		var decoded T
		if err := json.Unmarshal(task.ResultJSON, &decoded); err != nil {
			return zero, fmt.Errorf("invalid %s result payload", capability)
		}
		return decoded, nil
	case grpcserver.TaskStatusTimeout:
		return zero, errors.New("task timed out")
	case grpcserver.TaskStatusCanceled:
		return zero, errors.New("task canceled")
	case grpcserver.TaskStatusFailed:
		return zero, formatTaskFailureError(task)
	default:
		return zero, fmt.Errorf("unexpected task status: %s", task.Status)
	}
}

func handleMCPEchoTool(ctx context.Context, dispatcher CommandDispatcher, input mcpEchoToolInput) (*mcp.CallToolResult, mcpEchoToolOutput, error) {
	if strings.TrimSpace(input.Message) == "" {
		return nil, mcpEchoToolOutput{}, invalidParamsError("message is required")
	}
	timeout, errMsg := parseBoundedMS(input.TimeoutMS, "timeout_ms", defaultEchoTimeoutMS, minEchoTimeoutMS, maxEchoTimeoutMS)
	if errMsg != "" {
		return nil, mcpEchoToolOutput{}, invalidParamsError(errMsg)
	}
	if dispatcher == nil {
		return nil, mcpEchoToolOutput{}, errors.New("echo command dispatcher is unavailable")
	}

	result, err := dispatcher.DispatchEcho(ctx, input.Message, timeout)
	if err != nil {
		return nil, mcpEchoToolOutput{}, mapMCPToolEchoError(err)
	}
	return nil, mcpEchoToolOutput{Message: result}, nil
}

func handleMCPPythonExecTool(ctx context.Context, dispatcher CommandDispatcher, input mcpPythonExecToolInput) (*mcp.CallToolResult, mcpPythonExecToolOutput, error) {
	if strings.TrimSpace(input.Code) == "" {
		return nil, mcpPythonExecToolOutput{}, invalidParamsError("code is required")
	}
	timeout, errMsg := parseBoundedMS(input.TimeoutMS, "timeout_ms", defaultTaskTimeoutMS, 1, maxTaskTimeoutMS)
	if errMsg != "" {
		return nil, mcpPythonExecToolOutput{}, invalidParamsError(errMsg)
	}
	out, err := runSyncMCPTask[mcpPythonExecToolOutput](ctx, dispatcher, pythonExecCapabilityName, pythonExecPayload{Code: input.Code}, timeout, "")
	return nil, out, err
}

func handleMCPTerminalExecTool(ctx context.Context, dispatcher CommandDispatcher, input mcpTerminalExecToolInput) (*mcp.CallToolResult, mcpTerminalExecToolOutput, error) {
	if strings.TrimSpace(input.Command) == "" {
		return nil, mcpTerminalExecToolOutput{}, invalidParamsError("command is required")
	}
	if input.LeaseTTLSec != nil && *input.LeaseTTLSec < minMCPTerminalLeaseSec {
		return nil, mcpTerminalExecToolOutput{}, invalidParamsError("lease_ttl_sec must be positive")
	}
	timeout, errMsg := parseBoundedMS(input.TimeoutMS, "timeout_ms", defaultTaskTimeoutMS, 1, maxTaskTimeoutMS)
	if errMsg != "" {
		return nil, mcpTerminalExecToolOutput{}, invalidParamsError(errMsg)
	}
	payload := grpcserver.TerminalExecPayload{
		Command:         input.Command,
		SessionID:       strings.TrimSpace(input.SessionID),
		CreateIfMissing: input.CreateIfMissing,
		LeaseTTLSec:     input.LeaseTTLSec,
	}
	out, err := runSyncMCPTask[mcpTerminalExecToolOutput](ctx, dispatcher, terminalExecCapabilityName, payload, timeout, "")
	return nil, out, err
}

func handleMCPComputerUseTool(ctx context.Context, dispatcher CommandDispatcher, input mcpComputerUseToolInput) (*mcp.CallToolResult, mcpComputerUseToolOutput, error) {
	workerID := ""
	if input.WorkerID != nil {
		workerID = strings.TrimSpace(*input.WorkerID)
		if workerID == "" {
			return nil, mcpComputerUseToolOutput{}, invalidParamsError("worker_id is invalid")
		}
		if strings.TrimSpace(input.Command) == "" {
			return nil, mcpComputerUseToolOutput{}, invalidParamsError("command is required")
		}
	}
	timeout, errMsg := parseBoundedMS(input.TimeoutMS, "timeout_ms", defaultTaskTimeoutMS, 1, maxTaskTimeoutMS)
	if errMsg != "" {
		return nil, mcpComputerUseToolOutput{}, invalidParamsError(errMsg)
	}
	out, err := runSyncMCPTask[mcpComputerUseToolOutput](
		ctx, dispatcher, computerUseCapabilityName,
		computerUsePayload{Command: input.Command, WorkerID: workerID},
		timeout, input.RequestID,
	)
	return nil, out, err
}

func unsupportedMIMEResult(mimeType string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: fmt.Sprintf("unsupported mime type: %s; expected image/*", mimeType)},
		},
	}
}

func handleMCPReadImageTool(ctx context.Context, dispatcher CommandDispatcher, computerUseSessionIDPrefix string, input mcpReadImageToolInput) (*mcp.CallToolResult, any, error) {
	sessionID, filePath, resourceCapability, timeout, err := parseResourceToolInput(input, computerUseSessionIDPrefix)
	if err != nil {
		return nil, nil, err
	}

	validated, err := runSyncMCPTask[mcpTerminalResourceResult](ctx, dispatcher, resourceCapability, mcpTerminalResourcePayload{
		SessionID: sessionID,
		FilePath:  filePath,
		Action:    "validate",
	}, timeout, "")
	if err != nil {
		return nil, nil, err
	}
	if mimeType := cmp.Or(strings.TrimSpace(validated.MIMEType), "application/octet-stream"); !isImageMIME(mimeType) {
		return unsupportedMIMEResult(mimeType), nil, nil
	}

	readResult, err := runSyncMCPTask[mcpTerminalResourceResult](ctx, dispatcher, resourceCapability, mcpTerminalResourcePayload{
		SessionID: sessionID,
		FilePath:  filePath,
		Action:    "read",
	}, timeout, "")
	if err != nil {
		return nil, nil, err
	}
	readMIMEType := cmp.Or(strings.TrimSpace(readResult.MIMEType), "application/octet-stream")
	if !isImageMIME(readMIMEType) {
		return unsupportedMIMEResult(readMIMEType), nil, nil
	}

	blob := append([]byte(nil), readResult.Blob...)
	if blob == nil {
		blob = []byte{}
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.ImageContent{MIMEType: readMIMEType, Data: blob}},
	}, nil, nil
}

func isImageMIME(mimeType string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(mimeType)), "image/")
}

func isComputerUseSessionID(sessionID string, prefix string) bool {
	normalizedPrefix := cmp.Or(strings.TrimSpace(prefix), "CU:")
	return strings.HasPrefix(strings.TrimSpace(sessionID), normalizedPrefix)
}
