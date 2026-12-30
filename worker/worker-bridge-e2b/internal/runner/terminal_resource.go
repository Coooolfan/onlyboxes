package runner

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-bridge-e2b/internal/e2b"
)

const (
	terminalExportModeWorker  = "worker"
	terminalExportModeSandbox = "sandbox"
	terminalExportLimitMarker = "ONLYBOXES_EXPORT_FILE_TOO_LARGE"
)

const sandboxExportScript = `import base64
import http.client
import json
import os
import sys
import urllib.parse

config = json.loads(base64.b64decode(sys.argv[1]))
file_path = config["file_path"]
url = urllib.parse.urlsplit(config["signed_url"])
if url.scheme not in ("http", "https") or not url.hostname:
    raise ValueError("signed_url must be an absolute HTTP or HTTPS URL")

target = url.path or "/"
if url.query:
    target += "?" + url.query
headers = dict(config.get("headers") or {})
max_bytes = int(config.get("max_bytes") or 0)
size = os.path.getsize(file_path)
if max_bytes > 0 and size > max_bytes:
    raise RuntimeError("ONLYBOXES_EXPORT_FILE_TOO_LARGE")
headers["Content-Length"] = str(size)
connection_type = http.client.HTTPSConnection if url.scheme == "https" else http.client.HTTPConnection
connection = connection_type(url.hostname, url.port)

class LimitedReader:
    def __init__(self, source, limit):
        self.source = source
        self.remaining = limit

    def read(self, size=-1):
        if self.remaining == 0:
            if self.source.read(1):
                raise RuntimeError("ONLYBOXES_EXPORT_FILE_TOO_LARGE")
            return b""
        if self.remaining > 0 and (size < 0 or size > self.remaining):
            size = self.remaining
        chunk = self.source.read(size)
        if self.remaining > 0:
            self.remaining -= len(chunk)
        return chunk

try:
    with open(file_path, "rb") as source:
        body = LimitedReader(source, max_bytes) if max_bytes > 0 else source
        connection.request("PUT", target, body=body, headers=headers)
        response = connection.getresponse()
        response.read(1024)
        if response.status < 200 or response.status >= 300:
            raise RuntimeError("upload returned HTTP status %d" % response.status)
finally:
    connection.close()
`

func (m *terminalSessionManager) ResolveResource(ctx context.Context, req workerbase.TerminalResourcePayload) (workerbase.TerminalResourceResult, error) {
	if m == nil || m.backend == nil {
		return workerbase.TerminalResourceResult{}, workerbase.NewCodedError("execution_failed", terminalExecNotReadyMessage)
	}
	validated, err := workerbase.ValidateTerminalResourcePayload(req)
	if err != nil {
		return workerbase.TerminalResourceResult{}, err
	}

	session, _, err := m.claimSession(validated.SessionID, time.Time{}, false)
	if err != nil {
		return workerbase.TerminalResourceResult{}, err
	}
	if err := m.awaitSessionReady(ctx, session, false); err != nil {
		return workerbase.TerminalResourceResult{}, err
	}
	if err := m.syncSandboxTimeout(ctx, session); err != nil {
		return workerbase.TerminalResourceResult{}, m.handleSessionOpError(validated.SessionID, err, "extend E2B sandbox timeout")
	}
	result, err := m.resolveResource(ctx, session, validated, req.Headers)
	if err != nil {
		return workerbase.TerminalResourceResult{}, m.handleSessionOpError(validated.SessionID, err, "")
	}
	if !m.pool.Release(validated.SessionID, nil) {
		return workerbase.TerminalResourceResult{}, workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
	}
	return result, nil
}

func (m *terminalSessionManager) resolveResource(
	ctx context.Context,
	session *terminalSession,
	req workerbase.ValidatedResourceRequest,
	headers map[string]string,
) (workerbase.TerminalResourceResult, error) {
	sandbox := m.sessionSandbox(session)
	probe, err := m.probeResource(ctx, sandbox, req.FilePath)
	if err != nil {
		return workerbase.TerminalResourceResult{}, err
	}
	result := workerbase.TerminalResourceResult{
		SessionID: session.sessionID,
		FilePath:  req.FilePath,
		MIMEType:  probe.MIMEType,
		SizeBytes: probe.Size,
	}
	switch req.Action {
	case workerbase.ActionValidate:
		return result, nil
	case workerbase.ActionRead:
		file, err := m.backend.ReadFile(ctx, sandbox, req.FilePath, int64(m.outputLimitBytes))
		if errors.Is(err, e2b.ErrFileNotFound) {
			return workerbase.TerminalResourceResult{}, workerbase.NewCodedError(workerbase.CodeFileNotFound, "file not found")
		}
		if errors.Is(err, e2b.ErrFileTooLarge) {
			return workerbase.TerminalResourceResult{}, workerbase.NewCodedError(workerbase.CodeFileTooLarge, "file exceeds read limit")
		}
		if err != nil {
			return workerbase.TerminalResourceResult{}, err
		}
		result.MIMEType = file.MIMEType
		result.SizeBytes = file.Size
		result.Blob = file.Content
		return result, nil
	case workerbase.ActionExport:
		if m.exportMaxBytes > 0 && probe.Size > int64(m.exportMaxBytes) {
			return workerbase.TerminalResourceResult{}, workerbase.NewCodedError(workerbase.CodeFileTooLarge, "file exceeds export limit")
		}
		if err := m.exportResource(ctx, sandbox, req.FilePath, req.SignedURL, headers); err != nil {
			return workerbase.TerminalResourceResult{}, err
		}
		return result, nil
	default:
		return workerbase.TerminalResourceResult{}, workerbase.NewCodedError(workerbase.CodeInvalidPayload, "invalid action")
	}
}

func (m *terminalSessionManager) probeResource(ctx context.Context, sandbox *e2b.Sandbox, filePath string) (workerbase.ResourceProbe, error) {
	encodedPath := base64.StdEncoding.EncodeToString([]byte(filePath))
	script := `import base64,json,mimetypes,os; p=base64.b64decode("` + encodedPath + `").decode(); ` +
		`print(json.dumps(({"error":"file_not_found","message":"file not found"} if not os.path.exists(p) else ` +
		`({"error":"path_is_directory","message":"path is directory"} if os.path.isdir(p) else ` +
		`{"mime_type":mimetypes.guess_type(p)[0] or "application/octet-stream","size_bytes":os.path.getsize(p)}))))`
	command := "python3 -c '" + script + "'"
	output, err := m.backend.Run(ctx, sandbox, command, 64*1024)
	if err != nil {
		return workerbase.ResourceProbe{}, err
	}
	if output.ExitCode != 0 {
		return workerbase.ResourceProbe{}, fmt.Errorf("probe resource failed: exit_code=%d stderr=%s", output.ExitCode, strings.TrimSpace(output.Stderr))
	}
	probe, err := workerbase.DecodeResourceProbe(output.Stdout)
	if err != nil {
		var coded *workerbase.CodedError
		if errors.As(err, &coded) {
			return workerbase.ResourceProbe{}, coded
		}
		return workerbase.ResourceProbe{}, fmt.Errorf("decode resource metadata: %w", err)
	}
	return probe, nil
}

func (m *terminalSessionManager) exportResource(
	ctx context.Context,
	sandbox *e2b.Sandbox,
	filePath, signedURL string,
	headers map[string]string,
) error {
	if m.exportMode == terminalExportModeSandbox {
		return m.exportResourceFromSandbox(ctx, sandbox, filePath, signedURL, headers)
	}
	return m.exportResourceThroughWorker(ctx, sandbox, filePath, signedURL, headers)
}

func (m *terminalSessionManager) exportResourceThroughWorker(
	ctx context.Context,
	sandbox *e2b.Sandbox,
	filePath, signedURL string,
	headers map[string]string,
) error {
	source, err := m.backend.OpenFile(ctx, sandbox, filePath)
	if errors.Is(err, e2b.ErrFileNotFound) {
		return workerbase.NewCodedError(workerbase.CodeFileNotFound, "file not found")
	}
	if err != nil {
		return err
	}
	defer source.Body.Close()
	if m.exportMaxBytes > 0 && source.Size > int64(m.exportMaxBytes) {
		return workerbase.NewCodedError(workerbase.CodeFileTooLarge, "file exceeds export limit")
	}
	var uploadBody io.Reader = source.Body
	if m.exportMaxBytes > 0 {
		uploadBody = &exportLimitReader{
			source:    source.Body,
			remaining: int64(m.exportMaxBytes),
		}
	}
	if err := workerbase.PutReaderToSignedURL(ctx, signedURL, uploadBody, source.Size, headers); err != nil {
		if errors.Is(err, errTerminalExportTooLarge) {
			return workerbase.NewCodedError(workerbase.CodeFileTooLarge, "file exceeds export limit")
		}
		return err
	}
	return nil
}

func (m *terminalSessionManager) exportResourceFromSandbox(
	ctx context.Context,
	sandbox *e2b.Sandbox,
	filePath, signedURL string,
	headers map[string]string,
) error {
	command, err := buildSandboxExportCommand(filePath, signedURL, headers, m.exportMaxBytes)
	if err != nil {
		return err
	}
	output, err := m.backend.Run(ctx, sandbox, command, 64*1024)
	if err != nil {
		return fmt.Errorf("run sandbox export: %w", err)
	}
	if output.ExitCode != 0 {
		message := strings.TrimSpace(output.Stderr)
		if message == "" {
			message = strings.TrimSpace(output.Stdout)
		}
		if message == "" {
			message = "upload command failed"
		}
		if strings.Contains(message, terminalExportLimitMarker) {
			return workerbase.NewCodedError(workerbase.CodeFileTooLarge, "file exceeds export limit")
		}
		return fmt.Errorf("sandbox export failed: exit_code=%d: %s", output.ExitCode, message)
	}
	return nil
}

func buildSandboxExportCommand(filePath, signedURL string, headers map[string]string, maxBytes int) (string, error) {
	payload, err := json.Marshal(struct {
		FilePath  string            `json:"file_path"`
		SignedURL string            `json:"signed_url"`
		Headers   map[string]string `json:"headers,omitempty"`
		MaxBytes  int               `json:"max_bytes,omitempty"`
	}{
		FilePath:  filePath,
		SignedURL: signedURL,
		Headers:   headers,
		MaxBytes:  maxBytes,
	})
	if err != nil {
		return "", fmt.Errorf("encode sandbox export request: %w", err)
	}
	encodedScript := base64.StdEncoding.EncodeToString([]byte(sandboxExportScript))
	encodedPayload := base64.StdEncoding.EncodeToString(payload)
	return "python3 -c 'exec(__import__(\"base64\").b64decode(\"" + encodedScript + "\"))' " + encodedPayload, nil
}

var errTerminalExportTooLarge = errors.New("terminal export exceeds configured limit")

type exportLimitReader struct {
	source    io.Reader
	remaining int64
}

func (r *exportLimitReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.remaining > 0 {
		if int64(len(p)) > r.remaining {
			p = p[:r.remaining]
		}
		n, err := r.source.Read(p)
		r.remaining -= int64(n)
		return n, err
	}
	var probe [1]byte
	n, err := r.source.Read(probe[:])
	if n > 0 {
		return 0, errTerminalExportTooLarge
	}
	return 0, err
}
