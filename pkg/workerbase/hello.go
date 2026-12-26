package workerbase

import (
	"fmt"
	"slices"
	"strings"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
)

// Version is injected at build time via:
// go build -ldflags "-X github.com/onlyboxes/onlyboxes/pkg/workerbase.Version=<version>"
var Version = "dev"

type HelloOptions struct {
	DefaultNodeNamePrefix  string
	Version                string
	StripLabels            []string
	ExtraLabels            map[string]string
	Capabilities           []*registryv1.CapabilityDeclaration
	MaxActiveSessions      *int
	ActiveSessionCount     int32
	SupportsManagedVolumes bool
}

func BuildHello(base BaseConfig, opts HelloOptions) (*registryv1.ConnectHello, error) {
	var capacity *registryv1.TerminalSessionCapacity
	if opts.MaxActiveSessions != nil {
		if err := ValidateTerminalMaxActiveSessions(*opts.MaxActiveSessions); err != nil {
			return nil, err
		}
		if opts.ActiveSessionCount < 0 {
			return nil, fmt.Errorf("terminal active session count must be non-negative")
		}
		capacity = &registryv1.TerminalSessionCapacity{
			MaxActiveSessions:  int32(*opts.MaxActiveSessions),
			ActiveSessionCount: opts.ActiveSessionCount,
		}
	}

	nodeName := strings.TrimSpace(base.NodeName)
	if nodeName == "" {
		suffix := base.WorkerID
		if len(suffix) > 8 {
			suffix = suffix[:8]
		}
		nodeName = fmt.Sprintf("%s-%s", opts.DefaultNodeNamePrefix, suffix)
	}

	labels := make(map[string]string, len(base.Labels)+len(opts.ExtraLabels))
	for key, value := range base.Labels {
		if slices.Contains(opts.StripLabels, strings.TrimSpace(key)) {
			continue
		}
		labels[key] = value
	}
	for key, value := range opts.ExtraLabels {
		labels[key] = value
	}

	version := strings.TrimSpace(opts.Version)
	if version == "" {
		version = Version
	}

	return &registryv1.ConnectHello{
		NodeId:                  base.WorkerID,
		NodeName:                nodeName,
		ExecutorKind:            base.ExecutorKind,
		Labels:                  labels,
		Version:                 version,
		WorkerSecret:            base.WorkerSecret,
		TerminalSessionCapacity: capacity,
		Capabilities:            opts.Capabilities,
		SupportsManagedVolumes:  opts.SupportsManagedVolumes,
	}, nil
}

func ClampProtocolInt32(value, minValue int) int32 {
	if value < minValue {
		value = minValue
	}
	if int64(value) > MaxProtocolInt32 {
		return int32(MaxProtocolInt32)
	}
	return int32(value)
}

func StandardTerminalCapabilities(cfg TerminalConfig) []*registryv1.CapabilityDeclaration {
	return []*registryv1.CapabilityDeclaration{
		{Name: CapEcho, MaxInflight: ClampProtocolInt32(cfg.EchoMaxInflight, 0)},
		{Name: CapPythonExecDeclared, MaxInflight: ClampProtocolInt32(cfg.PythonExecMaxInflight, 0)},
		{Name: CapTerminalExecDeclared, MaxInflight: ClampProtocolInt32(cfg.TerminalExecMaxInflight, 0)},
		{Name: CapTerminalLeaseRenewDeclared, MaxInflight: ClampProtocolInt32(cfg.TerminalExecMaxInflight, 0)},
		{Name: CapTerminalResourceDeclared, MaxInflight: ClampProtocolInt32(cfg.TerminalResourceMaxInflight, 0)},
	}
}
