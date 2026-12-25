package runner

import (
	"context"
	"errors"
	"strings"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-bridge-e2b/internal/e2b"
)

var recoverTerminalSessionsFn = func(
	_ context.Context,
	candidates []*registryv1.TerminalSessionRecoveryCandidate,
) []*registryv1.TerminalSessionRecoveryResult {
	return workerbase.MissingRecoveryResults(candidates)
}

func (m *terminalSessionManager) Recover(
	ctx context.Context,
	candidates []*registryv1.TerminalSessionRecoveryCandidate,
) []*registryv1.TerminalSessionRecoveryResult {
	startedAt := time.Now()
	if m.backend == nil {
		return workerbase.MissingRecoveryResults(candidates)
	}
	results := make([]*registryv1.TerminalSessionRecoveryResult, 0, len(candidates))
	recoveredSessionIDs := make(map[string]struct{}, len(candidates))
	discovered := 0
	now := time.Now()
	counts := map[registryv1.TerminalSessionRecoveryResult_Status]int{}
	for _, candidate := range candidates {
		if candidate == nil {
			continue
		}
		sessionID := strings.TrimSpace(candidate.GetSessionId())
		leaseExpiresAt := time.UnixMilli(candidate.GetLeaseExpiresUnixMs())
		status := registryv1.TerminalSessionRecoveryResult_INVALID
		if sessionID != "" && candidate.GetLeaseExpiresUnixMs() > 0 && leaseExpiresAt.After(now) {
			var found int
			status, found = m.recoverOne(ctx, sessionID, leaseExpiresAt)
			discovered += found
		}
		if status == registryv1.TerminalSessionRecoveryResult_RECOVERED {
			recoveredSessionIDs[sessionID] = struct{}{}
		}
		counts[status]++
		results = append(results, &registryv1.TerminalSessionRecoveryResult{SessionId: sessionID, Status: status})
	}
	m.evictOrphanSessions(recoveredSessionIDs)
	workerbase.Infof(
		"terminal recovery completed: executor_kind=e2b discovered=%d candidate=%d recovered=%d missing=%d invalid=%d orphan_cleaned=0 duration_ms=%d recovery_failures=%d",
		discovered,
		len(results),
		counts[registryv1.TerminalSessionRecoveryResult_RECOVERED],
		counts[registryv1.TerminalSessionRecoveryResult_MISSING],
		counts[registryv1.TerminalSessionRecoveryResult_INVALID],
		time.Since(startedAt).Milliseconds(),
		counts[registryv1.TerminalSessionRecoveryResult_INVALID],
	)
	return results
}

func (m *terminalSessionManager) recoverOne(
	ctx context.Context,
	sessionID string,
	leaseExpiresAt time.Time,
) (registryv1.TerminalSessionRecoveryResult_Status, int) {
	m.mu.Lock()
	closed := m.closed
	var existingSandboxID string
	if existing := m.sessions[sessionID]; existing != nil && !existing.destroying && existing.sandbox != nil {
		existingSandboxID = strings.TrimSpace(existing.sandbox.ID)
	}
	m.mu.Unlock()
	if closed {
		return registryv1.TerminalSessionRecoveryResult_INVALID, 0
	}

	// Verify live E2B sandbox state and synchronize remote timeout instead of
	// trusting the in-memory session map blindly.
	if existingSandboxID != "" {
		sandbox, err := m.backend.Connect(ctx, existingSandboxID, secondsUntil(leaseExpiresAt))
		if err == nil && sandbox != nil && strings.TrimSpace(sandbox.ID) != "" {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.closed {
				return registryv1.TerminalSessionRecoveryResult_INVALID, 1
			}
			if existing := m.sessions[sessionID]; existing != nil && !existing.destroying {
				existing.sandbox = sandbox
				existing.desiredLeaseExpiresAt = leaseExpiresAt
				existing.confirmedLeaseExpiresAt = leaseExpiresAt
				existing.remoteTimeoutExpiresAt = leaseExpiresAt
				return registryv1.TerminalSessionRecoveryResult_RECOVERED, 1
			}
		} else if !errors.Is(err, e2b.ErrSandboxNotFound) {
			return registryv1.TerminalSessionRecoveryResult_INVALID, 1
		}
	}

	infos, err := m.backend.List(ctx, terminalSessionMetadata(sessionID))
	if err != nil {
		return registryv1.TerminalSessionRecoveryResult_INVALID, 0
	}
	if len(infos) == 0 {
		m.evictSessionByID(sessionID)
		return registryv1.TerminalSessionRecoveryResult_MISSING, 0
	}
	matches := make([]e2b.SandboxInfo, 0, len(infos))
	for _, info := range infos {
		if info.Metadata[terminalSessionMetadataKey] == terminalSessionIDHash(sessionID) &&
			info.Metadata[terminalSessionSchemaKey] == terminalSessionSchemaVersion &&
			info.Metadata[terminalSessionWorkerMetadataKey] == terminalSessionWorkerMetadata {
			matches = append(matches, info)
		}
	}
	if len(matches) == 0 {
		m.evictSessionByID(sessionID)
		return registryv1.TerminalSessionRecoveryResult_INVALID, len(infos)
	}
	if len(matches) != 1 {
		for _, info := range matches {
			if strings.TrimSpace(info.ID) != "" {
				_ = m.backend.Kill(ctx, info.ID)
			}
		}
		m.evictSessionByID(sessionID)
		return registryv1.TerminalSessionRecoveryResult_INVALID, len(matches)
	}
	sandbox, err := m.backend.Connect(ctx, matches[0].ID, secondsUntil(leaseExpiresAt))
	if errors.Is(err, e2b.ErrSandboxNotFound) {
		m.evictSessionByID(sessionID)
		return registryv1.TerminalSessionRecoveryResult_MISSING, 1
	}
	if err != nil || sandbox == nil || strings.TrimSpace(sandbox.ID) == "" {
		return registryv1.TerminalSessionRecoveryResult_INVALID, 1
	}

	ready := make(chan struct{})
	close(ready)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return registryv1.TerminalSessionRecoveryResult_INVALID, 1
	}
	if existing := m.sessions[sessionID]; existing != nil {
		if existing.destroying {
			return registryv1.TerminalSessionRecoveryResult_INVALID, 1
		}
		existing.sandbox = sandbox
		existing.desiredLeaseExpiresAt = leaseExpiresAt
		existing.confirmedLeaseExpiresAt = leaseExpiresAt
		existing.remoteTimeoutExpiresAt = leaseExpiresAt
		return registryv1.TerminalSessionRecoveryResult_RECOVERED, 1
	}
	m.sessions[sessionID] = &terminalSession{
		sessionID:               sessionID,
		sandbox:                 sandbox,
		desiredLeaseExpiresAt:   leaseExpiresAt,
		confirmedLeaseExpiresAt: leaseExpiresAt,
		remoteTimeoutExpiresAt:  leaseExpiresAt,
		capacityReserved:        true,
		ready:                   ready,
	}
	m.activeSessionReservations++
	return registryv1.TerminalSessionRecoveryResult_RECOVERED, 1
}

func (m *terminalSessionManager) evictSessionByID(sessionID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if existing := m.sessions[sessionID]; existing != nil {
		m.evictSessionLocked(sessionID, existing)
	}
}

func (m *terminalSessionManager) evictOrphanSessions(recoveredSessionIDs map[string]struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for sessionID, session := range m.sessions {
		if session == nil {
			delete(m.sessions, sessionID)
			continue
		}
		if _, ok := recoveredSessionIDs[sessionID]; ok {
			continue
		}
		m.evictSessionLocked(sessionID, session)
	}
}

func (m *terminalSessionManager) evictSessionLocked(sessionID string, session *terminalSession) {
	delete(m.sessions, sessionID)
	if session.capacityReserved {
		session.capacityReserved = false
		if m.activeSessionReservations > 0 {
			m.activeSessionReservations--
		}
	}
}
