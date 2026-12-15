package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeAccountEnv(t *testing.T, dir string, accountID string, content string) string {
	t.Helper()
	path := filepath.Join(dir, accountID+".env")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write account env: %v", err)
	}
	return path
}

func TestValidateAccountEnvDir(t *testing.T) {
	dir := t.TempDir()
	file := writeAccountEnv(t, dir, "acc_a", "A=1\n")

	for _, valid := range []string{"", dir} {
		if err := validateAccountEnvDir(valid); err != nil {
			t.Fatalf("expected %q to be valid, got %v", valid, err)
		}
	}
	for _, invalid := range []string{filepath.Join(dir, "missing"), file} {
		if err := validateAccountEnvDir(invalid); err == nil {
			t.Fatalf("expected %q to be rejected", invalid)
		}
	}
}

func TestAccountEnvFile(t *testing.T) {
	dir := t.TempDir()
	path := writeAccountEnv(t, dir, "acc_a", "# c\n\nGH_TOKEN=x=y\n")

	tests := []struct {
		name      string
		dir       string
		sessionID string
		want      string
	}{
		{"matching account", dir, "obx:acc_a:s1", path},
		{"session id resembling another scope", dir, "obx:acc_a:obx:acc_b:s1", path},
		{"account without file", dir, "obx:acc_b:s1", ""},
		{"session id cannot select another account", dir, "obx:acc_b:obx:acc_a:s1", ""},
		{"path traversal", filepath.Join(dir, "sub"), "obx:../acc_a:s1", ""},
		{"empty account", dir, "obx::s1", ""},
		{"unscoped session", dir, "acc_a", ""},
		{"unknown scope prefix", dir, "other:acc_a:s1", ""},
		{"empty session", dir, "", ""},
		{"feature disabled", "", "obx:acc_a:s1", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := accountEnvFile(tt.dir, tt.sessionID)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("expected %q, got %q", tt.want, got)
			}
		})
	}
}

func TestAccountEnvFileRejectsMalformedWithoutLeaking(t *testing.T) {
	dir := t.TempDir()
	for _, content := range []string{
		"GH_TOKEN s3cret",
		"=s3cret",
		"s3cret",
		"WORKER_SECRET",
		"A B=s3cret",
		"s3cret\xff",
		"GH_TOKEN=s3cret\xff",
	} {
		writeAccountEnv(t, dir, "acc_a", content)
		path, err := accountEnvFile(dir, "obx:acc_a:s1")
		if err == nil || path != "" {
			t.Fatalf("expected %q to be rejected, got path=%q err=%v", content, path, err)
		}
		if !strings.Contains(err.Error(), "line 1") {
			t.Fatalf("expected the line number in %q", err)
		}
		if strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "WORKER_SECRET") {
			t.Fatalf("error exposes file content: %q", err)
		}
	}
}

func TestAccountEnvFileReportsUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "acc_a.env"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := accountEnvFile(dir, "obx:acc_a:s1"); err == nil {
		t.Fatal("expected an error for an unreadable env file")
	}
}

// stubDockerCreates makes every docker command succeed and records the
// arguments of each `docker create`.
func stubDockerCreates(t *testing.T) *[][]string {
	t.Helper()
	original := runDockerCommand
	t.Cleanup(func() { runDockerCommand = original })

	creates := &[][]string{}
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		if args[0] == "create" {
			*creates = append(*creates, slices.Clone(args))
		}
		return dockerCommandResult{ExitCode: 0}
	}
	return creates
}

func TestTerminalSessionManagerAppliesAccountEnv(t *testing.T) {
	creates := stubDockerCreates(t)
	dir := t.TempDir()
	path := writeAccountEnv(t, dir, "acc_a", "GH_TOKEN=one\n")
	manager := newTerminalSessionManager(terminalSessionManagerConfig{
		DockerImage:   "sandbox:test",
		AccountEnvDir: dir,
	})
	defer manager.Close()

	run := func(sessionID string) {
		t.Helper()
		if _, err := manager.Execute(context.Background(), terminalExecRequest{
			Command: "true", SessionID: sessionID, CreateIfMissing: true,
		}); err != nil {
			t.Fatalf("execute %s: %v", sessionID, err)
		}
	}

	run("obx:acc_a:s1")
	if len(*creates) != 1 {
		t.Fatalf("expected one create, got %d", len(*creates))
	}
	args := (*creates)[0]
	flag, image := slices.Index(args, "--env-file"), slices.Index(args, "sandbox:test")
	if flag < 0 || args[flag+1] != path || flag > image {
		t.Fatalf("expected --env-file %s before the image, got %v", path, args)
	}

	writeAccountEnv(t, dir, "acc_a", "not valid any more")
	run("obx:acc_a:s1")
	if len(*creates) != 1 {
		t.Fatalf("expected the existing session to be reused, got %d creates", len(*creates))
	}

	run("obx:acc_b:s1")
	if len(*creates) != 2 || slices.Contains((*creates)[1], "--env-file") {
		t.Fatalf("expected no --env-file for an account without a file, got %v", *creates)
	}
}

func TestTerminalSessionManagerAccountEnvFailure(t *testing.T) {
	creates := stubDockerCreates(t)
	dir := t.TempDir()
	writeAccountEnv(t, dir, "acc_a", "GH_TOKEN s3cret")
	manager := newTerminalSessionManager(terminalSessionManagerConfig{AccountEnvDir: dir})
	defer manager.Close()

	request := terminalExecRequest{Command: "true", SessionID: "obx:acc_a:s1", CreateIfMissing: true}
	_, err := manager.Execute(context.Background(), request)
	var terminalErr *terminalExecError
	if !errors.As(err, &terminalErr) {
		t.Fatalf("expected a terminal error, got %v", err)
	}
	if terminalErr.Code() != "execution_failed" || terminalErr.Error() != "account environment could not be loaded" {
		t.Fatalf("unexpected error %q: %q", terminalErr.Code(), terminalErr.Error())
	}
	if len(*creates) != 0 {
		t.Fatalf("expected no container to be created, got %v", *creates)
	}

	writeAccountEnv(t, dir, "acc_a", "GH_TOKEN=fixed\n")
	if _, err := manager.Execute(context.Background(), request); err != nil {
		t.Fatalf("expected a corrected file to work, got %v", err)
	}
}
