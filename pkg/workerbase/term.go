package workerbase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/configsource"
)

const (
	CapEcho                       = "echo"
	CapPythonExec                 = "pythonexec"
	CapPythonExecDeclared         = "pythonExec"
	CapTerminalExec               = "terminalexec"
	CapTerminalExecDeclared       = "terminalExec"
	CapTerminalLeaseRenew         = "terminalleaserenew"
	CapTerminalLeaseRenewDeclared = "terminalLeaseRenew"
	CapTerminalResource           = "terminalresource"
	CapTerminalResourceDeclared   = "terminalResource"

	ActionValidate = "validate"
	ActionRead     = "read"
	ActionExport   = "export"

	CodeSessionNotFound         = "session_not_found"
	CodeSessionBusy             = "session_busy"
	CodeSessionCapacityExceeded = "session_capacity_exceeded"
	CodeInvalidPayload          = "invalid_payload"
	CodeFileNotFound            = "file_not_found"
	CodePathIsDir               = "path_is_directory"
	CodeFileTooLarge            = "file_too_large"
)

type LeasePolicy struct {
	MinSec     int
	MaxSec     int
	DefaultSec int
}

func NewLeasePolicy(minSec, maxSec, defaultSec, fallbackDefault int) LeasePolicy {
	if minSec <= 0 {
		minSec = DefaultTerminalLeaseMinSec
	}
	if maxSec <= 0 {
		maxSec = DefaultTerminalLeaseMaxSec
	}
	if maxSec < minSec {
		maxSec = minSec
	}
	if defaultSec <= 0 {
		defaultSec = fallbackDefault
	}
	return LeasePolicy{
		MinSec:     minSec,
		MaxSec:     maxSec,
		DefaultSec: configsource.ClampInt(defaultSec, minSec, maxSec),
	}
}

func (p LeasePolicy) Resolve(leaseTTLSec *int) (time.Duration, error) {
	seconds := p.DefaultSec
	if leaseTTLSec != nil {
		seconds = *leaseTTLSec
	}
	if seconds < p.MinSec || seconds > p.MaxSec {
		return 0, NewCodedError(
			CodeInvalidPayload,
			fmt.Sprintf("lease_ttl_sec must be between %d and %d", p.MinSec, p.MaxSec),
		)
	}
	return time.Duration(seconds) * time.Second, nil
}

func NormalizeResourceAction(action string) string {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "", ActionValidate:
		return ActionValidate
	case ActionRead:
		return ActionRead
	case ActionExport:
		return ActionExport
	default:
		return ""
	}
}

func ResourceErrorMessage(code, fallback string) string {
	if fallback = strings.TrimSpace(fallback); fallback != "" {
		return fallback
	}
	switch strings.TrimSpace(code) {
	case CodeFileNotFound:
		return "file not found"
	case CodePathIsDir:
		return "path is directory"
	case CodeFileTooLarge:
		return "file exceeds read limit"
	default:
		return "terminal resource operation failed"
	}
}

func PutFileToSignedURL(ctx context.Context, signedURL, filePath string, headers map[string]string) error {
	file, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("open export file: %w", err)
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return fmt.Errorf("stat export file: %w", err)
	}
	return PutReaderToSignedURL(ctx, signedURL, file, stat.Size(), headers)
}

func PutReaderToSignedURL(ctx context.Context, signedURL string, body io.Reader, contentLength int64, headers map[string]string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, signedURL, body)
	if err != nil {
		return fmt.Errorf("build upload request: %w", err)
	}
	if contentLength >= 0 {
		request.ContentLength = contentLength
	}
	for key, value := range headers {
		if key = strings.TrimSpace(key); key != "" {
			request.Header.Set(key, value)
		}
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return fmt.Errorf("upload export file: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		respBody, _ := io.ReadAll(io.LimitReader(response.Body, 1024))
		message := strings.TrimSpace(string(respBody))
		if message == "" {
			message = response.Status
		}
		return fmt.Errorf("upload export file failed: %s", message)
	}
	return nil
}

func TruncateByBytes(value string, maxBytes int) (string, bool) {
	if maxBytes <= 0 || len(value) <= maxBytes {
		return value, false
	}
	return value[:maxBytes], true
}

func SessionIDHash(sessionID string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(sessionID)))
	return hex.EncodeToString(sum[:])
}

func MissingRecoveryResults(candidates []*registryv1.TerminalSessionRecoveryCandidate) []*registryv1.TerminalSessionRecoveryResult {
	results := make([]*registryv1.TerminalSessionRecoveryResult, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate == nil {
			continue
		}
		results = append(results, &registryv1.TerminalSessionRecoveryResult{
			SessionId: candidate.GetSessionId(),
			Status:    registryv1.TerminalSessionRecoveryResult_MISSING,
		})
	}
	return results
}
