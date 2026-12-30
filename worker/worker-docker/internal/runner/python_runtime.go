package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/config"
)

type pythonExecRunner struct {
	dockerImage   string
	memoryLimit   string
	cpuLimit      string
	pidsLimit     int
	dockerNetwork string
}

func newPythonExecRunner(dockerImage, memoryLimit, cpuLimit string, pidsLimit int, dockerNetwork string) *pythonExecRunner {
	return &pythonExecRunner{
		dockerImage:   dockerImage,
		memoryLimit:   memoryLimit,
		cpuLimit:      cpuLimit,
		pidsLimit:     pidsLimit,
		dockerNetwork: strings.TrimSpace(dockerNetwork),
	}
}

func (r *pythonExecRunner) Execute(ctx context.Context, code string) (workerbase.PythonExecResult, error) {
	if r == nil {
		return runPythonExecInDocker(ctx, "", "", "", 0, "", code)
	}
	return runPythonExecInDocker(ctx, r.dockerImage, r.memoryLimit, r.cpuLimit, r.pidsLimit, r.dockerNetwork, code)
}

type dockerCommandResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
	Err      error
}

type dockerContainerState struct {
	Status   string
	ExitCode int
}

func runPythonExecInDocker(ctx context.Context, dockerImage, memoryLimit, cpuLimit string, pidsLimit int, dockerNetwork, code string) (workerbase.PythonExecResult, error) {
	containerName := pythonExecContainerNameFn()

	createResult := runDockerCommand(ctx, pythonExecDockerCreateArgs(containerName, dockerImage, memoryLimit, cpuLimit, pidsLimit, dockerNetwork, code)...)
	if createResult.Err != nil {
		return workerbase.PythonExecResult{}, fmt.Errorf("docker create failed: %w", createResult.Err)
	}
	if createResult.ExitCode != 0 {
		return workerbase.PythonExecResult{}, fmt.Errorf("docker create failed: %s", dockerCommandFailureMessage("exit code", createResult.ExitCode, createResult.Stderr))
	}

	defer forceRemoveContainer("pythonExec", containerName, pythonExecCleanupTimeout)

	startResult := runDockerCommand(ctx, pythonExecDockerStartArgs(containerName)...)
	if startResult.Err != nil {
		if errors.Is(startResult.Err, context.DeadlineExceeded) || errors.Is(startResult.Err, context.Canceled) {
			return workerbase.PythonExecResult{}, startResult.Err
		}
		return workerbase.PythonExecResult{}, fmt.Errorf("docker start failed: %w", startResult.Err)
	}

	if startResult.ExitCode == 0 {
		return workerbase.PythonExecResult{
			Output:   startResult.Stdout,
			Stderr:   startResult.Stderr,
			ExitCode: 0,
		}, nil
	}

	state, stateErr := inspectPythonExecContainerState(containerName)
	if stateErr != nil {
		return workerbase.PythonExecResult{}, fmt.Errorf("docker start failed with exit code %d: inspect failed: %w", startResult.ExitCode, stateErr)
	}
	if !isTerminalPythonExecContainerState(state.Status) {
		return workerbase.PythonExecResult{}, fmt.Errorf(
			"docker start failed: state=%s %s",
			state.Status,
			dockerCommandFailureMessage("exit code", startResult.ExitCode, startResult.Stderr),
		)
	}

	return workerbase.PythonExecResult{
		Output:   startResult.Stdout,
		Stderr:   startResult.Stderr,
		ExitCode: state.ExitCode,
	}, nil
}

func runDockerCommandCLI(ctx context.Context, args ...string) dockerCommandResult {
	command := exec.CommandContext(ctx, "docker", args...)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr

	err := command.Run()
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return dockerCommandResult{
				Stdout: stdout.String(),
				Stderr: stderr.String(),
				Err:    err,
			}
		}

		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return dockerCommandResult{
				Stdout:   stdout.String(),
				Stderr:   stderr.String(),
				ExitCode: exitErr.ExitCode(),
			}
		}

		return dockerCommandResult{
			Stdout: stdout.String(),
			Stderr: stderr.String(),
			Err:    err,
		}
	}

	return dockerCommandResult{
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		ExitCode: 0,
	}
}

func pythonExecDockerCreateArgs(containerName, dockerImage, memoryLimit, cpuLimit string, pidsLimit int, dockerNetwork, code string) []string {
	resolvedDockerImage := strings.TrimSpace(dockerImage)
	if resolvedDockerImage == "" {
		resolvedDockerImage = config.DefaultPythonExecDockerImage
	}
	resolvedMemoryLimit := strings.TrimSpace(memoryLimit)
	if resolvedMemoryLimit == "" {
		resolvedMemoryLimit = config.DefaultPythonExecMemoryLimit
	}
	resolvedCPULimit := strings.TrimSpace(cpuLimit)
	if resolvedCPULimit == "" {
		resolvedCPULimit = config.DefaultPythonExecCPULimit
	}
	resolvedPidsLimit := pidsLimit
	if resolvedPidsLimit <= 0 {
		resolvedPidsLimit = config.DefaultPythonExecPidsLimit
	}

	args := []string{
		"create",
		"--name", containerName,
		"--label", pythonExecManagedLabel,
		"--label", pythonExecCapabilityLabel,
		"--label", pythonExecRuntimeLabel,
		"--memory", resolvedMemoryLimit,
		"--cpus", resolvedCPULimit,
		"--pids-limit", strconv.Itoa(resolvedPidsLimit),
	}
	if network := strings.TrimSpace(dockerNetwork); network != "" {
		args = append(args, "--network", network)
	}
	return append(args,
		"--entrypoint", "sh",
		resolvedDockerImage,
		"-c",
		`printf '%s' "$1" > /tmp/script.py && uv run /tmp/script.py`,
		"_",
		code,
	)
}

func pythonExecDockerStartArgs(containerName string) []string {
	return []string{"start", "-a", containerName}
}

func pythonExecDockerInspectArgs(containerName string) []string {
	return []string{
		"inspect",
		"-f",
		"{{.State.Status}}|{{.State.ExitCode}}",
		containerName,
	}
}

func pythonExecDockerRemoveArgs(containerName string) []string {
	return []string{"rm", "-f", containerName}
}

func inspectPythonExecContainerState(containerName string) (dockerContainerState, error) {
	inspectCtx, cancel := context.WithTimeout(context.Background(), pythonExecInspectTimeout)
	defer cancel()

	result := runDockerCommand(inspectCtx, pythonExecDockerInspectArgs(containerName)...)
	if result.Err != nil {
		return dockerContainerState{}, result.Err
	}
	if result.ExitCode != 0 {
		return dockerContainerState{}, errors.New(dockerCommandFailureMessage("exit code", result.ExitCode, result.Stderr))
	}

	parts := strings.Split(strings.TrimSpace(result.Stdout), "|")
	if len(parts) != 2 {
		return dockerContainerState{}, fmt.Errorf("unexpected docker inspect output: %q", strings.TrimSpace(result.Stdout))
	}

	exitCode, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil {
		return dockerContainerState{}, fmt.Errorf("invalid container exit code: %w", err)
	}

	return dockerContainerState{
		Status:   strings.TrimSpace(parts[0]),
		ExitCode: exitCode,
	}, nil
}

func forceRemoveContainer(logPrefix, containerName string, timeout time.Duration) bool {
	containerName = strings.TrimSpace(containerName)
	if containerName == "" {
		return false
	}

	cleanupCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	result := runDockerCommand(cleanupCtx, pythonExecDockerRemoveArgs(containerName)...)
	if result.Err != nil {
		workerbase.Warnf("%s cleanup failed: container=%s err=%v", logPrefix, containerName, result.Err)
		return false
	}
	if result.ExitCode != 0 && !isNoSuchContainerMessage(result.Stderr) {
		workerbase.Warnf(
			"%s cleanup failed: container=%s %s",
			logPrefix,
			containerName,
			dockerCommandFailureMessage("exit code", result.ExitCode, result.Stderr),
		)
		return false
	}
	return true
}

func newPythonExecContainerName() string {
	return pythonExecContainerPrefix + strings.ToLower(rand.Text())
}

func dockerCommandFailureMessage(prefix string, value int, stderr string) string {
	message := fmt.Sprintf("%s=%d", prefix, value)
	if trimmed := strings.TrimSpace(stderr); trimmed != "" {
		message = message + ", stderr=" + trimmed
	}
	return message
}

func isTerminalPythonExecContainerState(state string) bool {
	normalized := strings.TrimSpace(strings.ToLower(state))
	return normalized == "exited" || normalized == "dead"
}

func isNoSuchContainerMessage(stderr string) bool {
	return strings.Contains(strings.ToLower(stderr), "no such container")
}
