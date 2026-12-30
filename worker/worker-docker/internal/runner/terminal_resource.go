package runner

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

const terminalResourceProbeScript = `
import argparse
import base64
import json
import mimetypes
import os
import sys

parser = argparse.ArgumentParser()
parser.add_argument("--action", choices=["validate", "read"], default="validate")
parser.add_argument("--file-path", required=True)
parser.add_argument("--max-read-bytes", type=int, required=True)
args = parser.parse_args()

target = args.file_path
if not os.path.exists(target):
    print(json.dumps({"error": "file_not_found", "message": "file not found"}))
    sys.exit(10)
if os.path.isdir(target):
    print(json.dumps({"error": "path_is_directory", "message": "path is directory"}))
    sys.exit(11)

size_bytes = os.path.getsize(target)
mime_type, _ = mimetypes.guess_type(target)
if not mime_type:
    mime_type = "application/octet-stream"

if args.action == "validate":
    print(json.dumps({"mime_type": mime_type, "size_bytes": size_bytes}))
    sys.exit(0)

limit = args.max_read_bytes
if size_bytes > limit:
    print(json.dumps({
        "error": "file_too_large",
        "message": "file exceeds read limit",
        "mime_type": mime_type,
        "size_bytes": size_bytes,
    }))
    sys.exit(12)

with open(target, "rb") as fh:
    content = fh.read(limit + 1)
if len(content) > limit:
    print(json.dumps({
        "error": "file_too_large",
        "message": "file exceeds read limit",
        "mime_type": mime_type,
        "size_bytes": len(content),
    }))
    sys.exit(12)

print(json.dumps({
    "mime_type": mime_type,
    "size_bytes": len(content),
    "blob": base64.b64encode(content).decode("ascii"),
}))
`

func (m *terminalSessionManager) ResolveResource(ctx context.Context, req workerbase.TerminalResourcePayload) (workerbase.TerminalResourceResult, error) {
	if m == nil {
		return workerbase.TerminalResourceResult{}, workerbase.NewCodedError("execution_failed", terminalExecNotReadyMessage)
	}

	validated, err := workerbase.ValidateTerminalResourcePayload(req)
	if err != nil {
		return workerbase.TerminalResourceResult{}, err
	}

	session, _, err := m.claimSession(validated.SessionID, time.Time{}, false, "")
	if err != nil {
		return workerbase.TerminalResourceResult{}, err
	}
	if err := m.awaitSessionReady(ctx, session, false); err != nil {
		return workerbase.TerminalResourceResult{}, err
	}
	containerName := session.containerName

	resourceResult, err := m.resolveResourceInSession(ctx, validated, containerName, req.Headers)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			m.pool.ReleaseAndDestroy(validated.SessionID)
			return workerbase.TerminalResourceResult{}, err
		}
		var coded *workerbase.CodedError
		if errors.As(err, &coded) && coded.Code() == workerbase.CodeSessionNotFound {
			m.pool.ReleaseAndDestroy(validated.SessionID)
			return workerbase.TerminalResourceResult{}, err
		}
		m.pool.Release(validated.SessionID, nil)
		return workerbase.TerminalResourceResult{}, err
	}

	if !m.pool.Release(validated.SessionID, nil) {
		return workerbase.TerminalResourceResult{}, workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
	}
	return resourceResult, nil
}

func (m *terminalSessionManager) resolveResourceInSession(
	ctx context.Context,
	req workerbase.ValidatedResourceRequest,
	containerName string,
	headers map[string]string,
) (workerbase.TerminalResourceResult, error) {
	probeAction := req.Action
	if req.Action == workerbase.ActionExport {
		probeAction = workerbase.ActionValidate
	}

	probe, err := probeTerminalResource(ctx, containerName, req.FilePath, probeAction, m.outputLimitBytes)
	if err != nil {
		return workerbase.TerminalResourceResult{}, err
	}

	result := workerbase.TerminalResourceResult{
		SessionID: req.SessionID,
		FilePath:  req.FilePath,
		MIMEType:  probe.MIMEType,
		SizeBytes: probe.Size,
	}
	if req.Action == workerbase.ActionExport {
		if m.exportMaxBytes > 0 && probe.Size > int64(m.exportMaxBytes) {
			return workerbase.TerminalResourceResult{}, workerbase.NewCodedError(workerbase.CodeFileTooLarge, "file exceeds export limit")
		}
		if err := exportTerminalResource(ctx, containerName, req.FilePath, req.SignedURL, headers); err != nil {
			return workerbase.TerminalResourceResult{}, err
		}
		return result, nil
	}
	if req.Action != workerbase.ActionRead {
		return result, nil
	}

	blobValue := strings.TrimSpace(probe.Blob)
	if blobValue == "" {
		result.Blob = []byte{}
		return result, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(blobValue)
	if err != nil {
		return workerbase.TerminalResourceResult{}, fmt.Errorf("decode resource blob: %w", err)
	}
	result.Blob = decoded
	return result, nil
}

func probeTerminalResource(
	ctx context.Context,
	containerName string,
	filePath string,
	action string,
	maxReadBytes int,
) (workerbase.ResourceProbe, error) {
	execResult := runDockerCommand(ctx, terminalExecDockerResourceArgs(containerName, action, filePath, maxReadBytes)...)
	if execResult.Err != nil {
		return workerbase.ResourceProbe{}, fmt.Errorf("docker exec failed: %w", execResult.Err)
	}
	if isNoSuchContainerMessage(execResult.Stderr) {
		return workerbase.ResourceProbe{}, workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
	}

	if execResult.ExitCode != 0 {
		if _, err := workerbase.DecodeResourceProbe(execResult.Stdout); err != nil {
			var coded *workerbase.CodedError
			if errors.As(err, &coded) {
				return workerbase.ResourceProbe{}, coded
			}
		}
		return workerbase.ResourceProbe{}, fmt.Errorf(
			"docker exec failed: %s",
			terminalResourceDockerFailureMessage("exit code", execResult.ExitCode, execResult.Stderr, execResult.Stdout),
		)
	}

	probe, err := workerbase.DecodeResourceProbe(execResult.Stdout)
	if err != nil {
		var coded *workerbase.CodedError
		if errors.As(err, &coded) {
			return workerbase.ResourceProbe{}, coded
		}
		return workerbase.ResourceProbe{}, fmt.Errorf("invalid terminalResource result: %w", err)
	}
	return probe, nil
}

func exportTerminalResource(ctx context.Context, containerName string, filePath string, signedURL string, headers map[string]string) error {
	tempFile, err := os.CreateTemp("", "onlyboxes-export-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tempPath := tempFile.Name()
	if closeErr := tempFile.Close(); closeErr != nil {
		os.Remove(tempPath)
		return fmt.Errorf("close temp file: %w", closeErr)
	}
	defer os.Remove(tempPath)

	copyResult := runDockerCommand(ctx, terminalExecDockerCopyArgs(containerName, filePath, tempPath)...)
	if copyResult.Err != nil {
		return fmt.Errorf("docker cp failed: %w", copyResult.Err)
	}
	if isNoSuchContainerMessage(copyResult.Stderr) {
		return workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
	}
	if copyResult.ExitCode != 0 {
		return fmt.Errorf(
			"docker cp failed: %s",
			dockerCommandFailureMessage("exit code", copyResult.ExitCode, copyResult.Stderr),
		)
	}
	return workerbase.PutFileToSignedURL(ctx, signedURL, tempPath, headers)
}

func terminalExecDockerResourceArgs(containerName string, action string, filePath string, maxReadBytes int) []string {
	limit := maxReadBytes
	if limit <= 0 {
		limit = 1
	}
	return []string{
		"exec",
		containerName,
		"python3",
		"-c",
		terminalResourceProbeScript,
		"--action",
		action,
		"--file-path",
		filePath,
		"--max-read-bytes",
		strconv.Itoa(limit),
	}
}

func terminalExecDockerCopyArgs(containerName string, filePath string, targetPath string) []string {
	return []string{
		"cp",
		containerName + ":" + filePath,
		targetPath,
	}
}

func terminalResourceDockerFailureMessage(prefix string, value int, stderr string, stdout string) string {
	message := dockerCommandFailureMessage(prefix, value, stderr)
	if strings.TrimSpace(stderr) != "" {
		return message
	}

	trimmedStdout := strings.TrimSpace(stdout)
	if trimmedStdout == "" {
		return message
	}
	if len(trimmedStdout) > 256 {
		trimmedStdout = trimmedStdout[:256] + "..."
	}
	return message + ", stdout=" + trimmedStdout
}
