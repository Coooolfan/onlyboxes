package config

import (
	"strings"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/volumeproto"
	"github.com/onlyboxes/onlyboxes/pkg/configsource"
	"google.golang.org/protobuf/proto"
)

func loadVolumeConfig(src configsource.Source) *registryv1.PersistentVolumeConfig {
	get := func(name string) string { return strings.TrimSpace(src.Get("CONSOLE_VOLUME_" + name)) }
	cfg := &registryv1.PersistentVolumeConfig{
		Endpoint:        get("ENDPOINT"),
		Bucket:          get("BUCKET_NAME"),
		AccessKeyId:     get("AK"),
		SecretAccessKey: get("SK"),
		Size:            get("SIZE"),
		Region:          get("REGION"),
		Prefix:          get("PREFIX"),
	}
	if proto.Equal(cfg, &registryv1.PersistentVolumeConfig{}) {
		return nil
	}
	return cfg
}

// PersistentVolumeConfig returns nil when deployment-level volume storage is disabled.
func (c Config) PersistentVolumeConfig() (*registryv1.PersistentVolumeConfig, error) {
	if c.volume == nil {
		return nil, nil
	}
	return volumeproto.NormalizeConfig(c.volume)
}
