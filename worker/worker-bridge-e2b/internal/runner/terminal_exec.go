package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/onlyboxes/onlyboxes/api/uuidv4"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-bridge-e2b/internal/e2b"
)

const (
	terminalExecJanitorInterval       = 5 * time.Second
	terminalExecCleanupTimeout        = 10 * time.Second
	terminalExecNoSessionMessage      = "session not found"
	terminalExecBusyMessage           = "session is busy"
	terminalExecCapacityMessage       = "terminal session capacity exceeded"
	terminalExecNotReadyMessage       = "terminal executor is unavailable"
	defaultTerminalLeaseSec           = 300
	defaultTerminalSessionMaxInflight = 128
	terminalSessionWorkerMetadataKey  = "onlyboxes.worker"
	terminalSessionWorkerMetadata     = "worker-bridge-e2b"
	terminalSessionMetadataKey        = "onlyboxes.session_id_hash"
	terminalSessionSchemaKey          = "onlyboxes.schema_version"
	terminalSessionSchemaVersion      = "1"
)

type terminalProxyRunResult struct {
	URL          string `json:"url"`
	TrafficToken string `json:"traffic_token,omitempty"`
}

type terminalSession struct {
	workerbase.SessionState
	sessionID               string
	sandbox                 *e2b.Sandbox
	desiredLeaseExpiresAt   time.Time
	confirmedLeaseExpiresAt time.Time
	remoteTimeoutExpiresAt  time.Time
	leaseSyncMu             sync.Mutex
}

type terminalSessionManagerConfig struct {
	Backend            e2bBackend
	Template           string
	LeaseMinSec        int
	LeaseMaxSec        int
	LeaseDefaultSec    int
	OutputLimitBytes   int
	ExportMaxBytes     int
	ExportMode         string
	SessionMaxInflight int
	MaxActiveSessions  int
	PreserveOnClose    bool
	// JanitorInterval is test-only tuning in practice; zero selects the
	// production interval.
	JanitorInterval time.Duration
}

type terminalSessionManager struct {
	pool             *workerbase.SessionPool[*terminalSession]
	recoveryMu       sync.Mutex
	backend          e2bBackend
	template         string
	lease            workerbase.LeasePolicy
	outputLimitBytes int
	exportMaxBytes   int
	exportMode       string
}

func newTerminalSessionManager(cfg terminalSessionManagerConfig) *terminalSessionManager {
	outputLimit := cfg.OutputLimitBytes
	if outputLimit <= 0 {
		outputLimit = workerbase.DefaultTerminalOutputLimitBytes
	}
	maxInflight := cfg.SessionMaxInflight
	if maxInflight <= 0 {
		maxInflight = defaultTerminalSessionMaxInflight
	}
	janitorInterval := cfg.JanitorInterval
	if janitorInterval <= 0 {
		janitorInterval = terminalExecJanitorInterval
	}
	exportMode := cfg.ExportMode
	if exportMode != terminalExportModeWorker {
		exportMode = terminalExportModeSandbox
	}
	manager := &terminalSessionManager{
		backend:          cfg.Backend,
		template:         strings.TrimSpace(cfg.Template),
		lease:            workerbase.NewLeasePolicy(cfg.LeaseMinSec, cfg.LeaseMaxSec, cfg.LeaseDefaultSec, defaultTerminalLeaseSec),
		outputLimitBytes: outputLimit,
		exportMaxBytes:   cfg.ExportMaxBytes,
		exportMode:       exportMode,
	}
	manager.pool = workerbase.NewSessionPool(workerbase.SessionPoolConfig[*terminalSession]{
		MaxActiveSessions:  cfg.MaxActiveSessions,
		SessionMaxInflight: maxInflight,
		PreserveOnClose:    cfg.PreserveOnClose,
		State:              func(s *terminalSession) *workerbase.SessionState { return &s.SessionState },
		Cleanup:            manager.cleanupSession,
	})
	manager.pool.StartJanitor(janitorInterval, manager.cleanupExpiredSessions)
	return manager
}

func (m *terminalSessionManager) ActiveSessionCount() int32 {
	if m == nil {
		return 0
	}
	return m.pool.ActiveSessionCount()
}

func (m *terminalSessionManager) Close() {
	if m == nil {
		return
	}
	m.pool.Close()
}

func (m *terminalSessionManager) ResolveProxy(_ context.Context, sessionID string, port int, now time.Time) (terminalProxyRunResult, error) {
	if m == nil || port < 1 || port > 65535 {
		return terminalProxyRunResult{}, workerbase.NewCodedError(workerbase.CodeInvalidPayload, "port must be between 1 and 65535")
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return terminalProxyRunResult{}, workerbase.NewCodedError(workerbase.CodeInvalidPayload, "session_id is required")
	}
	if now.IsZero() {
		now = time.Now()
	}
	m.pool.Lock()
	session, ok := m.pool.GetLocked(sessionID)
	if !ok || session == nil || session.Destroying || session.sandbox == nil || !session.confirmedLeaseExpiresAt.After(now) {
		m.pool.Unlock()
		return terminalProxyRunResult{}, workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
	}
	sandbox := *session.sandbox
	m.pool.Unlock()
	proxyURL, trafficToken, err := sandbox.ProxyURL(port)
	if err != nil {
		return terminalProxyRunResult{}, err
	}
	return terminalProxyRunResult{URL: proxyURL, TrafficToken: trafficToken}, nil
}

func (m *terminalSessionManager) Execute(ctx context.Context, req workerbase.TerminalExecPayload) (workerbase.TerminalExecResult, error) {
	if m == nil || m.backend == nil {
		return workerbase.TerminalExecResult{}, workerbase.NewCodedError("execution_failed", terminalExecNotReadyMessage)
	}
	command := strings.TrimSpace(req.Command)
	if command == "" {
		return workerbase.TerminalExecResult{}, workerbase.NewCodedError(workerbase.CodeInvalidPayload, "command is required")
	}
	leaseDuration, err := m.lease.Resolve(req.LeaseTTLSec)
	if err != nil {
		return workerbase.TerminalExecResult{}, err
	}
	session, created, err := m.claimSession(strings.TrimSpace(req.SessionID), time.Now().Add(leaseDuration), req.CreateIfMissing)
	if err != nil {
		return workerbase.TerminalExecResult{}, err
	}
	if err := m.awaitSessionReady(ctx, session, created); err != nil {
		return workerbase.TerminalExecResult{}, err
	}
	if err := m.syncSandboxTimeout(ctx, session); err != nil {
		return workerbase.TerminalExecResult{}, m.handleSessionOpError(session.sessionID, err, "extend E2B sandbox timeout")
	}
	sandbox := m.sessionSandbox(session)
	result, err := m.backend.Run(ctx, sandbox, command, m.outputLimitBytes)
	if err != nil {
		return workerbase.TerminalExecResult{}, m.handleSessionOpError(session.sessionID, err, "")
	}
	var leaseExpires time.Time
	ok := m.pool.Release(session.sessionID, func(s *terminalSession) {
		leaseExpires = s.confirmedLeaseExpiresAt
	})
	if !ok {
		return workerbase.TerminalExecResult{}, workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
	}
	return workerbase.TerminalExecResult{
		SessionID:          session.sessionID,
		Created:            created,
		Stdout:             result.Stdout,
		Stderr:             result.Stderr,
		ExitCode:           result.ExitCode,
		StdoutTruncated:    result.StdoutTruncated,
		StderrTruncated:    result.StderrTruncated,
		LeaseExpiresUnixMS: leaseExpires.UnixMilli(),
	}, nil
}

func (m *terminalSessionManager) RenewLease(ctx context.Context, req workerbase.TerminalLeaseRenewPayload) (workerbase.TerminalLeaseRenewResult, error) {
	if m == nil || m.backend == nil {
		return workerbase.TerminalLeaseRenewResult{}, workerbase.NewCodedError("execution_failed", terminalExecNotReadyMessage)
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" {
		return workerbase.TerminalLeaseRenewResult{}, workerbase.NewCodedError(workerbase.CodeInvalidPayload, "session_id is required")
	}
	leaseDuration, err := m.lease.Resolve(&req.LeaseTTLSec)
	if err != nil {
		return workerbase.TerminalLeaseRenewResult{}, err
	}
	now := time.Now()
	leaseTarget := now.Add(leaseDuration)

	m.pool.Lock()
	if m.pool.ClosedLocked() {
		m.pool.Unlock()
		return workerbase.TerminalLeaseRenewResult{}, workerbase.NewCodedError("execution_failed", terminalExecNotReadyMessage)
	}
	session, ok := m.pool.GetLocked(sessionID)
	if !ok || session == nil || session.Destroying || session.sandbox == nil || !session.confirmedLeaseExpiresAt.After(now) {
		m.pool.Unlock()
		return workerbase.TerminalLeaseRenewResult{}, workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
	}
	session.Inflight++
	if session.desiredLeaseExpiresAt.Before(leaseTarget) {
		session.desiredLeaseExpiresAt = leaseTarget
	}
	m.pool.Unlock()

	if err := m.syncSandboxTimeout(ctx, session); err != nil {
		if errors.Is(err, e2b.ErrSandboxNotFound) {
			m.pool.ReleaseAndDestroy(sessionID)
			return workerbase.TerminalLeaseRenewResult{}, workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
		}
		m.pool.Release(sessionID, nil)
		return workerbase.TerminalLeaseRenewResult{}, fmt.Errorf("extend E2B sandbox timeout: %w", err)
	}
	var expiresAt time.Time
	ok = m.pool.Release(sessionID, func(s *terminalSession) {
		expiresAt = s.confirmedLeaseExpiresAt
	})
	if !ok {
		return workerbase.TerminalLeaseRenewResult{}, workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
	}
	return workerbase.TerminalLeaseRenewResult{SessionID: sessionID, LeaseExpiresUnixMS: expiresAt.UnixMilli()}, nil
}

func (m *terminalSessionManager) handleSessionOpError(sessionID string, err error, wrapPrefix string) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		m.pool.ReleaseAndDestroy(sessionID)
		return err
	}
	if errors.Is(err, e2b.ErrSandboxNotFound) {
		m.pool.ReleaseAndDestroy(sessionID)
		return workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
	}
	m.pool.Release(sessionID, nil)
	if wrapPrefix != "" {
		return fmt.Errorf("%s: %w", wrapPrefix, err)
	}
	return err
}

func (m *terminalSessionManager) claimSession(sessionID string, leaseTarget time.Time, createIfMissing bool) (*terminalSession, bool, error) {
	m.pool.Lock()
	if m.pool.ClosedLocked() {
		m.pool.Unlock()
		return nil, false, workerbase.NewCodedError("execution_failed", terminalExecNotReadyMessage)
	}
	if sessionID == "" {
		session, err := m.newSessionLocked(uuidv4.NewString(), leaseTarget)
		m.pool.Unlock()
		return session, true, err
	}
	if existing, ok := m.pool.GetLocked(sessionID); ok && existing != nil && !existing.Destroying {
		if existing.Inflight == 0 && !existing.confirmedLeaseExpiresAt.After(time.Now()) {
			oldCapacityReserved := existing.CapacityReserved
			if !createIfMissing {
				m.pool.RetireLocked(sessionID, existing)
				m.pool.AddCleanup()
				m.pool.Unlock()
				m.pool.RunCleanup(existing)
				return nil, false, workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
			}
			if !oldCapacityReserved && !m.pool.CapacityAvailableLocked() {
				m.pool.Unlock()
				return nil, false, workerbase.NewCodedError(
					workerbase.CodeSessionCapacityExceeded,
					terminalExecCapacityMessage,
				)
			}
			// Transfer the capacity reservation to the replacement session so
			// cleaning up the old sandbox does not decrement the slot.
			existing.CapacityReserved = false
			m.pool.RetireLocked(sessionID, existing)
			m.pool.AddCleanup()
			session := m.newSessionWithReservationLocked(sessionID, leaseTarget, !oldCapacityReserved)
			m.pool.Unlock()
			// The replacement inherits the old slot, so the old sandbox must be
			// cleaned before the new remote sandbox is created.
			m.pool.RunCleanup(existing)
			return session, true, nil
		}
		if existing.Inflight >= m.pool.SessionMaxInflight() {
			m.pool.Unlock()
			return nil, false, workerbase.NewCodedError(workerbase.CodeSessionBusy, terminalExecBusyMessage)
		}
		existing.Inflight++
		if existing.desiredLeaseExpiresAt.Before(leaseTarget) {
			existing.desiredLeaseExpiresAt = leaseTarget
		}
		m.pool.Unlock()
		return existing, false, nil
	}
	existing, exists := m.pool.GetLocked(sessionID)
	if !createIfMissing || (exists && existing != nil && existing.Destroying) {
		m.pool.Unlock()
		return nil, false, workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
	}
	session, err := m.newSessionLocked(sessionID, leaseTarget)
	m.pool.Unlock()
	return session, true, err
}

func (m *terminalSessionManager) newSessionLocked(sessionID string, leaseTarget time.Time) (*terminalSession, error) {
	if !m.pool.CapacityAvailableLocked() {
		return nil, workerbase.NewCodedError(
			workerbase.CodeSessionCapacityExceeded,
			terminalExecCapacityMessage,
		)
	}
	return m.newSessionWithReservationLocked(sessionID, leaseTarget, true), nil
}

func (m *terminalSessionManager) newSessionWithReservationLocked(
	sessionID string,
	leaseTarget time.Time,
	incrementReservation bool,
) *terminalSession {
	m.pool.AddCreate()
	session := &terminalSession{
		SessionState: workerbase.SessionState{
			Inflight: 1,
			Ready:    make(chan struct{}),
		},
		sessionID:             sessionID,
		desiredLeaseExpiresAt: leaseTarget,
	}
	m.pool.PutLocked(sessionID, session)
	if incrementReservation {
		m.pool.ReserveCapacityLocked(session)
	} else {
		session.CapacityReserved = true
	}
	return session
}

func (m *terminalSessionManager) awaitSessionReady(ctx context.Context, session *terminalSession, created bool) error {
	if created {
		defer m.pool.DoneCreate()
		m.pool.Lock()
		leaseExpiresAt := session.desiredLeaseExpiresAt
		m.pool.Unlock()
		timeout := secondsUntil(leaseExpiresAt)
		sandbox, err := m.backend.CreateWithMetadata(ctx, m.template, timeout, terminalSessionMetadata(session.sessionID))
		m.pool.Lock()
		session.sandbox = sandbox
		session.InitErr = err
		if err == nil {
			session.confirmedLeaseExpiresAt = leaseExpiresAt
			session.remoteTimeoutExpiresAt = leaseExpiresAt
		}
		m.pool.Unlock()
		close(session.Ready)
		if err != nil {
			m.pool.ReleaseAndDestroy(session.sessionID)
			return fmt.Errorf("create E2B terminal sandbox: %w", err)
		}
		return nil
	}
	select {
	case <-session.Ready:
	case <-ctx.Done():
		m.pool.Release(session.sessionID, nil)
		return ctx.Err()
	}
	if session.InitErr != nil {
		m.pool.Release(session.sessionID, nil)
		return session.InitErr
	}
	return nil
}

func (m *terminalSessionManager) syncSandboxTimeout(ctx context.Context, session *terminalSession) error {
	session.leaseSyncMu.Lock()
	defer session.leaseSyncMu.Unlock()

	m.pool.Lock()
	leaseExpires := session.desiredLeaseExpiresAt
	targetExpires := leaseExpires
	if deadline, ok := ctx.Deadline(); ok && deadline.After(targetExpires) {
		targetExpires = deadline
	}
	remoteExpires := session.remoteTimeoutExpiresAt
	sandbox := session.sandbox
	if !remoteExpires.Before(targetExpires) {
		if session.confirmedLeaseExpiresAt.Before(leaseExpires) {
			session.confirmedLeaseExpiresAt = leaseExpires
		}
		m.pool.Unlock()
		return nil
	}
	m.pool.Unlock()
	if sandbox == nil {
		return errors.New("E2B sandbox is unavailable")
	}
	if err := m.backend.SetTimeout(ctx, sandbox.ID, secondsUntil(targetExpires)); err != nil {
		return err
	}
	m.pool.Lock()
	if session.remoteTimeoutExpiresAt.Before(targetExpires) {
		session.remoteTimeoutExpiresAt = targetExpires
	}
	if session.confirmedLeaseExpiresAt.Before(leaseExpires) {
		session.confirmedLeaseExpiresAt = leaseExpires
	}
	m.pool.Unlock()
	return nil
}

func secondsUntil(target time.Time) int {
	seconds := int(time.Until(target).Seconds()) + 1
	if seconds < 1 {
		return 1
	}
	return seconds
}

func (m *terminalSessionManager) sessionSandbox(session *terminalSession) *e2b.Sandbox {
	if m == nil || session == nil {
		return nil
	}
	m.pool.Lock()
	sandbox := session.sandbox
	m.pool.Unlock()
	return sandbox
}

func (m *terminalSessionManager) cleanupSession(session *terminalSession) {
	if session == nil {
		return
	}
	m.killSandbox(m.sessionSandbox(session))
	m.pool.ReleaseReservation(session)
}

func (m *terminalSessionManager) cleanupExpiredSessions() {
	now := time.Now()
	m.pool.CleanupExpired(func(session *terminalSession, st *workerbase.SessionState) bool {
		return st.Inflight == 0 && !session.confirmedLeaseExpiresAt.After(now)
	})
}

func terminalSessionMetadata(sessionID string) map[string]string {
	return map[string]string{
		terminalSessionWorkerMetadataKey: terminalSessionWorkerMetadata,
		terminalSessionMetadataKey:       workerbase.SessionIDHash(sessionID),
		terminalSessionSchemaKey:         terminalSessionSchemaVersion,
	}
}

func (m *terminalSessionManager) killSandbox(sandbox *e2b.Sandbox) {
	if sandbox == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), terminalExecCleanupTimeout)
	defer cancel()
	if err := m.backend.Kill(ctx, sandbox.ID); err != nil {
		workerbase.Warnf("terminalExec cleanup failed: sandbox_id=%s err=%v", sandbox.ID, err)
	}
}
