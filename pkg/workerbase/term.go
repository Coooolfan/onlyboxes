package workerbase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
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
		DefaultSec: max(minSec, min(defaultSec, maxSec)),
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

type ValidatedResourceRequest struct {
	SessionID string
	FilePath  string
	Action    string
	SignedURL string
}

func ValidateTerminalResourcePayload(req TerminalResourcePayload) (ValidatedResourceRequest, error) {
	sessionID := strings.TrimSpace(req.SessionID)
	filePath := strings.TrimSpace(req.FilePath)
	if sessionID == "" || filePath == "" {
		return ValidatedResourceRequest{}, NewCodedError(CodeInvalidPayload, "session_id and file_path are required")
	}
	action := NormalizeResourceAction(req.Action)
	if action == "" {
		return ValidatedResourceRequest{}, NewCodedError(CodeInvalidPayload, "action must be validate, read, or export")
	}
	signedURL := strings.TrimSpace(req.SignedURL)
	if action == ActionExport && signedURL == "" {
		return ValidatedResourceRequest{}, NewCodedError(CodeInvalidPayload, "signed_url is required for export")
	}
	return ValidatedResourceRequest{
		SessionID: sessionID,
		FilePath:  filePath,
		Action:    action,
		SignedURL: signedURL,
	}, nil
}

type ResourceProbe struct {
	Error    string `json:"error,omitempty"`
	Message  string `json:"message,omitempty"`
	MIMEType string `json:"mime_type,omitempty"`
	Size     int64  `json:"size_bytes"`
	Blob     string `json:"blob,omitempty"`
}

func DecodeResourceProbe(stdout string) (ResourceProbe, error) {
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		return ResourceProbe{}, errors.New("empty output")
	}
	var probe ResourceProbe
	if err := json.Unmarshal([]byte(trimmed), &probe); err != nil {
		return ResourceProbe{}, err
	}
	if code := strings.TrimSpace(probe.Error); code != "" {
		return ResourceProbe{}, NewCodedError(code, ResourceErrorMessage(code, probe.Message))
	}
	if strings.TrimSpace(probe.MIMEType) == "" {
		probe.MIMEType = "application/octet-stream"
	}
	return probe, nil
}

type TerminalRecoveryHooks struct {
	ExecutorKind   string
	RecoverOne     func(ctx context.Context, sessionID string, leaseExpiresAt time.Time) (registryv1.TerminalSessionRecoveryResult_Status, int)
	OnExpired      func(sessionID string)
	CleanupOrphans func(ctx context.Context, recoveredSessionIDs map[string]struct{}) (discovered, cleaned int)
}

func RunTerminalRecovery(
	ctx context.Context,
	candidates []*registryv1.TerminalSessionRecoveryCandidate,
	hooks TerminalRecoveryHooks,
) []*registryv1.TerminalSessionRecoveryResult {
	startedAt := time.Now()
	results := make([]*registryv1.TerminalSessionRecoveryResult, 0, len(candidates))
	recoveredSessionIDs := make(map[string]struct{}, len(candidates))
	discovered := 0
	now := time.Now()
	counts := map[registryv1.TerminalSessionRecoveryResult_Status]int{}

	for _, candidate := range candidates {
		if ctx.Err() != nil {
			break
		}
		if candidate == nil {
			continue
		}
		sessionID := strings.TrimSpace(candidate.GetSessionId())
		leaseExpiresAt := time.UnixMilli(candidate.GetLeaseExpiresUnixMs())
		status := registryv1.TerminalSessionRecoveryResult_INVALID
		if sessionID != "" && candidate.GetLeaseExpiresUnixMs() > 0 && leaseExpiresAt.After(now) {
			var found int
			status, found = hooks.RecoverOne(ctx, sessionID, leaseExpiresAt)
			discovered += found
		} else if sessionID != "" && hooks.OnExpired != nil {
			hooks.OnExpired(sessionID)
		}
		if status == registryv1.TerminalSessionRecoveryResult_RECOVERED {
			recoveredSessionIDs[sessionID] = struct{}{}
		}
		counts[status]++
		results = append(results, &registryv1.TerminalSessionRecoveryResult{
			SessionId: sessionID,
			Status:    status,
		})
	}

	orphanCleaned := 0
	if hooks.CleanupOrphans != nil && ctx.Err() == nil {
		orphanDiscovered, cleaned := hooks.CleanupOrphans(ctx, recoveredSessionIDs)
		discovered += orphanDiscovered
		orphanCleaned = cleaned
	}

	Infof(
		"terminal recovery completed: executor_kind=%s discovered=%d candidate=%d recovered=%d missing=%d invalid=%d orphan_cleaned=%d duration_ms=%d recovery_failures=%d",
		hooks.ExecutorKind,
		discovered,
		len(results),
		counts[registryv1.TerminalSessionRecoveryResult_RECOVERED],
		counts[registryv1.TerminalSessionRecoveryResult_MISSING],
		counts[registryv1.TerminalSessionRecoveryResult_INVALID],
		orphanCleaned,
		time.Since(startedAt).Milliseconds(),
		counts[registryv1.TerminalSessionRecoveryResult_INVALID],
	)
	return results
}
