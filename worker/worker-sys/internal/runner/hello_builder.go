package runner

import (
	"runtime"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-sys/internal/buildinfo"
	"github.com/onlyboxes/onlyboxes/worker/worker-sys/internal/config"
)

const (
	goosLabel = "goos"
	archLabel = "arch"
)

func buildHello(cfg config.Config) (*registryv1.ConnectHello, error) {
	return workerbase.BuildHello(cfg.BaseConfig, workerbase.HelloOptions{
		DefaultNodeNamePrefix: "worker-sys",
		Version:               buildinfo.Version,
		ExtraLabels: map[string]string{
			goosLabel: runtime.GOOS,
			archLabel: runtime.GOARCH,
		},
		Capabilities: []*registryv1.CapabilityDeclaration{
			{Name: computerUseCapabilityDeclared, MaxInflight: workerbase.ClampProtocolInt32(cfg.ComputerUseMaxInflight, 1)},
			{Name: readImageCapabilityDeclared, MaxInflight: workerbase.ClampProtocolInt32(cfg.ReadImageMaxInflight, 1)},
		},
	})
}
