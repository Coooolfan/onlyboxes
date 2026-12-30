package runner

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/volume"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

const (
	terminalRecoveryDockerMaxAttempts = 3
	terminalRecoveryDockerRetryDelay  = 100 * time.Millisecond
)

func (m *terminalSessionManager) Recover(
	ctx context.Context,
	candidates []*registryv1.TerminalSessionRecoveryCandidate,
) []*registryv1.TerminalSessionRecoveryResult {
	m.recoveryMu.Lock()
	defer m.recoveryMu.Unlock()
	return workerbase.RunTerminalRecovery(ctx, candidates, workerbase.TerminalRecoveryHooks{
		ExecutorKind: "docker",
		RecoverOne: func(ctx context.Context, sessionID string, leaseExpiresAt time.Time) (registryv1.TerminalSessionRecoveryResult_Status, int) {
			return m.recoverOne(ctx, sessionID, terminalSessionResourceName(sessionID), leaseExpiresAt), 0
		},
		OnExpired: func(sessionID string) {
			forceRemoveContainer("terminalExec", terminalSessionResourceName(sessionID), terminalExecCleanupTimeout)
		},
		CleanupOrphans: func(ctx context.Context, recoveredSessionIDs map[string]struct{}) (int, int) {
			if ctx.Err() != nil {
				return 0, 0
			}
			expectedNames := make(map[string]struct{}, len(recoveredSessionIDs))
			for sessionID := range recoveredSessionIDs {
				expectedNames[terminalSessionResourceName(sessionID)] = struct{}{}
			}
			m.pool.EvictOrphans(func(_ string, session *terminalSession) bool {
				_, expected := expectedNames[session.containerName]
				return expected
			})
			return m.cleanupOrphanContainers(ctx, expectedNames)
		},
	})
}

func (m *terminalSessionManager) recoverOne(
	ctx context.Context,
	sessionID string,
	containerName string,
	leaseExpiresAt time.Time,
) registryv1.TerminalSessionRecoveryResult_Status {
	for attempt := 1; attempt <= terminalRecoveryDockerMaxAttempts; attempt++ {
		status, retryable := m.recoverOneAttempt(ctx, sessionID, containerName, leaseExpiresAt)
		if !retryable || attempt == terminalRecoveryDockerMaxAttempts {
			return status
		}
		workerbase.Warnf(
			"terminal recovery Docker check failed; retrying: session_id_hash=%s attempt=%d max_attempts=%d",
			workerbase.SessionIDHash(sessionID),
			attempt,
			terminalRecoveryDockerMaxAttempts,
		)
		if workerbase.WaitReconnectDelay(ctx, terminalRecoveryDockerRetryDelay) != nil {
			return status
		}
	}
	return registryv1.TerminalSessionRecoveryResult_INVALID
}

func (m *terminalSessionManager) recoverOneAttempt(
	ctx context.Context,
	sessionID string,
	containerName string,
	leaseExpiresAt time.Time,
) (registryv1.TerminalSessionRecoveryResult_Status, bool) {
	m.pool.Lock()
	closed := m.pool.ClosedLocked()
	m.pool.Unlock()
	if closed {
		return registryv1.TerminalSessionRecoveryResult_INVALID, false
	}

	inspect := runDockerCommand(ctx,
		"inspect",
		"--format", "{{json .Config.Labels}}\t{{.State.Status}}",
		containerName,
	)
	if inspect.Err != nil || inspect.ExitCode != 0 {
		if inspect.Err == nil && isNoSuchContainerMessage(inspect.Stderr) {
			m.pool.Evict(sessionID)
			return registryv1.TerminalSessionRecoveryResult_MISSING, false
		}
		return registryv1.TerminalSessionRecoveryResult_INVALID, true
	}
	parts := strings.SplitN(strings.TrimSpace(inspect.Stdout), "\t", 2)
	if len(parts) != 2 {
		m.pool.Evict(sessionID)
		return registryv1.TerminalSessionRecoveryResult_INVALID, false
	}
	sessionHash := workerbase.SessionIDHash(sessionID)
	labels := map[string]string{}
	if err := json.Unmarshal([]byte(parts[0]), &labels); err != nil ||
		labels[terminalExecSessionLabelKey] != sessionHash ||
		labels[terminalExecSchemaLabelKey] != terminalExecSchemaVersion {
		forceRemoveContainer("terminalExec", containerName, terminalExecCleanupTimeout)
		m.pool.Evict(sessionID)
		return registryv1.TerminalSessionRecoveryResult_INVALID, false
	}
	matching := runDockerCommand(ctx,
		"ps", "-a",
		"--filter", "label="+terminalExecSessionLabelKey+"="+sessionHash,
		"--filter", "label="+terminalExecSchemaLabelKey+"="+terminalExecSchemaVersion,
		"--format", "{{.Names}}",
	)
	if matching.Err != nil || matching.ExitCode != 0 {
		return registryv1.TerminalSessionRecoveryResult_INVALID, true
	}
	matchingNames := nonEmptyLines(matching.Stdout)
	if len(matchingNames) != 1 || matchingNames[0] != containerName {
		for _, name := range matchingNames {
			forceRemoveContainer("terminalExec", name, terminalExecCleanupTimeout)
		}
		m.pool.Evict(sessionID)
		return registryv1.TerminalSessionRecoveryResult_INVALID, false
	}

	if key := labels[volumeKeyLabel]; key != "" {
		helper := labels[volumeLeaseLabel]
		if helper == "" {
			m.pool.Evict(sessionID)
			return registryv1.TerminalSessionRecoveryResult_INVALID, false
		}
		if err := volume.Verify(ctx, helper); err != nil {
			return registryv1.TerminalSessionRecoveryResult_INVALID, true
		}
	}
	switch strings.TrimSpace(strings.ToLower(parts[1])) {
	case "running":
	case "created", "exited", "stopped":
		start := runDockerCommand(ctx, terminalExecDockerStartArgs(containerName)...)
		if start.Err != nil || start.ExitCode != 0 {
			return registryv1.TerminalSessionRecoveryResult_INVALID, true
		}
	default:
		forceRemoveContainer("terminalExec", containerName, terminalExecCleanupTimeout)
		m.pool.Evict(sessionID)
		return registryv1.TerminalSessionRecoveryResult_INVALID, false
	}
	containerIP := ""
	if m.dockerNetwork != "" {
		var err error
		containerIP, err = inspectTerminalContainerIP(ctx, containerName, m.dockerNetwork)
		if err != nil {
			return registryv1.TerminalSessionRecoveryResult_INVALID, true
		}
	}

	ready := make(chan struct{})
	close(ready)
	proxyCtx, proxyCancel := context.WithCancel(context.Background())
	m.pool.Lock()
	defer m.pool.Unlock()
	if m.pool.ClosedLocked() {
		proxyCancel()
		return registryv1.TerminalSessionRecoveryResult_INVALID, false
	}
	if existing, ok := m.pool.GetLocked(sessionID); ok && existing != nil {
		proxyCancel()
		if existing.containerName != containerName || existing.Destroying {
			return registryv1.TerminalSessionRecoveryResult_INVALID, false
		}
		existing.containerIP = containerIP
		existing.leaseExpiresAt = leaseExpiresAt
		m.scheduleSessionLeaseTimerLocked(existing)
		return registryv1.TerminalSessionRecoveryResult_RECOVERED, false
	}
	session := &terminalSession{
		SessionState: workerbase.SessionState{
			Ready: ready,
		},
		volumeKey:      labels[volumeKeyLabel],
		volumeLease:    labels[volumeLeaseLabel],
		sessionID:      sessionID,
		containerName:  containerName,
		containerIP:    containerIP,
		leaseExpiresAt: leaseExpiresAt,
		proxyCtx:       proxyCtx,
		proxyCancel:    proxyCancel,
	}
	m.pool.PutLocked(sessionID, session)
	m.pool.ReserveCapacityLocked(session)
	m.scheduleSessionLeaseTimerLocked(session)
	return registryv1.TerminalSessionRecoveryResult_RECOVERED, false
}

func nonEmptyLines(value string) []string {
	lines := make([]string, 0)
	for _, line := range strings.Split(value, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return lines
}

func (m *terminalSessionManager) cleanupOrphanContainers(ctx context.Context, expectedNames map[string]struct{}) (int, int) {
	if ctx.Err() != nil {
		return 0, 0
	}
	listed := runDockerCommand(ctx,
		"ps", "-a",
		"--filter", "label="+terminalExecSessionLabelKey,
		"--filter", "label="+terminalExecSchemaLabelKey+"="+terminalExecSchemaVersion,
		"--format", "{{.Names}}",
	)
	if ctx.Err() != nil {
		return 0, 0
	}
	if listed.Err != nil || listed.ExitCode != 0 {
		workerbase.Warnf("terminal recovery orphan discovery failed")
		return 0, 0
	}
	discovered := 0
	cleaned := 0
	for _, line := range strings.Split(listed.Stdout, "\n") {
		if ctx.Err() != nil {
			break
		}
		name := strings.TrimSpace(line)
		if !strings.HasPrefix(name, terminalExecContainerPrefix) {
			continue
		}
		discovered++
		if _, expected := expectedNames[name]; expected {
			continue
		}
		if m.isContainerProtected(name) {
			continue
		}
		forceRemoveContainer("terminalExec", name, terminalExecCleanupTimeout)
		cleaned++
	}
	return discovered, cleaned
}

func (m *terminalSessionManager) isContainerProtected(containerName string) bool {
	m.pool.Lock()
	defer m.pool.Unlock()
	protected := false
	m.pool.ForEachLocked(func(_ string, s *terminalSession) {
		if s != nil && s.containerName == containerName {
			protected = true
		}
	})
	if protected {
		return true
	}
	for _, s := range m.retiringVolumes {
		if s != nil && s.containerName == containerName {
			return true
		}
	}
	return false
}
