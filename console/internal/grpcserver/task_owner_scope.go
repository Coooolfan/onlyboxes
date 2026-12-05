package grpcserver

import (
	"encoding/json"
	"regexp"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var externalTerminalSessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,255}$`)

const (
	taskOwnerScopePrefix                = "obx"
	taskOwnerScopeSeparator             = ":"
	taskRequestScopeSeparator           = "\x00"
	taskCapabilityTerminalExec          = "terminalexec"
	taskCapabilityTerminalLeaseRenew    = "terminalleaserenew"
	taskCapabilityTerminalResource      = "terminalresource"
	taskCapabilityTerminalProxy         = "terminalproxy"
	taskOwnerScopeInvalidPayloadCode    = "invalid_payload"
	taskOwnerScopeInvalidPayloadMessage = "session_id owner mismatch"
)

type terminalSessionIntent uint8

const (
	terminalSessionIntentUnknown terminalSessionIntent = iota
	terminalSessionIntentKnownNew
)

type TerminalExecPayload struct {
	Command         string `json:"command"`
	SessionID       string `json:"session_id,omitempty"`
	VolumeID        string `json:"volume_id,omitempty"`
	CreateIfMissing bool   `json:"create_if_missing,omitempty"`
	LeaseTTLSec     *int   `json:"lease_ttl_sec,omitempty"`
}

type terminalExecScopedPayload = TerminalExecPayload

type terminalResourceScopedPayload struct {
	SessionID string            `json:"session_id"`
	FilePath  string            `json:"file_path"`
	Action    string            `json:"action,omitempty"`
	SignedURL string            `json:"signed_url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
}

type terminalLeaseRenewPayload struct {
	SessionID   string `json:"session_id"`
	LeaseTTLSec int    `json:"lease_ttl_sec"`
}

func normalizeTaskOwnerID(ownerID string) string {
	return strings.TrimSpace(ownerID)
}

func taskRequestScopeKey(ownerID string, requestID string) string {
	return normalizeTaskOwnerID(ownerID) + taskRequestScopeSeparator + strings.TrimSpace(requestID)
}

func scopeTerminalSessionID(ownerID string, externalSessionID string) string {
	normalizedOwnerID := normalizeTaskOwnerID(ownerID)
	normalizedSessionID := strings.TrimSpace(externalSessionID)
	if normalizedOwnerID == "" || normalizedSessionID == "" {
		return normalizedSessionID
	}
	return strings.Join([]string{
		taskOwnerScopePrefix,
		normalizedOwnerID,
		normalizedSessionID,
	}, taskOwnerScopeSeparator)
}

func isValidExternalID(id string) bool {
	return externalTerminalSessionIDPattern.MatchString(id)
}

func validateExternalTerminalSessionID(sessionID string) error {
	if !isValidExternalID(sessionID) {
		return status.Error(codes.InvalidArgument, "session_id must contain only letters, numbers, '.', '_', ':', or '-'")
	}
	return nil
}

func parseScopedTerminalSessionID(scopedSessionID string) (ownerID string, sessionID string, ok bool) {
	normalized := strings.TrimSpace(scopedSessionID)
	parts := strings.SplitN(normalized, taskOwnerScopeSeparator, 3)
	if len(parts) != 3 || parts[0] != taskOwnerScopePrefix {
		return "", "", false
	}
	ownerID = strings.TrimSpace(parts[1])
	sessionID = strings.TrimSpace(parts[2])
	if ownerID == "" || sessionID == "" {
		return "", "", false
	}
	return ownerID, sessionID, true
}

func unscopeTerminalSessionID(ownerID string, scopedSessionID string) (string, bool) {
	normalizedOwnerID := normalizeTaskOwnerID(ownerID)
	normalizedSessionID := strings.TrimSpace(scopedSessionID)
	if normalizedSessionID == "" {
		return "", false
	}
	if normalizedOwnerID == "" {
		return normalizedSessionID, true
	}
	prefix := strings.Join([]string{
		taskOwnerScopePrefix,
		normalizedOwnerID,
	}, taskOwnerScopeSeparator) + taskOwnerScopeSeparator
	if !strings.HasPrefix(normalizedSessionID, prefix) {
		return "", false
	}
	externalSessionID := strings.TrimSpace(strings.TrimPrefix(normalizedSessionID, prefix))
	if externalSessionID == "" {
		return "", false
	}
	return externalSessionID, true
}

func terminalSessionIntentForTaskInput(capability string, inputJSON []byte) terminalSessionIntent {
	if normalizeCapability(capability) != taskCapabilityTerminalExec || len(inputJSON) == 0 {
		return terminalSessionIntentUnknown
	}
	payload := terminalExecScopedPayload{}
	if err := json.Unmarshal(inputJSON, &payload); err != nil {
		return terminalSessionIntentUnknown
	}
	if strings.TrimSpace(payload.SessionID) == "" {
		return terminalSessionIntentKnownNew
	}
	return terminalSessionIntentUnknown
}

func (s *RegistryService) scopeTaskInputByOwner(capability string, ownerID string, inputJSON []byte) ([]byte, error) {
	normalizedOwnerID := normalizeTaskOwnerID(ownerID)
	if normalizedOwnerID == "" || len(inputJSON) == 0 {
		return inputJSON, nil
	}

	switch capability {
	case taskCapabilityTerminalExec:
		payload := terminalExecScopedPayload{}
		if err := json.Unmarshal(inputJSON, &payload); err != nil {
			return inputJSON, nil
		}
		if payload.VolumeID != "" {
			if !isValidExternalID(payload.VolumeID) {
				return nil, status.Error(codes.InvalidArgument, "invalid volume_id")
			}
			payload.VolumeID = scopeTerminalSessionID(normalizedOwnerID, payload.VolumeID)
		}
		sessionID := strings.TrimSpace(payload.SessionID)
		if sessionID == "" {
			if s == nil || s.newTerminalSessionIDFn == nil {
				return nil, status.Error(codes.Internal, "failed to create session_id")
			}
			createdSessionID, err := s.newTerminalSessionIDFn()
			if err != nil {
				return nil, status.Error(codes.Internal, "failed to create session_id")
			}
			sessionID = strings.TrimSpace(createdSessionID)
			if sessionID == "" {
				return nil, status.Error(codes.Internal, "failed to create session_id")
			}
			payload.CreateIfMissing = true
		} else if err := validateExternalTerminalSessionID(sessionID); err != nil {
			return nil, err
		}
		payload.SessionID = scopeTerminalSessionID(normalizedOwnerID, sessionID)
		scopedPayload, err := json.Marshal(payload)
		if err != nil {
			return nil, status.Error(codes.Internal, "failed to encode terminalExec payload")
		}
		return scopedPayload, nil
	case taskCapabilityTerminalResource:
		payload := terminalResourceScopedPayload{}
		if err := json.Unmarshal(inputJSON, &payload); err != nil {
			return inputJSON, nil
		}
		sessionID := strings.TrimSpace(payload.SessionID)
		if sessionID == "" {
			return inputJSON, nil
		}
		if err := validateExternalTerminalSessionID(sessionID); err != nil {
			return nil, err
		}
		payload.SessionID = scopeTerminalSessionID(normalizedOwnerID, sessionID)
		payload.Headers = filterTerminalResourceUploadHeaders(payload.Headers)
		scopedPayload, err := json.Marshal(payload)
		if err != nil {
			return nil, status.Error(codes.Internal, "failed to encode terminalResource payload")
		}
		return scopedPayload, nil
	default:
		return inputJSON, nil
	}
}

func (s *RegistryService) restoreTaskResultOwnerScope(ownerID string, capability string, resultJSON []byte) ([]byte, bool) {
	normalizedOwnerID := normalizeTaskOwnerID(ownerID)
	if normalizedOwnerID == "" || len(resultJSON) == 0 {
		return resultJSON, true
	}
	if capability != taskCapabilityTerminalExec && capability != taskCapabilityTerminalResource {
		return resultJSON, true
	}

	decoded := map[string]any{}
	if err := json.Unmarshal(resultJSON, &decoded); err != nil {
		return resultJSON, true
	}

	sessionIDRaw, ok := decoded["session_id"]
	if !ok {
		return resultJSON, true
	}
	sessionID, ok := sessionIDRaw.(string)
	if !ok {
		return resultJSON, true
	}

	externalSessionID, scopedOK := unscopeTerminalSessionID(normalizedOwnerID, sessionID)
	if !scopedOK {
		// Defensive failure: worker returned a session_id outside the owner scope
		// established when the task was submitted. This blocks mismatched results
		// from being surfaced as successful task output.
		return nil, false
	}
	decoded["session_id"] = externalSessionID

	restoredJSON, err := json.Marshal(decoded)
	if err != nil {
		return nil, false
	}
	return restoredJSON, true
}

func filterTerminalResourceUploadHeaders(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}

	filtered := make(map[string]string, len(headers))
	for name, value := range headers {
		normalizedName := strings.ToLower(strings.TrimSpace(name))
		if normalizedName == "" {
			continue
		}
		if !isAllowedTerminalResourceUploadHeader(normalizedName) {
			continue
		}
		filtered[canonicalTerminalResourceUploadHeaderName(normalizedName)] = value
	}
	if len(filtered) == 0 {
		return nil
	}
	return filtered
}

func isAllowedTerminalResourceUploadHeader(name string) bool {
	return strings.HasPrefix(name, "x-amz-") || name == "content-type" || name == "content-md5"
}

func canonicalTerminalResourceUploadHeaderName(name string) string {
	switch name {
	case "content-type":
		return "Content-Type"
	case "content-md5":
		return "Content-MD5"
	default:
		return name
	}
}
