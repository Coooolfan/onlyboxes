package config

import (
	"strings"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/volumeproto"
)

type volumeConfig struct {
	endpoint, bucket, ak, sk, size, region, prefix string
}

func loadVolumeConfig(src source) volumeConfig {
	get := func(name string) string { return strings.TrimSpace(src.get("CONSOLE_VOLUME_" + name)) }
	return volumeConfig{
		endpoint: get("ENDPOINT"), bucket: get("BUCKET_NAME"), ak: get("AK"),
		sk: get("SK"), size: get("SIZE"), region: get("REGION"), prefix: get("PREFIX"),
	}
}

// PersistentVolumeConfig returns nil when deployment-level volume storage is disabled.
func (c Config) PersistentVolumeConfig() (*registryv1.PersistentVolumeConfig, error) {
	v := c.volume
	if v == (volumeConfig{}) {
		return nil, nil
	}
	return volumeproto.NormalizeConfig(&registryv1.PersistentVolumeConfig{
		Endpoint:        v.endpoint,
		Bucket:          v.bucket,
		AccessKeyId:     v.ak,
		SecretAccessKey: v.sk,
		Size:            v.size,
		Region:          v.region,
		Prefix:          v.prefix,
	})
}
