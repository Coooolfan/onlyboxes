package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/proxytoken"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase/workerbasetest"
	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/config"
)

func TestRunReturnsContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := Run(ctx, testConfig())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestBuildHelloCarriesWorkerSecretAndTerminalCapacity(t *testing.T) {
	cfg := testConfig()
	cfg.TerminalMaxActiveSessions = 12
	hello, err := buildHello(cfg, 7)
	if err != nil {
		t.Fatalf("buildHello failed: %v", err)
	}

	if hello.GetNodeId() != cfg.WorkerID || hello.GetWorkerSecret() != cfg.WorkerSecret {
		t.Fatalf("unexpected identity in hello: %#v", hello)
	}
	capacity := hello.GetTerminalSessionCapacity()
	if capacity == nil || capacity.GetMaxActiveSessions() != 12 || capacity.GetActiveSessionCount() != 7 {
		t.Fatalf("unexpected terminal session capacity: %#v", capacity)
	}
	capabilityByName := make(map[string]int32, len(hello.GetCapabilities()))
	for _, capability := range hello.GetCapabilities() {
		capabilityByName[capability.GetName()] = capability.GetMaxInflight()
	}
	if len(capabilityByName) != 5 {
		t.Fatalf("expected five capabilities, got %#v", hello.GetCapabilities())
	}
	for _, name := range []string{
		workerbase.CapEcho,
		workerbase.CapPythonExecDeclared,
		workerbase.CapTerminalExecDeclared,
		workerbase.CapTerminalLeaseRenewDeclared,
		workerbase.CapTerminalResourceDeclared,
	} {
		if capabilityByName[name] != 4 {
			t.Fatalf("expected %s max_inflight=4, got %d", name, capabilityByName[name])
		}
	}
}

func TestBuildHelloAdvertisesStorageOnlyWhenEnabled(t *testing.T) {
	cfg := testConfig()
	for _, enabled := range []bool{false, true} {
		cfg.PersistentVolumeEnabled = enabled
		hello, err := buildHello(cfg, 0)
		if err != nil {
			t.Fatal(err)
		}
		if hello.GetSupportsManagedVolumes() != enabled {
			t.Fatalf("supports_managed_volumes should be %t", enabled)
		}
	}
}

func TestRunSessionRejectsMissingPersistentVolumeConfigWhenEnabled(t *testing.T) {
	addr := workerbasetest.StartRegistry(t, func(stream workerbasetest.Stream) error {
		_, _, err := workerbasetest.Handshake(stream, &registryv1.ConnectAck{
			SessionId:            "session-1",
			HeartbeatIntervalSec: 1,
		}, false)
		return err
	})

	cfg := testConfig()
	cfg.ConsoleGRPCTarget = addr
	cfg.CallTimeout = 2 * time.Second
	cfg.PersistentVolumeEnabled = true
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := workerbase.RunSession(ctx, cfg.BaseConfig, newSessionHooks(cfg, sessionDeps{})); !errors.Is(err, errPersistentVolumeConfig) {
		t.Fatalf("expected fatal persistent volume configuration error, got %v", err)
	}
}

func TestBuildHelloControlsProxyEndpointLabel(t *testing.T) {
	cfg := testConfig()
	cfg.Labels = map[string]string{
		"region":                      "test",
		proxytoken.ProxyEndpointLabel: "192.0.2.10:9999",
	}

	disabledHello, err := buildHello(cfg, 0)
	if err != nil {
		t.Fatalf("build disabled hello: %v", err)
	}
	if _, exists := disabledHello.GetLabels()[proxytoken.ProxyEndpointLabel]; exists {
		t.Fatalf("user-provided reserved proxy label must be removed when disabled")
	}

	cfg.ProxyEnabled = true
	cfg.ProxyAdvertiseAddr = "10.0.0.5:8091"
	enabledHello, err := buildHello(cfg, 0)
	if err != nil {
		t.Fatalf("build enabled hello: %v", err)
	}
	if got := enabledHello.GetLabels()[proxytoken.ProxyEndpointLabel]; got != cfg.ProxyAdvertiseAddr {
		t.Fatalf("expected automatic proxy endpoint %q, got %q", cfg.ProxyAdvertiseAddr, got)
	}
	if cfg.Labels[proxytoken.ProxyEndpointLabel] != "192.0.2.10:9999" {
		t.Fatalf("buildHello mutated configured labels")
	}
}

func TestValidateProxyConfig(t *testing.T) {
	cfg := testConfig()
	cfg.ProxyEnabled = true
	cfg.ProxyListenAddr = ":8091"
	cfg.ProxyAdvertiseAddr = "10.0.0.5:8091"
	if err := validateProxyConfig(cfg); err != nil {
		t.Fatalf("expected valid proxy config: %v", err)
	}

	for _, invalid := range []struct {
		listen    string
		advertise string
	}{
		{listen: ":8091", advertise: ""},
		{listen: ":8091", advertise: "worker.internal:8091"},
		{listen: ":8091", advertise: "0.0.0.0:8091"},
		{listen: ":8091", advertise: "127.0.0.1:8091"},
		{listen: ":8091", advertise: "[::ffff:127.0.0.1]:8091"},
		{listen: ":8091", advertise: "10.0.0.5:0"},
		{listen: ":0", advertise: "10.0.0.5:8091"},
		{listen: ":8091", advertise: "10.0.0.5:18091"},
		{listen: "worker.internal:8091", advertise: "10.0.0.5:8091"},
		{listen: "127.0.0.1:8091", advertise: "10.0.0.5:8091"},
	} {
		cfg.ProxyListenAddr = invalid.listen
		cfg.ProxyAdvertiseAddr = invalid.advertise
		if err := validateProxyConfig(cfg); err == nil {
			t.Fatalf("expected invalid proxy addresses listen=%q advertise=%q to fail", invalid.listen, invalid.advertise)
		}
	}
}

func TestResolveDockerNetworksPreservesDefaults(t *testing.T) {
	tests := []struct {
		name         string
		configured   string
		proxyEnabled bool
		terminal     string
		python       string
	}{
		{name: "unconfigured proxy disabled"},
		{name: "unconfigured proxy enabled", proxyEnabled: true, terminal: terminalProxyDockerNetwork},
		{name: "configured proxy disabled", configured: "custom-network", terminal: "custom-network", python: "custom-network"},
		{name: "configured proxy enabled", configured: " custom-network ", proxyEnabled: true, terminal: "custom-network", python: "custom-network"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			terminal, python := resolveDockerNetworks(config.Config{
				DockerNetwork:  tc.configured,
				TerminalConfig: workerbase.TerminalConfig{ProxyEnabled: tc.proxyEnabled},
			})
			if terminal != tc.terminal || python != tc.python {
				t.Fatalf("unexpected networks: terminal=%q python=%q", terminal, python)
			}
		})
	}
}

func TestRunSessionReceivesFailedPreconditionFromServer(t *testing.T) {
	var heartbeatCount, helloMax, helloActive atomic.Int32
	addr := workerbasetest.StartRegistry(t, func(stream workerbasetest.Stream) error {
		hello, _, err := workerbasetest.Handshake(stream, &registryv1.ConnectAck{
			SessionId:            "session-1",
			HeartbeatIntervalSec: 1,
		}, true)
		if err != nil {
			return err
		}
		if hello.GetNodeId() != "worker-1" || hello.GetWorkerSecret() != "secret-1" {
			return workerbasetest.ErrUnauthenticated("invalid credential")
		}
		cap := hello.GetTerminalSessionCapacity()
		if cap == nil {
			return workerbasetest.ErrInvalidArgument("missing terminal session capacity")
		}
		helloMax.Store(cap.GetMaxActiveSessions())
		helloActive.Store(cap.GetActiveSessionCount())

		for {
			req, err := stream.Recv()
			if err != nil {
				return err
			}
			hb := req.GetHeartbeat()
			if hb == nil || hb.GetNodeId() == "" || hb.GetSessionId() == "" || hb.GetActiveSessionCount() < 0 {
				return workerbasetest.ErrInvalidArgument("invalid heartbeat")
			}
			if count := heartbeatCount.Add(1); count >= 2 {
				return workerbasetest.ErrFailedPrecondition("session outdated after %d heartbeats", count)
			}
			if err := workerbasetest.SendHeartbeatAck(stream, 1); err != nil {
				return err
			}
		}
	})

	cfg := testConfig()
	cfg.ConsoleGRPCTarget = addr
	cfg.HeartbeatInterval = 20 * time.Millisecond
	cfg.CallTimeout = 2 * time.Second
	cfg.TerminalMaxActiveSessions = 5

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	_, err := workerbase.RunSession(ctx, cfg.BaseConfig, newSessionHooks(cfg, sessionDeps{
		activeSessions: func() int32 { return 3 },
	}))
	if !workerbasetest.IsFailedPrecondition(err) {
		t.Fatalf("expected FailedPrecondition, got %v", err)
	}
	if got := heartbeatCount.Load(); got < 2 {
		t.Fatalf("expected at least two heartbeats before rejection, got %d", got)
	}
	if helloMax.Load() != 5 || helloActive.Load() != 3 {
		t.Fatalf("unexpected hello capacity: max=%d active=%d", helloMax.Load(), helloActive.Load())
	}
}

func TestRunRejectsMissingWorkerIdentity(t *testing.T) {
	cfg := testConfig()
	cfg.WorkerID = ""

	err := Run(context.Background(), cfg)
	if err == nil || err.Error() != "WORKER_ID is required" {
		t.Fatalf("expected missing WORKER_ID error, got %v", err)
	}
}

func TestRunRejectsTerminalCapacityOutsideProtocolRange(t *testing.T) {
	cfg := testConfig()
	cfg.TerminalMaxActiveSessions = int(workerbase.MaxProtocolInt32 + 1)

	err := Run(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), "WORKER_TERMINAL_MAX_ACTIVE_SESSIONS") {
		t.Fatalf("expected terminal capacity validation error, got %v", err)
	}
}

func TestPythonExecDockerCreateArgsIncludesResourceLimitsAndLabels(t *testing.T) {
	code := "print('hello')"
	containerName := "onlyboxes-pythonexec-test"
	got := pythonExecDockerCreateArgs(
		containerName,
		config.DefaultPythonExecDockerImage,
		config.DefaultPythonExecMemoryLimit,
		config.DefaultPythonExecCPULimit,
		config.DefaultPythonExecPidsLimit,
		"",
		code,
	)
	want := []string{
		"create",
		"--name", containerName,
		"--label", pythonExecManagedLabel,
		"--label", pythonExecCapabilityLabel,
		"--label", pythonExecRuntimeLabel,
		"--memory", config.DefaultPythonExecMemoryLimit,
		"--cpus", config.DefaultPythonExecCPULimit,
		"--pids-limit", fmt.Sprint(config.DefaultPythonExecPidsLimit),
		"--entrypoint", "sh",
		config.DefaultPythonExecDockerImage,
		"-c",
		`printf '%s' "$1" > /tmp/script.py && uv run /tmp/script.py`,
		"_",
		code,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected docker args:\nwant=%#v\ngot=%#v", want, got)
	}
}

func TestRunPythonExecInDockerUsesConfiguredImage(t *testing.T) {
	originalRunDockerCommand := runDockerCommand
	originalContainerNameFn := pythonExecContainerNameFn
	t.Cleanup(func() {
		runDockerCommand = originalRunDockerCommand
		pythonExecContainerNameFn = originalContainerNameFn
	})

	pythonExecContainerNameFn = func() string { return "container-custom-image" }

	var gotCalls [][]string
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		gotCalls = append(gotCalls, append([]string(nil), args...))
		return dockerCommandResult{Stderr: "invalid image", ExitCode: 125}
	}

	_, err := runPythonExecInDocker(context.Background(), "python:3.12-alpine", "512m", "0.5", 256, "", "print(1)")
	if err == nil || !strings.Contains(err.Error(), "docker create failed") {
		t.Fatalf("expected docker create failed error, got %v", err)
	}

	wantCalls := [][]string{
		pythonExecDockerCreateArgs("container-custom-image", "python:3.12-alpine", "512m", "0.5", 256, "", "print(1)"),
	}
	if !reflect.DeepEqual(gotCalls, wantCalls) {
		t.Fatalf("unexpected docker call sequence:\nwant=%#v\ngot=%#v", wantCalls, gotCalls)
	}
}

func TestPythonExecDockerCreateArgsWithNetwork(t *testing.T) {
	got := pythonExecDockerCreateArgs(
		"container-network",
		"python:3.12-alpine",
		"512m",
		"0.5",
		256,
		"custom-network",
		"print(1)",
	)
	if network := argValue(got, "--network"); network != "custom-network" {
		t.Fatalf("expected configured network, got %q in %#v", network, got)
	}
}

func TestRunPythonExecInDockerReturnsNonZeroExitAsResult(t *testing.T) {
	originalRunDockerCommand := runDockerCommand
	originalContainerNameFn := pythonExecContainerNameFn
	t.Cleanup(func() {
		runDockerCommand = originalRunDockerCommand
		pythonExecContainerNameFn = originalContainerNameFn
	})

	pythonExecContainerNameFn = func() string { return "container-1" }

	var gotCalls [][]string
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		gotCalls = append(gotCalls, append([]string(nil), args...))
		switch len(gotCalls) {
		case 1:
			return dockerCommandResult{ExitCode: 0}
		case 2:
			return dockerCommandResult{
				Stderr:   "Traceback (most recent call last)\n",
				ExitCode: 1,
			}
		case 3:
			return dockerCommandResult{Stdout: "exited|1", ExitCode: 0}
		case 4:
			return dockerCommandResult{ExitCode: 0}
		default:
			t.Fatalf("unexpected extra docker call: %#v", args)
			return dockerCommandResult{}
		}
	}

	result, err := runPythonExecInDocker(
		context.Background(),
		config.DefaultPythonExecDockerImage,
		config.DefaultPythonExecMemoryLimit,
		config.DefaultPythonExecCPULimit,
		config.DefaultPythonExecPidsLimit,
		"",
		"raise Exception('boom')",
	)
	if err != nil {
		t.Fatalf("expected non-zero exit to be returned as result, got error: %v", err)
	}
	if result.ExitCode != 1 || !strings.Contains(result.Stderr, "Traceback") {
		t.Fatalf("unexpected result: %#v", result)
	}

	wantCalls := [][]string{
		pythonExecDockerCreateArgs("container-1", "", "", "", 0, "", "raise Exception('boom')"),
		pythonExecDockerStartArgs("container-1"),
		pythonExecDockerInspectArgs("container-1"),
		pythonExecDockerRemoveArgs("container-1"),
	}
	if !reflect.DeepEqual(gotCalls, wantCalls) {
		t.Fatalf("unexpected docker call sequence:\nwant=%#v\ngot=%#v", wantCalls, gotCalls)
	}
}

func TestRunPythonExecInDockerTimeoutTriggersForceRemove(t *testing.T) {
	originalRunDockerCommand := runDockerCommand
	originalContainerNameFn := pythonExecContainerNameFn
	t.Cleanup(func() {
		runDockerCommand = originalRunDockerCommand
		pythonExecContainerNameFn = originalContainerNameFn
	})

	pythonExecContainerNameFn = func() string { return "container-timeout" }

	var gotCalls [][]string
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		gotCalls = append(gotCalls, append([]string(nil), args...))
		switch len(gotCalls) {
		case 1:
			return dockerCommandResult{ExitCode: 0}
		case 2:
			return dockerCommandResult{Err: context.DeadlineExceeded}
		case 3:
			return dockerCommandResult{ExitCode: 0}
		default:
			t.Fatalf("unexpected extra docker call: %#v", args)
			return dockerCommandResult{}
		}
	}

	_, err := runPythonExecInDocker(context.Background(), "", "", "", 0, "", "import time;time.sleep(10)")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}

	wantCalls := [][]string{
		pythonExecDockerCreateArgs("container-timeout", "", "", "", 0, "", "import time;time.sleep(10)"),
		pythonExecDockerStartArgs("container-timeout"),
		pythonExecDockerRemoveArgs("container-timeout"),
	}
	if !reflect.DeepEqual(gotCalls, wantCalls) {
		t.Fatalf("unexpected docker call sequence:\nwant=%#v\ngot=%#v", wantCalls, gotCalls)
	}
}

func TestRunPythonExecInDockerCreateFailureReturnsErrorWithoutCleanup(t *testing.T) {
	originalRunDockerCommand := runDockerCommand
	originalContainerNameFn := pythonExecContainerNameFn
	t.Cleanup(func() {
		runDockerCommand = originalRunDockerCommand
		pythonExecContainerNameFn = originalContainerNameFn
	})

	pythonExecContainerNameFn = func() string { return "container-create-fail" }

	var gotCalls [][]string
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		gotCalls = append(gotCalls, append([]string(nil), args...))
		return dockerCommandResult{Stderr: "daemon error", ExitCode: 125}
	}

	_, err := runPythonExecInDocker(context.Background(), "", "", "", 0, "", "print(1)")
	if err == nil || !strings.Contains(err.Error(), "docker create failed") {
		t.Fatalf("expected docker create failed error, got %v", err)
	}

	wantCalls := [][]string{
		pythonExecDockerCreateArgs("container-create-fail", "", "", "", 0, "", "print(1)"),
	}
	if !reflect.DeepEqual(gotCalls, wantCalls) {
		t.Fatalf("unexpected docker call sequence:\nwant=%#v\ngot=%#v", wantCalls, gotCalls)
	}
}

func TestRunPythonExecInDockerStartFailureReturnsExecutionError(t *testing.T) {
	originalRunDockerCommand := runDockerCommand
	originalContainerNameFn := pythonExecContainerNameFn
	t.Cleanup(func() {
		runDockerCommand = originalRunDockerCommand
		pythonExecContainerNameFn = originalContainerNameFn
	})

	pythonExecContainerNameFn = func() string { return "container-start-fail" }

	var gotCalls [][]string
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		gotCalls = append(gotCalls, append([]string(nil), args...))
		switch len(gotCalls) {
		case 1:
			return dockerCommandResult{ExitCode: 0}
		case 2:
			return dockerCommandResult{Stderr: "OCI runtime create failed", ExitCode: 1}
		case 3:
			return dockerCommandResult{Stdout: "created|0", ExitCode: 0}
		case 4:
			return dockerCommandResult{ExitCode: 0}
		default:
			t.Fatalf("unexpected extra docker call: %#v", args)
			return dockerCommandResult{}
		}
	}

	_, err := runPythonExecInDocker(context.Background(), "", "", "", 0, "", "print(1)")
	if err == nil || !strings.Contains(err.Error(), "docker start failed") {
		t.Fatalf("expected docker start failed error, got %v", err)
	}

	wantCalls := [][]string{
		pythonExecDockerCreateArgs("container-start-fail", "", "", "", 0, "", "print(1)"),
		pythonExecDockerStartArgs("container-start-fail"),
		pythonExecDockerInspectArgs("container-start-fail"),
		pythonExecDockerRemoveArgs("container-start-fail"),
	}
	if !reflect.DeepEqual(gotCalls, wantCalls) {
		t.Fatalf("unexpected docker call sequence:\nwant=%#v\ngot=%#v", wantCalls, gotCalls)
	}
}

func TestRunPythonExecInDockerCleanupFailureDoesNotOverrideDeadline(t *testing.T) {
	originalRunDockerCommand := runDockerCommand
	originalContainerNameFn := pythonExecContainerNameFn
	t.Cleanup(func() {
		runDockerCommand = originalRunDockerCommand
		pythonExecContainerNameFn = originalContainerNameFn
	})

	pythonExecContainerNameFn = func() string { return "container-cleanup-fail" }

	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		switch {
		case reflect.DeepEqual(args, pythonExecDockerCreateArgs("container-cleanup-fail", "", "", "", 0, "", "import time;time.sleep(10)")):
			return dockerCommandResult{ExitCode: 0}
		case reflect.DeepEqual(args, pythonExecDockerStartArgs("container-cleanup-fail")):
			return dockerCommandResult{Err: context.DeadlineExceeded}
		case reflect.DeepEqual(args, pythonExecDockerRemoveArgs("container-cleanup-fail")):
			return dockerCommandResult{Stderr: "permission denied", ExitCode: 1}
		default:
			t.Fatalf("unexpected docker call: %#v", args)
			return dockerCommandResult{}
		}
	}

	_, err := runPythonExecInDocker(context.Background(), "", "", "", 0, "", "import time;time.sleep(10)")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}
}

func TestRunSessionRespondsToCommandDispatches(t *testing.T) {
	tests := []struct {
		name     string
		dispatch *registryv1.CommandDispatch
		deps     sessionDeps
		verify   func([]byte) error
	}{
		{
			name: "echo",
			dispatch: &registryv1.CommandDispatch{
				CommandId:   "cmd-echo-1",
				Capability:  workerbase.CapEcho,
				PayloadJson: []byte(`{"message":"echo-from-console"}`),
			},
			verify: func(payload []byte) error {
				var out struct {
					Message string `json:"message"`
				}
				if json.Unmarshal(payload, &out) != nil || out.Message != "echo-from-console" {
					return workerbasetest.ErrInvalidArgument("unexpected echo payload")
				}
				return nil
			},
		},
		{
			name: "pythonExec",
			dispatch: &registryv1.CommandDispatch{
				CommandId:   "cmd-python-1",
				Capability:  workerbase.CapPythonExecDeclared,
				PayloadJson: []byte(`{"code":"print(\"123\")\nprint(\"234\")"}`),
			},
			deps: sessionDeps{
				handlers: workerbase.TerminalHandlers{
					PythonExec: func(_ context.Context, code string) (workerbase.PythonExecResult, error) {
						if code != "print(\"123\")\nprint(\"234\")" {
							t.Errorf("unexpected python code: %s", code)
						}
						return workerbase.PythonExecResult{Output: "123\n234\n", ExitCode: 0}, nil
					},
				},
			},
			verify: func(payload []byte) error {
				var out workerbase.PythonExecResult
				if json.Unmarshal(payload, &out) != nil || out.Output != "123\n234\n" || out.ExitCode != 0 {
					return workerbasetest.ErrInvalidArgument("unexpected python payload")
				}
				return nil
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var resultCount atomic.Int32
			addr := workerbasetest.StartRegistry(t, func(stream workerbasetest.Stream) error {
				if _, _, err := workerbasetest.Handshake(stream, &registryv1.ConnectAck{
					SessionId:            "session-1",
					HeartbeatIntervalSec: 1,
				}, true); err != nil {
					return err
				}
				dispatched := false
				for {
					req, err := stream.Recv()
					if err != nil {
						return err
					}
					if res := req.GetCommandResult(); res != nil {
						if err := tc.verify(res.GetPayloadJson()); err != nil {
							return err
						}
						resultCount.Add(1)
						return workerbasetest.ErrFailedPrecondition("command roundtrip complete")
					}
					if req.GetHeartbeat() != nil {
						if !dispatched {
							dispatched = true
							if err := workerbasetest.SendDispatch(stream, tc.dispatch); err != nil {
								return err
							}
						}
						if err := workerbasetest.SendHeartbeatAck(stream, 1); err != nil {
							return err
						}
					}
				}
			})

			cfg := testConfig()
			cfg.ConsoleGRPCTarget = addr
			cfg.HeartbeatInterval = 20 * time.Millisecond
			cfg.CallTimeout = 2 * time.Second

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()

			_, err := workerbase.RunSession(ctx, cfg.BaseConfig, newSessionHooks(cfg, tc.deps))
			if !workerbasetest.IsFailedPrecondition(err) {
				t.Fatalf("expected FailedPrecondition, got %v", err)
			}
			if resultCount.Load() != 1 {
				t.Fatalf("expected 1 command result, got %d", resultCount.Load())
			}
		})
	}
}

func testConfig() config.Config {
	return config.Config{
		BaseConfig: workerbase.BaseConfig{
			ConsoleGRPCTarget: "127.0.0.1:65535",
			WorkerID:          "worker-1",
			WorkerSecret:      "secret-1",
			HeartbeatInterval: 100 * time.Millisecond,
			HeartbeatJitter:   0,
			CallTimeout:       50 * time.Millisecond,
			NodeName:          "node-test",
			ExecutorKind:      "docker",
		},
		TerminalConfig: workerbase.TerminalConfig{
			EchoMaxInflight:             4,
			PythonExecMaxInflight:       4,
			TerminalExecMaxInflight:     4,
			TerminalResourceMaxInflight: 4,
		},
	}
}
