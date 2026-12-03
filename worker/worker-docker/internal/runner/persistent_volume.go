package runner

import (
	"context"
	"os"
	"time"

	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/logging"
	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/volume"
)

const volumeKeyLabel = "onlyboxes.volume_key"
const volumeLeaseLabel = "onlyboxes.volume_lease"

func (m *terminalSessionManager) setVolumeConfigDir(dir string) {
	m.volumeConfigDir.Store(&dir)
}

func (m *terminalSessionManager) getVolumeConfigDir() string {
	if dir := m.volumeConfigDir.Load(); dir != nil {
		return *dir
	}
	return ""
}

var releaseVolume = func(ctx context.Context, id string) error {
	start := time.Now()
	if err := volume.Release(ctx, id); err != nil {
		return err
	}
	logging.Infof("persistent volume released: lease=%s duration=%s", id, time.Since(start))
	return nil
}

func (m *terminalSessionManager) acquireVolume(ctx context.Context, session *terminalSession) (string, error) {
	start := time.Now()
	lease, err := volume.Attach(ctx, session.volumeKey, m.getVolumeConfigDir(), m.workerID, session.containerName)
	session.volumeLease = lease.ID
	if err != nil {
		return "", err
	}
	logging.Infof("persistent volume mounted: key=%s duration=%s", session.volumeKey, time.Since(start))
	return lease.Mount(), nil
}
func (m *terminalSessionManager) markVolumeReleasePending(session *terminalSession) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session.retryRelease = true
}

// Recovery runs before the reconnected Worker becomes available for dispatch.
// A volume supervisor can outlive both the Worker process and its sandbox container.
func (m *terminalSessionManager) releaseOrphanVolumeLeases(ctx context.Context, expected map[string]struct{}) {
	worker := m.workerID
	if worker == "" || !volume.Supported() {
		return
	}
	leases, err := volume.Owned(worker)
	if err != nil {
		if os.IsPermission(err) && m.getVolumeConfigDir() == "" {
			return
		}
		logging.Warnf("volume lease discovery failed: %v", err)
		return
	}
	for _, lease := range leases {
		id, name := lease.ID, lease.Session
		if _, ok := expected[name]; ok {
			continue
		}
		// A failed Docker removal is not evidence that the old writer has stopped.
		r := runDockerCommand(ctx, "container", "inspect", name)
		if r.Err != nil || r.ExitCode == 0 || !isNoSuchContainerMessage(r.Stderr) {
			continue
		}
		m.mu.Lock()
		tracked := false
		for _, session := range m.retiringVolumes {
			if session.containerName == name {
				tracked = true
				break
			}
		}
		if _, known := m.orphanLeases[id]; !tracked && !known {
			m.orphanLeases[id] = struct{}{}
		}
		m.mu.Unlock()
	}
}

// The janitor serializes release retries after reconnect, including failures
// inherited from a previous Worker process.
func (m *terminalSessionManager) retryOrphanVolumeLeases() {
	m.mu.Lock()
	var helpers []string
	for id := range m.orphanLeases {
		helpers = append(helpers, id)
	}
	m.mu.Unlock()
	for _, id := range helpers {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		err := releaseVolume(ctx, id)
		cancel()
		if err != nil {
			logging.Warnf("orphan volume release pending: lease=%s err=%v", id, err)
			continue
		}
		m.mu.Lock()
		delete(m.orphanLeases, id)
		m.mu.Unlock()
	}
}
