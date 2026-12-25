package runner

import (
	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/proxytoken"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-bridge-e2b/internal/buildinfo"
	"github.com/onlyboxes/onlyboxes/worker/worker-bridge-e2b/internal/config"
)

func buildHello(cfg config.Config) (*registryv1.ConnectHello, error) {
	capabilities := workerbase.StandardTerminalCapabilities(cfg.TerminalConfig)
	var extraLabels map[string]string
	if cfg.ProxyEnabled {
		extraLabels = map[string]string{proxytoken.ProxyDirectLabel: proxytoken.ProxyDirectE2B}
		capabilities = append(capabilities, &registryv1.CapabilityDeclaration{
			Name:        terminalProxyCapabilityDeclared,
			MaxInflight: workerbase.ClampProtocolInt32(cfg.TerminalResourceMaxInflight, 0),
		})
	}
	maxActive := cfg.TerminalMaxActiveSessions
	return workerbase.BuildHello(cfg.BaseConfig, workerbase.HelloOptions{
		DefaultNodeNamePrefix: "worker-bridge-e2b",
		Version:               buildinfo.Version,
		StripLabels:           []string{proxytoken.ProxyDirectLabel, proxytoken.ProxyEndpointLabel},
		ExtraLabels:           extraLabels,
		Capabilities:          capabilities,
		MaxActiveSessions:     &maxActive,
		ActiveSessionCount:    activeSessionCountFn(),
	})
}
