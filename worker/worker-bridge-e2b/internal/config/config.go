package config

import (
	"strings"
	"time"

	"github.com/onlyboxes/onlyboxes/pkg/configsource"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

const (
	defaultExecutorKind            = "e2b"
	defaultE2BAPIURL               = "https://api.e2b.app"
	defaultE2BDomain               = "e2b.app"
	defaultE2BRequestTimeout       = 60
	defaultE2BPythonTimeout        = 300
	defaultTerminalLeaseTTL        = 300
	defaultTerminalExportMode      = "sandbox"
	defaultTerminalSessionInflight = 128
	defaultEchoMaxInflight         = 128
	defaultPythonExecMaxInflight   = 32
	defaultTerminalExecMaxInflight = 64
	defaultResourceMaxInflight     = 128
)

type Config struct {
	workerbase.BaseConfig
	workerbase.TerminalConfig
	E2BAPIKey           string
	E2BAPIURL           string
	E2BDomain           string
	E2BSandboxURL       string
	E2BPythonTemplate   string
	E2BTerminalTemplate string
	E2BRequestTimeout   time.Duration
	E2BPythonTimeoutSec int
	TerminalExportMode  string
}

func Load() Config {
	src := workerbase.LoadWorkerSource()
	e2bAPIURL := strings.TrimRight(strings.TrimSpace(src.GetWithEnvAliases("WORKER_E2B_API_URL", "E2B_API_URL")), "/")
	if e2bAPIURL == "" {
		e2bAPIURL = defaultE2BAPIURL
	}
	e2bDomain := strings.TrimSpace(src.GetWithEnvAliases("WORKER_E2B_DOMAIN", "E2B_DOMAIN"))
	if e2bDomain == "" {
		e2bDomain = defaultE2BDomain
	}

	return Config{
		BaseConfig: workerbase.LoadBase(src, defaultExecutorKind),
		TerminalConfig: workerbase.LoadTerminal(src, workerbase.TerminalDefaults{
			LeaseDefaultSec:             defaultTerminalLeaseTTL,
			SessionMaxInflight:          defaultTerminalSessionInflight,
			EchoMaxInflight:             defaultEchoMaxInflight,
			PythonExecMaxInflight:       defaultPythonExecMaxInflight,
			TerminalExecMaxInflight:     defaultTerminalExecMaxInflight,
			TerminalResourceMaxInflight: defaultResourceMaxInflight,
		}),
		E2BAPIKey:           strings.TrimSpace(src.GetWithEnvAliases("WORKER_E2B_API_KEY", "E2B_API_KEY")),
		E2BAPIURL:           e2bAPIURL,
		E2BDomain:           e2bDomain,
		E2BSandboxURL:       strings.TrimRight(strings.TrimSpace(src.GetWithEnvAliases("WORKER_E2B_SANDBOX_URL", "E2B_SANDBOX_URL")), "/"),
		E2BPythonTemplate:   strings.TrimSpace(src.GetWithEnvAliases("WORKER_E2B_PYTHON_TEMPLATE", "E2B_PYTHON_EXEC_TEMPLATE")),
		E2BTerminalTemplate: strings.TrimSpace(src.GetWithEnvAliases("WORKER_E2B_TERMINAL_TEMPLATE", "E2B_TERMINAL_EXEC_TEMPLATE")),
		E2BRequestTimeout:   time.Duration(src.PositiveInt("WORKER_E2B_REQUEST_TIMEOUT_SEC", defaultE2BRequestTimeout)) * time.Second,
		E2BPythonTimeoutSec: configsource.PositiveIntValue(src.GetWithEnvAliases("WORKER_E2B_PYTHON_TIMEOUT_SEC", "E2B_SANDBOX_TIMEOUT_SEC"), defaultE2BPythonTimeout),
		TerminalExportMode:  src.OneOf("WORKER_TERMINAL_EXPORT_MODE", defaultTerminalExportMode, "worker", "sandbox"),
	}
}
