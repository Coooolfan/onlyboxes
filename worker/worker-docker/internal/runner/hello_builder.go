package runner

import (
	"strings"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/proxytoken"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/buildinfo"
	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/config"
)

func buildHello(cfg config.Config) (*registryv1.ConnectHello, error) {
	var extraLabels map[string]string
	if cfg.ProxyEnabled {
		extraLabels = map[string]string{proxytoken.ProxyEndpointLabel: strings.TrimSpace(cfg.ProxyAdvertiseAddr)}
	}
	maxActive := cfg.TerminalMaxActiveSessions
	return workerbase.BuildHello(cfg.BaseConfig, workerbase.HelloOptions{
		DefaultNodeNamePrefix:  "worker-docker",
		Version:                buildinfo.Version,
		StripLabels:            []string{proxytoken.ProxyEndpointLabel},
		ExtraLabels:            extraLabels,
		Capabilities:           workerbase.StandardTerminalCapabilities(cfg.TerminalConfig),
		MaxActiveSessions:      &maxActive,
		ActiveSessionCount:     activeSessionCountFn(),
		SupportsManagedVolumes: cfg.PersistentVolumeEnabled,
	})
}
