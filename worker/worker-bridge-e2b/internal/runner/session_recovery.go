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

func (m *terminalSessionManager) Recover(
	ctx context.Context,
	candidates []*registryv1.TerminalSessionRecoveryCandidate,
) []*registryv1.TerminalSessionRecoveryResult {
	if m.backend == nil {
		return workerbase.MissingRecoveryResults(candidates)
	}
	m.recoveryMu.Lock()
	defer m.recoveryMu.Unlock()
	return workerbase.RunTerminalRecovery(ctx, candidates, workerbase.TerminalRecoveryHooks{
		ExecutorKind: "e2b",
		RecoverOne:   m.recoverOne,
		CleanupOrphans: func(ctx context.Context, recoveredSessionIDs map[string]struct{}) (int, int) {
			if ctx.Err() != nil {
				return 0, 0
			}
			m.pool.EvictOrphans(func(sessionID string, _ *terminalSession) bool {
				_, ok := recoveredSessionIDs[sessionID]
				return ok
			})
			return 0, 0
		},
	})
}

func (m *terminalSessionManager) recoverOne(
	ctx context.Context,
	sessionID string,
	leaseExpiresAt time.Time,
) (registryv1.TerminalSessionRecoveryResult_Status, int) {
	m.pool.Lock()
	closed := m.pool.ClosedLocked()
	var existingSandboxID string
	if existing, ok := m.pool.GetLocked(sessionID); ok && existing != nil && !existing.Destroying && existing.sandbox != nil {
		existingSandboxID = strings.TrimSpace(existing.sandbox.ID)
	}
	m.pool.Unlock()
	if closed {
		return registryv1.TerminalSessionRecoveryResult_INVALID, 0
	}

	// Verify live E2B sandbox state and synchronize remote timeout instead of
	// trusting the in-memory session map blindly.
	if existingSandboxID != "" {
		sandbox, err := m.backend.Connect(ctx, existingSandboxID, secondsUntil(leaseExpiresAt))
		if err == nil && sandbox != nil && strings.TrimSpace(sandbox.ID) != "" {
			m.pool.Lock()
			if m.pool.ClosedLocked() {
				m.pool.Unlock()
				return registryv1.TerminalSessionRecoveryResult_INVALID, 1
			}
			if existing, ok := m.pool.GetLocked(sessionID); ok && existing != nil {
				if existing.Destroying {
					m.pool.Unlock()
					return registryv1.TerminalSessionRecoveryResult_INVALID, 1
				}
				existing.sandbox = sandbox
				existing.desiredLeaseExpiresAt = leaseExpiresAt
				existing.confirmedLeaseExpiresAt = leaseExpiresAt
				existing.remoteTimeoutExpiresAt = leaseExpiresAt
				m.pool.Unlock()
				return registryv1.TerminalSessionRecoveryResult_RECOVERED, 1
			}
			m.pool.Unlock()
		} else if !errors.Is(err, e2b.ErrSandboxNotFound) {
			return registryv1.TerminalSessionRecoveryResult_INVALID, 1
		}
	}

	infos, err := m.backend.List(ctx, terminalSessionMetadata(sessionID))
	if err != nil {
		return registryv1.TerminalSessionRecoveryResult_INVALID, 0
	}
	if len(infos) == 0 {
		m.pool.Evict(sessionID)
		return registryv1.TerminalSessionRecoveryResult_MISSING, 0
	}
	sessionHash := workerbase.SessionIDHash(sessionID)
	matches := make([]e2b.SandboxInfo, 0, len(infos))
	for _, info := range infos {
		if info.Metadata[terminalSessionMetadataKey] == sessionHash &&
			info.Metadata[terminalSessionSchemaKey] == terminalSessionSchemaVersion &&
			info.Metadata[terminalSessionWorkerMetadataKey] == terminalSessionWorkerMetadata {
			matches = append(matches, info)
		}
	}
	if len(matches) == 0 {
		m.pool.Evict(sessionID)
		return registryv1.TerminalSessionRecoveryResult_INVALID, len(infos)
	}
	if len(matches) != 1 {
		for _, info := range matches {
			if strings.TrimSpace(info.ID) != "" {
				_ = m.backend.Kill(ctx, info.ID)
			}
		}
		m.pool.Evict(sessionID)
		return registryv1.TerminalSessionRecoveryResult_INVALID, len(matches)
	}
	sandbox, err := m.backend.Connect(ctx, matches[0].ID, secondsUntil(leaseExpiresAt))
	if errors.Is(err, e2b.ErrSandboxNotFound) {
		m.pool.Evict(sessionID)
		return registryv1.TerminalSessionRecoveryResult_MISSING, 1
	}
	if err != nil || sandbox == nil || strings.TrimSpace(sandbox.ID) == "" {
		return registryv1.TerminalSessionRecoveryResult_INVALID, 1
	}

	ready := make(chan struct{})
	close(ready)
	m.pool.Lock()
	defer m.pool.Unlock()
	if m.pool.ClosedLocked() {
		return registryv1.TerminalSessionRecoveryResult_INVALID, 1
	}
	if existing, ok := m.pool.GetLocked(sessionID); ok && existing != nil {
		if existing.Destroying {
			return registryv1.TerminalSessionRecoveryResult_INVALID, 1
		}
		existing.sandbox = sandbox
		existing.desiredLeaseExpiresAt = leaseExpiresAt
		existing.confirmedLeaseExpiresAt = leaseExpiresAt
		existing.remoteTimeoutExpiresAt = leaseExpiresAt
		return registryv1.TerminalSessionRecoveryResult_RECOVERED, 1
	}
	session := &terminalSession{
		SessionState:            workerbase.SessionState{Ready: ready},
		sessionID:               sessionID,
		sandbox:                 sandbox,
		desiredLeaseExpiresAt:   leaseExpiresAt,
		confirmedLeaseExpiresAt: leaseExpiresAt,
		remoteTimeoutExpiresAt:  leaseExpiresAt,
	}
	m.pool.PutLocked(sessionID, session)
	m.pool.ReserveCapacityLocked(session)
	return registryv1.TerminalSessionRecoveryResult_RECOVERED, 1
}
