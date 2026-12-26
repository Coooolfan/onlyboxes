package runner

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

func TestTerminalSessionManagerResolveResourceValidateAndRead(t *testing.T) {
	originalRunDockerCommand := runDockerCommand
	t.Cleanup(func() {
		runDockerCommand = originalRunDockerCommand
	})

	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		if args[0] != "exec" {
			return dockerCommandResult{ExitCode: 0}
		}
		action := argValue(args, "--action")
		switch action {
		case workerbase.ActionValidate:
			return dockerCommandResult{
				Stdout:   `{"mime_type":"text/plain","size_bytes":5}`,
				ExitCode: 0,
			}
		case workerbase.ActionRead:
			return dockerCommandResult{
				Stdout:   `{"mime_type":"text/plain","size_bytes":5,"blob":"aGVsbG8="}`,
				ExitCode: 0,
			}
		default:
			t.Fatalf("unexpected action: %q args=%#v", action, args)
			return dockerCommandResult{}
		}
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{
		LeaseMinSec:      60,
		LeaseMaxSec:      1800,
		LeaseDefaultSec:  60,
		OutputLimitBytes: 1024,
	})
	defer manager.Close()

	manager.pool.Lock()
	manager.pool.PutLocked("sess-1", readyTerminalSession("sess-1", "container-1", time.Now().Add(time.Minute), 0))
	manager.pool.Unlock()

	validateResult, err := manager.ResolveResource(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: "sess-1",
		FilePath:  "/tmp/hello.txt",
		Action:    workerbase.ActionValidate,
	})
	if err != nil {
		t.Fatalf("validate failed: %v", err)
	}
	if validateResult.SizeBytes != 5 || validateResult.MIMEType != "text/plain" {
		t.Fatalf("unexpected validate result: %#v", validateResult)
	}

	readResult, err := manager.ResolveResource(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: "sess-1",
		FilePath:  "/tmp/hello.txt",
		Action:    workerbase.ActionRead,
	})
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if string(readResult.Blob) != "hello" {
		t.Fatalf("unexpected read blob: %q", string(readResult.Blob))
	}
}

func TestTerminalSessionManagerResolveResourceDomainErrors(t *testing.T) {
	originalRunDockerCommand := runDockerCommand
	t.Cleanup(func() {
		runDockerCommand = originalRunDockerCommand
	})

	tests := []struct {
		name      string
		stdout    string
		exitCode  int
		errorCode string
	}{
		{
			name:      "file_not_found",
			stdout:    `{"error":"file_not_found","message":"file not found"}`,
			exitCode:  10,
			errorCode: workerbase.CodeFileNotFound,
		},
		{
			name:      "path_is_directory",
			stdout:    `{"error":"path_is_directory","message":"path is directory"}`,
			exitCode:  11,
			errorCode: workerbase.CodePathIsDir,
		},
		{
			name:      "file_too_large",
			stdout:    `{"error":"file_too_large","message":"file exceeds read limit"}`,
			exitCode:  12,
			errorCode: workerbase.CodeFileTooLarge,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
				if args[0] == "exec" {
					return dockerCommandResult{Stdout: tc.stdout, ExitCode: tc.exitCode}
				}
				return dockerCommandResult{ExitCode: 0}
			}

			manager := newTerminalSessionManager(terminalSessionManagerConfig{
				LeaseMinSec:      60,
				LeaseMaxSec:      1800,
				LeaseDefaultSec:  60,
				OutputLimitBytes: 1024,
			})
			defer manager.Close()

			manager.pool.Lock()
			manager.pool.PutLocked("sess-1", readyTerminalSession("sess-1", "container-1", time.Now().Add(time.Minute), 0))
			manager.pool.Unlock()

			_, err := manager.ResolveResource(context.Background(), workerbase.TerminalResourcePayload{
				SessionID: "sess-1",
				FilePath:  "/tmp/hello.txt",
				Action:    workerbase.ActionRead,
			})
			var terminalErr *workerbase.CodedError
			if !errors.As(err, &terminalErr) || terminalErr.Code() != tc.errorCode {
				t.Fatalf("expected code=%s, got %v", tc.errorCode, err)
			}
		})
	}
}

func TestTerminalSessionManagerResolveResourceProbeExecFailureReportsDockerError(t *testing.T) {
	originalRunDockerCommand := runDockerCommand
	t.Cleanup(func() {
		runDockerCommand = originalRunDockerCommand
	})

	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		if args[0] == "exec" {
			return dockerCommandResult{
				Stdout:   `OCI runtime exec failed: exec: "python3": executable file not found in $PATH`,
				ExitCode: 126,
			}
		}
		return dockerCommandResult{ExitCode: 0}
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{
		LeaseMinSec:      60,
		LeaseMaxSec:      1800,
		LeaseDefaultSec:  60,
		OutputLimitBytes: 1024,
	})
	defer manager.Close()

	manager.pool.Lock()
	manager.pool.PutLocked("sess-1", readyTerminalSession("sess-1", "container-1", time.Now().Add(time.Minute), 0))
	manager.pool.Unlock()

	_, err := manager.ResolveResource(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: "sess-1",
		FilePath:  "/tmp/hello.txt",
		Action:    workerbase.ActionValidate,
	})
	if err == nil || !strings.Contains(err.Error(), `docker exec failed: exit code=126`) || !strings.Contains(err.Error(), `stdout=OCI runtime exec failed`) {
		t.Fatalf("unexpected docker exec error: %v", err)
	}
}

func TestTerminalSessionManagerResolveResourceExportSuccess(t *testing.T) {
	originalRunDockerCommand := runDockerCommand
	t.Cleanup(func() {
		runDockerCommand = originalRunDockerCommand
	})

	var uploadedBody string
	var uploadedACL string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Fatalf("expected PUT request, got %s", r.Method)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read upload body: %v", err)
		}
		uploadedBody = string(body)
		uploadedACL = r.Header.Get("x-amz-acl")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	var copiedTempPath string
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		switch args[0] {
		case "exec":
			return dockerCommandResult{
				Stdout:   `{"mime_type":"text/plain","size_bytes":5}`,
				ExitCode: 0,
			}
		case "cp":
			copiedTempPath = args[2]
			if err := os.WriteFile(copiedTempPath, []byte("hello"), 0o600); err != nil {
				t.Fatalf("write copied temp file: %v", err)
			}
			return dockerCommandResult{ExitCode: 0}
		default:
			return dockerCommandResult{ExitCode: 0}
		}
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{
		LeaseMinSec:      60,
		LeaseMaxSec:      1800,
		LeaseDefaultSec:  60,
		OutputLimitBytes: 1024,
	})
	defer manager.Close()

	manager.pool.Lock()
	manager.pool.PutLocked("sess-1", readyTerminalSession("sess-1", "container-1", time.Now().Add(time.Minute), 0))
	manager.pool.Unlock()

	result, err := manager.ResolveResource(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: "sess-1",
		FilePath:  "/tmp/hello.txt",
		Action:    workerbase.ActionExport,
		SignedURL: server.URL,
		Headers:   map[string]string{"x-amz-acl": "public-read"},
	})
	if err != nil {
		t.Fatalf("export failed: %v", err)
	}
	if result.MIMEType != "text/plain" || result.SizeBytes != 5 || uploadedBody != "hello" || uploadedACL != "public-read" {
		t.Fatalf("unexpected export result: res=%#v body=%q acl=%q", result, uploadedBody, uploadedACL)
	}
	if copiedTempPath == "" {
		t.Fatalf("expected docker cp temp path to be captured")
	}
	if _, err := os.Stat(copiedTempPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected temp file cleanup, got err=%v", err)
	}
}

func TestTerminalSessionManagerResolveResourceExportUploadFailure(t *testing.T) {
	originalRunDockerCommand := runDockerCommand
	t.Cleanup(func() {
		runDockerCommand = originalRunDockerCommand
	})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upload failed", http.StatusInternalServerError)
	}))
	defer server.Close()

	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		switch args[0] {
		case "exec":
			return dockerCommandResult{Stdout: `{"mime_type":"text/plain","size_bytes":5}`, ExitCode: 0}
		case "cp":
			if err := os.WriteFile(args[2], []byte("hello"), 0o600); err != nil {
				t.Fatalf("write copied temp file: %v", err)
			}
			return dockerCommandResult{ExitCode: 0}
		default:
			return dockerCommandResult{ExitCode: 0}
		}
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{
		LeaseMinSec:      60,
		LeaseMaxSec:      1800,
		LeaseDefaultSec:  60,
		OutputLimitBytes: 1024,
	})
	defer manager.Close()

	manager.pool.Lock()
	manager.pool.PutLocked("sess-1", readyTerminalSession("sess-1", "container-1", time.Now().Add(time.Minute), 0))
	manager.pool.Unlock()

	_, err := manager.ResolveResource(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: "sess-1",
		FilePath:  "/tmp/hello.txt",
		Action:    workerbase.ActionExport,
		SignedURL: server.URL,
	})
	if err == nil || !strings.Contains(err.Error(), "upload export file failed") {
		t.Fatalf("expected upload error, got %v", err)
	}
}

func TestTerminalSessionManagerResolveResourceExportRejectsOversizedFile(t *testing.T) {
	originalRunDockerCommand := runDockerCommand
	t.Cleanup(func() {
		runDockerCommand = originalRunDockerCommand
	})

	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		switch args[0] {
		case "exec":
			return dockerCommandResult{Stdout: `{"mime_type":"text/plain","size_bytes":10}`, ExitCode: 0}
		case "cp":
			t.Fatalf("docker cp should not be called for oversized files")
			return dockerCommandResult{}
		default:
			return dockerCommandResult{ExitCode: 0}
		}
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{
		LeaseMinSec:      60,
		LeaseMaxSec:      1800,
		LeaseDefaultSec:  60,
		OutputLimitBytes: 1024,
		ExportMaxBytes:   3,
	})
	defer manager.Close()

	manager.pool.Lock()
	manager.pool.PutLocked("sess-export-limit", readyTerminalSession("sess-export-limit", "container-1", time.Now().Add(time.Minute), 0))
	manager.pool.Unlock()

	_, err := manager.ResolveResource(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: "sess-export-limit",
		FilePath:  "/workspace/large.bin",
		Action:    workerbase.ActionExport,
		SignedURL: "https://uploads.example.com/put",
	})
	var terminalErr *workerbase.CodedError
	if !errors.As(err, &terminalErr) || terminalErr.Code() != workerbase.CodeFileTooLarge {
		t.Fatalf("expected file_too_large, got %v", err)
	}
}

func TestTerminalSessionManagerResolveResourceSessionRules(t *testing.T) {
	manager := newTerminalSessionManager(terminalSessionManagerConfig{
		LeaseMinSec:      60,
		LeaseMaxSec:      1800,
		LeaseDefaultSec:  60,
		OutputLimitBytes: 1024,
	})
	defer manager.Close()

	_, err := manager.ResolveResource(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: "missing",
		FilePath:  "/tmp/hello.txt",
	})
	var terminalErr *workerbase.CodedError
	if !errors.As(err, &terminalErr) || terminalErr.Code() != workerbase.CodeSessionNotFound {
		t.Fatalf("expected session_not_found, got %v", err)
	}

	manager.pool.Lock()
	manager.pool.PutLocked("busy", readyTerminalSession("busy", "container-1", time.Now().Add(time.Minute), 1))
	manager.pool.Unlock()

	_, err = manager.ResolveResource(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: "busy",
		FilePath:  "/tmp/hello.txt",
	})
	if !errors.As(err, &terminalErr) || terminalErr.Code() != workerbase.CodeSessionBusy {
		t.Fatalf("expected session_busy, got %v", err)
	}
}

func TestTerminalSessionManagerResolveResourceTimeoutDestroysSession(t *testing.T) {
	originalRunDockerCommand := runDockerCommand
	t.Cleanup(func() {
		runDockerCommand = originalRunDockerCommand
	})

	var calls [][]string
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		calls = append(calls, append([]string(nil), args...))
		if args[0] == "exec" {
			return dockerCommandResult{Err: context.DeadlineExceeded}
		}
		return dockerCommandResult{ExitCode: 0}
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{
		LeaseMinSec:      60,
		LeaseMaxSec:      1800,
		LeaseDefaultSec:  60,
		OutputLimitBytes: 1024,
	})
	defer manager.Close()

	manager.pool.Lock()
	manager.pool.PutLocked("sess-1", readyTerminalSession("sess-1", "container-1", time.Now().Add(time.Minute), 0))
	manager.pool.Unlock()

	_, err := manager.ResolveResource(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: "sess-1",
		FilePath:  "/tmp/hello.txt",
		Action:    workerbase.ActionRead,
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}

	manager.pool.Lock()
	_, ok := manager.pool.GetLocked("sess-1")
	manager.pool.Unlock()
	if ok {
		t.Fatalf("expected session to be removed after timeout")
	}
	if len(calls) < 2 {
		t.Fatalf("expected exec + rm calls, got %#v", calls)
	}
}

func TestTerminalExecDockerResourceArgs(t *testing.T) {
	got := terminalExecDockerResourceArgs("container-a", workerbase.ActionRead, "/tmp/a.txt", 256)
	want := []string{
		"exec",
		"container-a",
		"python3",
		"-c",
		terminalResourceProbeScript,
		"--action",
		workerbase.ActionRead,
		"--file-path",
		"/tmp/a.txt",
		"--max-read-bytes",
		"256",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected resource args:\nwant=%#v\ngot=%#v", want, got)
	}
}
