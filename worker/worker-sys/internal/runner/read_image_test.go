package runner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

func TestReadImageExecutorValidateAndReadSuccessWithDirectoryAllowRule(t *testing.T) {
	tmpDir := t.TempDir()
	allowedDir := filepath.Join(tmpDir, "allowed")
	if err := os.MkdirAll(allowedDir, 0o755); err != nil {
		t.Fatalf("create allowed dir failed: %v", err)
	}
	imagePath := filepath.Join(allowedDir, "sample.png")
	content := []byte("hello-image")
	if err := os.WriteFile(imagePath, content, 0o600); err != nil {
		t.Fatalf("write test image failed: %v", err)
	}

	executor := newReadImageExecutor([]string{allowedDir})
	validateResult, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  imagePath,
		Action:    workerbase.ActionValidate,
	})
	if err != nil {
		t.Fatalf("validate failed: %v", err)
	}
	if validateResult.SessionID != readImageSessionComputerUse ||
		validateResult.FilePath != filepath.Clean(imagePath) ||
		validateResult.MIMEType != "image/png" ||
		validateResult.SizeBytes != int64(len(content)) ||
		len(validateResult.Blob) != 0 {
		t.Fatalf("unexpected validate result: %#v", validateResult)
	}

	readResult, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  imagePath,
		Action:    workerbase.ActionRead,
	})
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if string(readResult.Blob) != string(content) || readResult.SizeBytes != int64(len(content)) {
		t.Fatalf("unexpected read result: %#v", readResult)
	}
}

func TestReadImageExecutorValidateAndReadSuccessWithFileAllowRule(t *testing.T) {
	tmpDir := t.TempDir()
	imagePath := filepath.Join(tmpDir, "sample.png")
	content := []byte("hello-image")
	if err := os.WriteFile(imagePath, content, 0o600); err != nil {
		t.Fatalf("write test image failed: %v", err)
	}

	executor := newReadImageExecutor([]string{imagePath})
	validateResult, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  imagePath,
		Action:    workerbase.ActionValidate,
	})
	if err != nil || validateResult.MIMEType != "image/png" {
		t.Fatalf("validate failed: res=%#v err=%v", validateResult, err)
	}

	readResult, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  imagePath,
		Action:    workerbase.ActionRead,
	})
	if err != nil || string(readResult.Blob) != string(content) {
		t.Fatalf("read failed: res=%#v err=%v", readResult, err)
	}
}

func TestReadImageExecutorExportSuccess(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "sample.png")
	content := []byte("hello-export")
	if err := os.WriteFile(filePath, content, 0o600); err != nil {
		t.Fatalf("write test image failed: %v", err)
	}

	var uploadedMethod string
	var uploadedLength int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uploadedMethod = r.Method
		uploadedLength = r.ContentLength
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read upload body failed: %v", err)
		}
		if string(body) != string(content) {
			t.Fatalf("unexpected upload body: %q", string(body))
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	executor := newReadImageExecutor([]string{filePath})
	result, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  filePath,
		Action:    workerbase.ActionExport,
		SignedURL: server.URL,
	})
	if err != nil {
		t.Fatalf("export failed: %v", err)
	}
	if uploadedMethod != http.MethodPut || uploadedLength != int64(len(content)) {
		t.Fatalf("unexpected upload: method=%q length=%d", uploadedMethod, uploadedLength)
	}
	if result.MIMEType != "image/png" || result.SizeBytes != int64(len(content)) || len(result.Blob) != 0 {
		t.Fatalf("unexpected export result: %#v", result)
	}
}

func TestReadImageExecutorExportForwardsHeadersAndUploadsOpenedFile(t *testing.T) {
	tmpDir := t.TempDir()
	// Use an extensionless file so detectReadImageMIMEFromFile sniffs bytes via ReadAt
	// before export uploads the opened file descriptor from offset 0.
	filePath := filepath.Join(tmpDir, "sample-no-ext")
	content := append([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, []byte("payload-bytes")...)
	if err := os.WriteFile(filePath, content, 0o600); err != nil {
		t.Fatalf("write test image failed: %v", err)
	}

	var gotContentType string
	var gotCustomHeader string
	var gotBody []byte
	var gotLength int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotContentType = r.Header.Get("Content-Type")
		gotCustomHeader = r.Header.Get("X-Upload-Token")
		gotLength = r.ContentLength
		var err error
		gotBody, err = io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read upload body failed: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	executor := newReadImageExecutor([]string{filePath})
	result, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  filePath,
		Action:    workerbase.ActionExport,
		SignedURL: server.URL,
		Headers: map[string]string{
			"Content-Type":   "image/png",
			"X-Upload-Token": "signed-tok-123",
		},
	})
	if err != nil {
		t.Fatalf("export failed: %v", err)
	}
	if gotContentType != "image/png" || gotCustomHeader != "signed-tok-123" {
		t.Fatalf("export dropped headers: Content-Type=%q X-Upload-Token=%q", gotContentType, gotCustomHeader)
	}
	if gotLength != int64(len(content)) || string(gotBody) != string(content) {
		t.Fatalf("unexpected exported body: len=%d body=%x", gotLength, gotBody)
	}
	if result.MIMEType != "image/png" || result.SizeBytes != int64(len(content)) {
		t.Fatalf("unexpected export result: %#v", result)
	}
}

func TestReadImageExecutorInvalidActionErrorMessage(t *testing.T) {
	executor := newReadImageExecutor([]string{t.TempDir()})
	_, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  "/tmp/a.png",
		Action:    "invalid",
	})
	assertCodedErrorCode(t, err, workerbase.CodeInvalidPayload)
	if !strings.Contains(err.Error(), "action must be validate, read, or export") {
		t.Fatalf("unexpected error message: %v", err)
	}
}

func TestReadImageExecutorRejectsNonComputerUseSession(t *testing.T) {
	executor := newReadImageExecutor([]string{t.TempDir()})
	_, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: "session-1",
		FilePath:  "/tmp/a.png",
		Action:    workerbase.ActionValidate,
	})
	assertCodedErrorCode(t, err, workerbase.CodeSessionNotFound)
}

func TestReadImageExecutorRejectsWhenAllowlistEmpty(t *testing.T) {
	tmpDir := t.TempDir()
	imagePath := filepath.Join(tmpDir, "sample.png")
	if err := os.WriteFile(imagePath, []byte("12345"), 0o600); err != nil {
		t.Fatalf("write test image failed: %v", err)
	}

	executor := newReadImageExecutor(nil)
	_, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  imagePath,
		Action:    workerbase.ActionValidate,
	})
	assertCodedErrorCode(t, err, readImageCodePathNotAllowed)
}

func TestReadImageExecutorRejectsPathOutsideAllowlist(t *testing.T) {
	tmpDir := t.TempDir()
	allowedDir := filepath.Join(tmpDir, "allowed")
	blockedDir := filepath.Join(tmpDir, "blocked")
	if err := os.MkdirAll(allowedDir, 0o755); err != nil {
		t.Fatalf("create allowed dir failed: %v", err)
	}
	if err := os.MkdirAll(blockedDir, 0o755); err != nil {
		t.Fatalf("create blocked dir failed: %v", err)
	}
	blockedFile := filepath.Join(blockedDir, "sample.png")
	if err := os.WriteFile(blockedFile, []byte("blocked"), 0o600); err != nil {
		t.Fatalf("write blocked file failed: %v", err)
	}

	executor := newReadImageExecutor([]string{allowedDir})
	_, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  blockedFile,
		Action:    workerbase.ActionValidate,
	})
	assertCodedErrorCode(t, err, readImageCodePathNotAllowed)
}

func TestReadImageExecutorRejectsTraversalOutsideAllowlist(t *testing.T) {
	tmpDir := t.TempDir()
	allowedDir := filepath.Join(tmpDir, "allowed")
	if err := os.MkdirAll(allowedDir, 0o755); err != nil {
		t.Fatalf("create allowed dir failed: %v", err)
	}
	outsideFile := filepath.Join(tmpDir, "outside.png")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0o600); err != nil {
		t.Fatalf("write outside file failed: %v", err)
	}

	traversalPath := filepath.Join(allowedDir, "..", "outside.png")
	executor := newReadImageExecutor([]string{allowedDir})
	_, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  traversalPath,
		Action:    workerbase.ActionValidate,
	})
	assertCodedErrorCode(t, err, readImageCodePathNotAllowed)
}

func TestReadImageExecutorExportRejectsPathOutsideAllowlist(t *testing.T) {
	tmpDir := t.TempDir()
	allowedDir := filepath.Join(tmpDir, "allowed")
	blockedDir := filepath.Join(tmpDir, "blocked")
	if err := os.MkdirAll(allowedDir, 0o755); err != nil {
		t.Fatalf("create allowed dir failed: %v", err)
	}
	if err := os.MkdirAll(blockedDir, 0o755); err != nil {
		t.Fatalf("create blocked dir failed: %v", err)
	}
	blockedFile := filepath.Join(blockedDir, "sample.png")
	if err := os.WriteFile(blockedFile, []byte("blocked"), 0o600); err != nil {
		t.Fatalf("write blocked file failed: %v", err)
	}

	executor := newReadImageExecutor([]string{allowedDir})
	_, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  blockedFile,
		Action:    workerbase.ActionExport,
		SignedURL: "https://uploads.example.com/put",
	})
	assertCodedErrorCode(t, err, readImageCodePathNotAllowed)
}

func TestReadImageExecutorRejectsSymlinkEscape(t *testing.T) {
	tmpDir := t.TempDir()
	allowedDir := filepath.Join(tmpDir, "allowed")
	if err := os.MkdirAll(allowedDir, 0o755); err != nil {
		t.Fatalf("create allowed dir failed: %v", err)
	}
	outsideFile := filepath.Join(tmpDir, "outside.png")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0o600); err != nil {
		t.Fatalf("write outside file failed: %v", err)
	}
	linkPath := filepath.Join(allowedDir, "escape.png")
	if err := os.Symlink(outsideFile, linkPath); err != nil {
		t.Skipf("symlink not available: %v", err)
	}

	executor := newReadImageExecutor([]string{allowedDir})
	_, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  linkPath,
		Action:    workerbase.ActionRead,
	})
	assertCodedErrorCode(t, err, readImageCodePathNotAllowed)
}

func TestReadImageExecutorRejectsDirectoryPath(t *testing.T) {
	tmpDir := t.TempDir()
	allowedDir := filepath.Join(tmpDir, "allowed")
	if err := os.MkdirAll(allowedDir, 0o755); err != nil {
		t.Fatalf("create allowed dir failed: %v", err)
	}

	executor := newReadImageExecutor([]string{allowedDir})
	_, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  allowedDir,
		Action:    workerbase.ActionValidate,
	})
	assertCodedErrorCode(t, err, workerbase.CodePathIsDir)
}

func TestReadImageExecutorMissingFileReturnsFileNotFound(t *testing.T) {
	tmpDir := t.TempDir()
	missingPath := filepath.Join(tmpDir, "missing.png")

	executor := newReadImageExecutor([]string{missingPath})
	_, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  missingPath,
		Action:    workerbase.ActionRead,
	})
	assertCodedErrorCode(t, err, workerbase.CodeFileNotFound)
}

func TestReadImageEnsurePathBindingRejectsReplacedFileAfterOpen(t *testing.T) {
	tmpDir := t.TempDir()
	allowedDir := filepath.Join(tmpDir, "allowed")
	if err := os.MkdirAll(allowedDir, 0o755); err != nil {
		t.Fatalf("create allowed dir failed: %v", err)
	}
	originalPath := filepath.Join(allowedDir, "original.png")
	replacementPath := filepath.Join(allowedDir, "replacement.png")
	if err := os.WriteFile(originalPath, []byte("original"), 0o600); err != nil {
		t.Fatalf("write original file failed: %v", err)
	}
	if err := os.WriteFile(replacementPath, []byte("replacement"), 0o600); err != nil {
		t.Fatalf("write replacement file failed: %v", err)
	}

	executor := newReadImageExecutor([]string{allowedDir})
	file, openedInfo, err := openReadImageFile(originalPath)
	if err != nil {
		t.Fatalf("open original file failed: %v", err)
	}
	defer file.Close()

	if err := os.Remove(originalPath); err != nil {
		t.Fatalf("remove original path failed: %v", err)
	}
	if err := os.Rename(replacementPath, originalPath); err != nil {
		t.Fatalf("replace path with new file failed: %v", err)
	}

	err = executor.ensureReadImagePathBinding(originalPath, openedInfo)
	assertCodedErrorCode(t, err, readImageCodePathNotAllowed)
}

func TestReadImageEnsurePathBindingRejectsSymlinkSwapAfterOpen(t *testing.T) {
	tmpDir := t.TempDir()
	allowedDir := filepath.Join(tmpDir, "allowed")
	if err := os.MkdirAll(allowedDir, 0o755); err != nil {
		t.Fatalf("create allowed dir failed: %v", err)
	}
	originalPath := filepath.Join(allowedDir, "original.png")
	outsidePath := filepath.Join(tmpDir, "outside.png")
	if err := os.WriteFile(originalPath, []byte("original"), 0o600); err != nil {
		t.Fatalf("write original file failed: %v", err)
	}
	if err := os.WriteFile(outsidePath, []byte("outside"), 0o600); err != nil {
		t.Fatalf("write outside file failed: %v", err)
	}

	executor := newReadImageExecutor([]string{allowedDir})
	file, openedInfo, err := openReadImageFile(originalPath)
	if err != nil {
		t.Fatalf("open original file failed: %v", err)
	}
	defer file.Close()

	if err := os.Remove(originalPath); err != nil {
		t.Fatalf("remove original path failed: %v", err)
	}
	if err := os.Symlink(outsidePath, originalPath); err != nil {
		t.Skipf("symlink not available: %v", err)
	}

	err = executor.ensureReadImagePathBinding(originalPath, openedInfo)
	assertCodedErrorCode(t, err, readImageCodePathNotAllowed)
}

func TestReadImageExecutorMIMEExtensionPriority(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "sample.png")
	if err := os.WriteFile(filePath, []byte("plain-text"), 0o600); err != nil {
		t.Fatalf("write file failed: %v", err)
	}

	executor := newReadImageExecutor([]string{filePath})
	result, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  filePath,
		Action:    workerbase.ActionValidate,
	})
	if err != nil || result.MIMEType != "image/png" {
		t.Fatalf("validate failed: res=%#v err=%v", result, err)
	}
}

func TestReadImageExecutorMIMESniffFallback(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "image-no-ext")
	pngHeader := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	if err := os.WriteFile(filePath, pngHeader, 0o600); err != nil {
		t.Fatalf("write file failed: %v", err)
	}

	executor := newReadImageExecutor([]string{filePath})
	result, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  filePath,
		Action:    workerbase.ActionValidate,
	})
	if err != nil || result.MIMEType != "image/png" {
		t.Fatalf("validate failed: res=%#v err=%v", result, err)
	}
}

func TestDetectReadImageMIMEFromFileUsesFileHandle(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "image-no-ext")
	pngHeader := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	if err := os.WriteFile(filePath, pngHeader, 0o600); err != nil {
		t.Fatalf("write file failed: %v", err)
	}

	file, _, err := openReadImageFile(filePath)
	if err != nil {
		t.Fatalf("open file failed: %v", err)
	}
	defer file.Close()

	if err := os.Remove(filePath); err != nil {
		t.Fatalf("remove path failed: %v", err)
	}

	mimeType, err := detectReadImageMIMEFromFile(filePath, file)
	if err != nil || mimeType != "image/png" {
		t.Fatalf("detect mime failed: mime=%q err=%v", mimeType, err)
	}

	content, err := io.ReadAll(file)
	if err != nil || string(content) != string(pngHeader) {
		t.Fatalf("unexpected content from opened fd: %x err=%v", content, err)
	}
}

func TestReadImageExecutorMIMEFallbackToOctetStream(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "empty-no-ext")
	if err := os.WriteFile(filePath, []byte{}, 0o600); err != nil {
		t.Fatalf("write file failed: %v", err)
	}

	executor := newReadImageExecutor([]string{filePath})
	result, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  filePath,
		Action:    workerbase.ActionValidate,
	})
	if err != nil || result.MIMEType != "application/octet-stream" {
		t.Fatalf("validate failed: res=%#v err=%v", result, err)
	}
}

func TestReadImageExecutorExportRequiresSignedURL(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "sample.png")
	if err := os.WriteFile(filePath, []byte("hello-export"), 0o600); err != nil {
		t.Fatalf("write test file failed: %v", err)
	}

	executor := newReadImageExecutor([]string{filePath})
	_, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  filePath,
		Action:    workerbase.ActionExport,
	})
	assertCodedErrorCode(t, err, workerbase.CodeInvalidPayload)
}

func TestReadImageExecutorExportPropagatesUploadFailure(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "sample.png")
	if err := os.WriteFile(filePath, []byte("hello-export"), 0o600); err != nil {
		t.Fatalf("write test file failed: %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()

	executor := newReadImageExecutor([]string{filePath})
	_, err := executor.Execute(context.Background(), workerbase.TerminalResourcePayload{
		SessionID: readImageSessionComputerUse,
		FilePath:  filePath,
		Action:    workerbase.ActionExport,
		SignedURL: server.URL,
	})
	if err == nil || !strings.Contains(err.Error(), "upload export file failed: boom") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestCommandHandlersReadImageDispatch(t *testing.T) {
	t.Run("domain_error", func(t *testing.T) {
		handlers := commandHandlers{
			readImage: func(_ context.Context, _ workerbase.TerminalResourcePayload) (workerbase.TerminalResourceResult, error) {
				return workerbase.TerminalResourceResult{}, workerbase.NewCodedError(workerbase.CodeFileNotFound, "file not found")
			},
		}
		req := handlers.dispatch(context.Background(), &registryv1.CommandDispatch{
			CommandId:   "cmd-read-image-domain",
			Capability:  readImageCapabilityDeclared,
			PayloadJson: []byte(`{"session_id":"computerUse","file_path":"/tmp/a.png","action":"read"}`),
		})
		if code := req.GetCommandResult().GetError().GetCode(); code != workerbase.CodeFileNotFound {
			t.Fatalf("expected error code %q, got %q", workerbase.CodeFileNotFound, code)
		}
	})

	t.Run("read_success", func(t *testing.T) {
		handlers := commandHandlers{
			readImage: func(_ context.Context, req workerbase.TerminalResourcePayload) (workerbase.TerminalResourceResult, error) {
				if req.SessionID != readImageSessionComputerUse || req.FilePath != "/tmp/a.png" || req.Action != workerbase.ActionRead {
					t.Fatalf("unexpected readImage request: %#v", req)
				}
				return workerbase.TerminalResourceResult{
					SessionID: readImageSessionComputerUse,
					FilePath:  "/tmp/a.png",
					MIMEType:  "image/png",
					SizeBytes: 3,
					Blob:      []byte("abc"),
				}, nil
			},
		}
		req := handlers.dispatch(context.Background(), &registryv1.CommandDispatch{
			CommandId:   "cmd-read-image-ok",
			Capability:  readImageCapabilityDeclared,
			PayloadJson: []byte(`{"session_id":"computerUse","file_path":"/tmp/a.png","action":"read"}`),
		})
		result := req.GetCommandResult()
		if result == nil || result.GetError() != nil {
			t.Fatalf("expected success, got %#v", result)
		}
		var decoded workerbase.TerminalResourceResult
		if err := json.Unmarshal(result.GetPayloadJson(), &decoded); err != nil || decoded.MIMEType != "image/png" || string(decoded.Blob) != "abc" {
			t.Fatalf("unexpected readImage payload: %#v err=%v", decoded, err)
		}
	})

	t.Run("export_passes_signed_url", func(t *testing.T) {
		handlers := commandHandlers{
			readImage: func(_ context.Context, req workerbase.TerminalResourcePayload) (workerbase.TerminalResourceResult, error) {
				if req.SessionID != readImageSessionComputerUse ||
					req.FilePath != "/tmp/a.png" ||
					req.Action != workerbase.ActionExport ||
					req.SignedURL != "https://uploads.example.com/put" {
					t.Fatalf("unexpected readImage request: %#v", req)
				}
				return workerbase.TerminalResourceResult{
					SessionID: readImageSessionComputerUse,
					FilePath:  "/tmp/a.png",
					MIMEType:  "image/png",
					SizeBytes: 3,
				}, nil
			},
		}
		req := handlers.dispatch(context.Background(), &registryv1.CommandDispatch{
			CommandId:   "cmd-read-image-export",
			Capability:  readImageCapabilityDeclared,
			PayloadJson: []byte(`{"session_id":"computerUse","file_path":"/tmp/a.png","action":"export","signed_url":"https://uploads.example.com/put"}`),
		})
		if result := req.GetCommandResult(); result == nil || result.GetError() != nil {
			t.Fatalf("expected success, got %#v", result)
		}
	})
}
