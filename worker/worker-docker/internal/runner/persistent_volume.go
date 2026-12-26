package runner

import (
	"context"
	"os"
	"sync/atomic"
	"time"

	"github.com/onlyboxes/onlyboxes/pkg/volume"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

const (
	volumeKeyLabel   = "onlyboxes.volume_key"
	volumeLeaseLabel = "onlyboxes.volume_lease"
)

var activeVolumeConfig atomic.Pointer[volume.Config]

func setVolumeConfig(cfg volume.Config) { activeVolumeConfig.Store(&cfg) }

func clearVolumeConfig() { activeVolumeConfig.Store(nil) }

func getVolumeConfig() volume.Config {
	if cfg := activeVolumeConfig.Load(); cfg != nil {
		return *cfg
	}
	return volume.Config{}
}

var releaseVolume = volume.Release

func releaseUnusedVolume(id string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	start := time.Now()
	if err := releaseVolume(ctx, id); err != nil {
		workerbase.Warnf("volume release pending: lease=%s err=%v", id, err)
		return false
	}
	workerbase.Infof("persistent volume released: lease=%s duration=%s", id, time.Since(start))
	return true
}

func (m *terminalSessionManager) acquireVolume(ctx context.Context, session *terminalSession) (string, error) {
	start := time.Now()
	lease, err := volume.Attach(ctx, session.volumeKey, getVolumeConfig().Dir, m.workerID, session.containerName)
	session.volumeLease = lease.ID
	if err != nil {
		return "", err
	}
	workerbase.Infof("persistent volume mounted: key=%s duration=%s", session.volumeKey, time.Since(start))
	return lease.Mount, nil
}

// Sweep durable leases as well as retirements whose release reply may have been lost.
func (m *terminalSessionManager) releaseUnusedVolumes() {
	var leases []volume.Lease
	if m.workerID != "" {
		var err error
		leases, err = volume.Owned(m.workerID)
		if err != nil && !(os.IsPermission(err) && getVolumeConfig().Dir == "") {
			workerbase.Warnf("volume lease discovery failed: %v", err)
		}
	}
	m.cleanupUnusedVolumeLeases(leases)
}

func (m *terminalSessionManager) cleanupUnusedVolumeLeases(leases []volume.Lease) {
	m.pool.Lock()
	managed := make(map[string]bool, m.pool.LenLocked()+len(m.retiringVolumes))
	m.pool.ForEachLocked(func(_ string, s *terminalSession) {
		managed[s.containerName] = true
	})
	retired := make([]*terminalSession, 0, len(m.retiringVolumes))
	for _, s := range m.retiringVolumes {
		managed[s.containerName] = true
		retired = append(retired, s)
	}
	m.pool.Unlock()
	for _, s := range retired {
		m.cleanupSession(s)
	}
	for _, lease := range leases {
		if managed[lease.Session] {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), terminalExecInspectTimeout)
		result := runDockerCommand(ctx, "container", "inspect", lease.Session)
		cancel()
		if result.Err == nil && result.ExitCode != 0 && isNoSuchContainerMessage(result.Stderr) {
			releaseUnusedVolume(lease.ID)
		}
	}
}
