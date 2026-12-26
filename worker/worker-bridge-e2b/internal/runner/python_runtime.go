package runner

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

const pythonExecCleanupTimeout = 10 * time.Second

type pythonExecRunner struct {
	backend    e2bBackend
	template   string
	timeoutSec int
}

func newPythonExecRunner(backend e2bBackend, template string, timeoutSec int) *pythonExecRunner {
	return &pythonExecRunner{
		backend:    backend,
		template:   strings.TrimSpace(template),
		timeoutSec: timeoutSec,
	}
}

func (r *pythonExecRunner) Execute(ctx context.Context, code string) (workerbase.PythonExecResult, error) {
	if r == nil || r.backend == nil {
		return workerbase.PythonExecResult{}, errors.New("E2B python executor is unavailable")
	}
	timeoutSec := r.timeoutSec
	if deadline, ok := ctx.Deadline(); ok {
		remaining := int(time.Until(deadline).Seconds()) + 1
		if remaining > 0 && remaining < timeoutSec {
			timeoutSec = remaining
		}
	}
	if timeoutSec <= 0 {
		timeoutSec = 60
	}
	sandbox, err := r.backend.CreateWithMetadata(ctx, r.template, timeoutSec, map[string]string{
		terminalSessionWorkerMetadataKey: terminalSessionWorkerMetadata,
	})
	if err != nil {
		return workerbase.PythonExecResult{}, fmt.Errorf("create E2B python sandbox: %w", err)
	}
	defer r.killSandbox(sandbox.ID)

	encoded := base64.StdEncoding.EncodeToString([]byte(code))
	command := "printf '%s' '" + encoded + "' | base64 -d > /tmp/onlyboxes-pythonexec.py && uv run /tmp/onlyboxes-pythonexec.py"
	result, err := r.backend.Run(ctx, sandbox, command, -1)
	if err != nil {
		return workerbase.PythonExecResult{}, err
	}
	return workerbase.PythonExecResult{
		Output:   result.Stdout,
		Stderr:   result.Stderr,
		ExitCode: result.ExitCode,
	}, nil
}

func (r *pythonExecRunner) killSandbox(sandboxID string) {
	ctx, cancel := context.WithTimeout(context.Background(), pythonExecCleanupTimeout)
	defer cancel()
	if err := r.backend.Kill(ctx, sandboxID); err != nil {
		workerbase.Warnf("pythonExec cleanup failed: sandbox_id=%s err=%v", sandboxID, err)
	}
}
