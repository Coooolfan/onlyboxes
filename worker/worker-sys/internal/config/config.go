package config

import (
	"github.com/onlyboxes/onlyboxes/pkg/configsource"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

const (
	defaultExecutorKind              = "sys"
	defaultComputerUseOutputMaxByte  = 1024 * 1024
	computerUseWhitelistModePrefix   = "prefix"
	computerUseWhitelistModeExact    = "exact"
	computerUseWhitelistModeAllowAll = "allow_all"
	// worker-sys executes on the host without a container sandbox, so command
	// concurrency stays at one unless the operator opts in.
	defaultMaxInflight = 1
)

type Config struct {
	workerbase.BaseConfig
	ComputerUseOutputLimitByte int
	ComputerUseWhitelistMode   string
	ComputerUseWhitelist       []string
	ReadImageAllowedPaths      []string
	ComputerUseMaxInflight     int
	ReadImageMaxInflight       int
}

func Load() Config {
	src := workerbase.LoadWorkerSource()
	return Config{
		BaseConfig:                 workerbase.LoadBase(src, defaultExecutorKind),
		ComputerUseOutputLimitByte: src.PositiveInt("WORKER_COMPUTER_USE_OUTPUT_LIMIT_BYTES", defaultComputerUseOutputMaxByte),
		ComputerUseWhitelistMode:   src.OneOf("WORKER_COMPUTER_USE_COMMAND_WHITELIST_MODE", computerUseWhitelistModeExact, computerUseWhitelistModePrefix, computerUseWhitelistModeExact, computerUseWhitelistModeAllowAll),
		ComputerUseWhitelist:       configsource.ParseUniqueJSONStringList(src.Get("WORKER_COMPUTER_USE_COMMAND_WHITELIST")),
		ReadImageAllowedPaths:      configsource.ParseUniqueJSONStringList(src.Get("WORKER_READ_IMAGE_ALLOWED_PATHS")),
		ComputerUseMaxInflight:     src.BoundedInt("WORKER_COMPUTER_USE_MAX_INFLIGHT", defaultMaxInflight, 1, int(workerbase.MaxProtocolInt32)),
		ReadImageMaxInflight:       src.BoundedInt("WORKER_READ_IMAGE_MAX_INFLIGHT", defaultMaxInflight, 1, int(workerbase.MaxProtocolInt32)),
	}
}
