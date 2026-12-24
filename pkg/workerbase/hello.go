package workerbase

import (
	"fmt"
	"slices"
	"strings"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
)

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

	return &registryv1.ConnectHello{
		NodeId:                  base.WorkerID,
		NodeName:                nodeName,
		ExecutorKind:            base.ExecutorKind,
		Labels:                  labels,
		Version:                 opts.Version,
		WorkerSecret:            base.WorkerSecret,
		TerminalSessionCapacity: capacity,
		Capabilities:            opts.Capabilities,
		SupportsManagedVolumes:  opts.SupportsManagedVolumes,
	}, nil
}

func StandardTerminalCapabilities(cfg TerminalConfig) []*registryv1.CapabilityDeclaration {
	return []*registryv1.CapabilityDeclaration{
		{Name: CapEcho, MaxInflight: int32(cfg.EchoMaxInflight)},
		{Name: CapPythonExecDeclared, MaxInflight: int32(cfg.PythonExecMaxInflight)},
		{Name: CapTerminalExecDeclared, MaxInflight: int32(cfg.TerminalExecMaxInflight)},
		{Name: CapTerminalLeaseRenewDeclared, MaxInflight: int32(cfg.TerminalExecMaxInflight)},
		{Name: CapTerminalResourceDeclared, MaxInflight: int32(cfg.TerminalResourceMaxInflight)},
	}
}
