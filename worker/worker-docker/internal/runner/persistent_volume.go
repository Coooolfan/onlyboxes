package runner

import (
	"context"
	"os"
	"time"

	"github.com/onlyboxes/onlyboxes/api/volumeproto"
	"github.com/onlyboxes/onlyboxes/pkg/volume"
	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/logging"
)

const volumeKeyLabel = "onlyboxes.volume_key"
const volumeLeaseLabel = "onlyboxes.volume_lease"

func (m *terminalSessionManager) setVolumeConfigDir(dir string) {
	if m == nil {
		return
	}
	m.volumeConfigDir.Store(&dir)
}

func (m *terminalSessionManager) getVolumeConfigDir() string {
	if m == nil {
		return ""
	}
	if dir := m.volumeConfigDir.Load(); dir != nil {
		return *dir
	}
	return ""
}

func (m *terminalSessionManager) ManageVolume(ctx context.Context, req volumeproto.LifecycleRequest) (volumeproto.LifecycleResult, error) {
	return volume.Manage(ctx, m.getVolumeConfigDir(), req)
}

var releaseVolume = volume.Release

func releaseUnusedVolume(id string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	start := time.Now()
	if err := releaseVolume(ctx, id); err != nil {
		logging.Warnf("volume release pending: lease=%s err=%v", id, err)
		return false
	}
	logging.Infof("persistent volume released: lease=%s duration=%s", id, time.Since(start))
	return true
}

func (m *terminalSessionManager) acquireVolume(ctx context.Context, session *terminalSession) (string, error) {
	start := time.Now()
	lease, err := volume.Attach(ctx, session.volumeKey, session.volumeConfigDir, m.workerID, session.containerName)
	session.volumeLease = lease.ID
	if err != nil {
		return "", err
	}
	logging.Infof("persistent volume mounted: key=%s duration=%s", session.volumeKey, time.Since(start))
	return lease.Mount(), nil
}

// Sweep durable leases as well as retirements whose release reply may have been lost.
func (m *terminalSessionManager) releaseUnusedVolumes() {
	var leases []volume.Lease
	if m.workerID != "" && volume.Supported() {
		var err error
		leases, err = volume.Owned(m.workerID)
		if err != nil && !(os.IsPermission(err) && m.getVolumeConfigDir() == "") {
			logging.Warnf("volume lease discovery failed: %v", err)
		}
	}
	m.cleanupUnusedVolumeLeases(leases)
}

func (m *terminalSessionManager) cleanupUnusedVolumeLeases(leases []volume.Lease) {
	m.mu.Lock()
	managed := make(map[string]bool, len(m.sessions)+len(m.retiringVolumes))
	for _, s := range m.sessions {
		managed[s.containerName] = true
	}
	retired := make([]*terminalSession, 0, len(m.retiringVolumes))
	for _, s := range m.retiringVolumes {
		managed[s.containerName] = true
		retired = append(retired, s)
	}
	m.mu.Unlock()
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
