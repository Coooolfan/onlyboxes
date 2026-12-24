package httpapi

import (
	"context"
	"errors"
	"strings"
	"time"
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

func callResourceCapability(
	ctx context.Context,
	dispatcher CommandDispatcher,
	capability string,
	payload mcpTerminalResourcePayload,
	timeout time.Duration,
) (mcpTerminalResourceResult, error) {
	if dispatcher == nil {
		return mcpTerminalResourceResult{}, errors.New("task dispatcher is unavailable")
	}
	capabilityName := strings.TrimSpace(capability)
	if capabilityName == "" {
		return mcpTerminalResourceResult{}, errors.New("resource capability is required")
	}
	if timeout <= 0 {
		timeout = time.Duration(defaultMCPTaskTimeoutMS) * time.Millisecond
	}
	return runSyncMCPTask[mcpTerminalResourceResult](ctx, dispatcher, capabilityName, payload, timeout, "")
}

func normalizeMIME(mimeType string) string {
	normalized := strings.TrimSpace(mimeType)
	if normalized == "" {
		return "application/octet-stream"
	}
	return normalized
}

func isImageMIME(mimeType string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(mimeType)), "image/")
}
