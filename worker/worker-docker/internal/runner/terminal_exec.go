package runner

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onlyboxes/onlyboxes/api/uuidv4"
	"github.com/onlyboxes/onlyboxes/api/volumeproto"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/config"
)

const (
	terminalExecContainerPrefix  = "onlyboxes-terminal-v1-"
	terminalExecCapabilityLabel  = "onlyboxes.capability=terminalExec"
	terminalExecSessionLabelKey  = "onlyboxes.session_id_hash"
	terminalExecSchemaLabelKey   = "onlyboxes.schema_version"
	terminalExecSchemaVersion    = "1"
	terminalExecIdleCommand      = "while true; do sleep 3600; done"
	terminalExecCleanupTimeout   = 3 * time.Second
	terminalExecInspectTimeout   = 2 * time.Second
	terminalExecJanitorInterval  = 5 * time.Second
	terminalExecNoSessionMessage = "session not found"
	terminalExecBusyMessage      = "session is busy"
	terminalExecCapacityMessage  = "terminal session capacity exceeded"
	terminalExecNotReadyMessage  = "terminal executor is unavailable"

	// defaultTerminalSessionMaxInflight keeps one command per session, matching
	// the behaviour before per-session concurrency became configurable.
	defaultTerminalSessionMaxInflight = 1
)

type terminalSession struct {
	workerbase.SessionState
	volumeKey, volumeLease string
	cleanupMu              sync.Mutex
	sessionID              string
	containerName          string
	containerIP            string
	leaseExpiresAt         time.Time
	leaseTimer             *time.Timer
	proxyCtx               context.Context
	proxyCancel            context.CancelFunc
}

type terminalSessionManagerConfig struct {
	WorkerID         string
	LeaseMinSec      int
	LeaseMaxSec      int
	LeaseDefaultSec  int
	OutputLimitBytes int
	ExportMaxBytes   int
	DockerImage      string
	MemoryLimit      string
	CPULimit         string
	PidsLimit        int
	DockerNetwork    string
	// SessionMaxInflight caps concurrent commands per session. Defaults to 1,
	// which preserves the original strictly serial behaviour.
	SessionMaxInflight int
	// MaxActiveSessions caps terminal sandbox reservations across all sessions.
	// Zero preserves the existing unlimited behaviour.
	MaxActiveSessions int
	// PreserveOnClose leaves terminal containers running for process restart
	// recovery. Tests and explicit teardown may leave this false.
	PreserveOnClose bool
}

type terminalSessionManager struct {
	workerID        string
	pool            *workerbase.SessionPool[*terminalSession]
	recoveryMu      sync.Mutex
	retiringVolumes map[string]*terminalSession

	lease            workerbase.LeasePolicy
	outputLimitBytes int
	exportMaxBytes   int
	dockerImage      string
	memoryLimit      string
	cpuLimit         string
	pidsLimit        int
	dockerNetwork    string
}

func (m *terminalSessionManager) ActiveSessionCount() int32 {
	if m == nil {
		return 0
	}
	return m.pool.ActiveSessionCount()
}

func newTerminalSessionManager(cfg terminalSessionManagerConfig) *terminalSessionManager {
	outputLimitBytes := cfg.OutputLimitBytes
	if outputLimitBytes <= 0 {
		outputLimitBytes = workerbase.DefaultTerminalOutputLimitBytes
	}
	dockerImage := strings.TrimSpace(cfg.DockerImage)
	if dockerImage == "" {
		dockerImage = config.DefaultTerminalExecDockerImage
	}
	memoryLimit := strings.TrimSpace(cfg.MemoryLimit)
	if memoryLimit == "" {
		memoryLimit = config.DefaultTerminalExecMemoryLimit
	}
	cpuLimit := strings.TrimSpace(cfg.CPULimit)
	if cpuLimit == "" {
		cpuLimit = config.DefaultTerminalExecCPULimit
	}
	pidsLimit := cfg.PidsLimit
	if pidsLimit <= 0 {
		pidsLimit = config.DefaultTerminalExecPidsLimit
	}
	sessionMaxInflight := cfg.SessionMaxInflight
	if sessionMaxInflight <= 0 {
		sessionMaxInflight = defaultTerminalSessionMaxInflight
	}

	manager := &terminalSessionManager{
		workerID:         cfg.WorkerID,
		retiringVolumes:  make(map[string]*terminalSession),
		lease:            workerbase.NewLeasePolicy(cfg.LeaseMinSec, cfg.LeaseMaxSec, cfg.LeaseDefaultSec, 60),
		outputLimitBytes: outputLimitBytes,
		exportMaxBytes:   cfg.ExportMaxBytes,
		dockerImage:      dockerImage,
		memoryLimit:      memoryLimit,
		cpuLimit:         cpuLimit,
		pidsLimit:        pidsLimit,
		dockerNetwork:    strings.TrimSpace(cfg.DockerNetwork),
	}
	manager.pool = workerbase.NewSessionPool(workerbase.SessionPoolConfig[*terminalSession]{
		MaxActiveSessions:  cfg.MaxActiveSessions,
		SessionMaxInflight: sessionMaxInflight,
		PreserveOnClose:    cfg.PreserveOnClose,
		State:              func(s *terminalSession) *workerbase.SessionState { return &s.SessionState },
		OnDestroy: func(s *terminalSession) {
			manager.stopSessionLeaseTimerLocked(s)
			if s.proxyCancel != nil {
				s.proxyCancel()
			}
		},
		OnRetire: func(id string, s *terminalSession) {
			if s.volumeKey != "" {
				manager.retiringVolumes[id] = s
			}
		},
		NeedsEvictCleanup: func(s *terminalSession) bool {
			return s.volumeKey != ""
		},
		Cleanup: manager.cleanupSession,
	})
	manager.pool.StartJanitor(terminalExecJanitorInterval, func() {
		manager.cleanupExpiredSessions()
		manager.releaseUnusedVolumes()
	})
	return manager
}

func (m *terminalSessionManager) Close() {
	if m == nil {
		return
	}
	m.pool.Close()
}

func (m *terminalSessionManager) Execute(ctx context.Context, req workerbase.TerminalExecPayload) (workerbase.TerminalExecResult, error) {
	if m == nil {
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

	if req.VolumeBackend != "" {
		if cfg := getVolumeConfig(); cfg.Dir == "" || cfg.Backend != req.VolumeBackend {
			workerbase.Warnf("volume backend verification failed: configured=%q requested=%q", cfg.Backend, req.VolumeBackend)
			return workerbase.TerminalExecResult{}, workerbase.NewCodedError(volumeproto.CodeUnavailable, "persistent storage is unavailable")
		}
	}
	leaseTarget := time.Now().Add(leaseDuration)

	session, created, err := m.claimSession(strings.TrimSpace(req.SessionID), leaseTarget, req.CreateIfMissing, req.VolumeKey)
	if err != nil {
		return workerbase.TerminalExecResult{}, err
	}

	if err := m.awaitSessionReady(ctx, session, created); err != nil {
		return workerbase.TerminalExecResult{}, err
	}

	execResult := runDockerCommand(ctx, terminalExecDockerExecArgs(session.containerName, command)...)
	if execResult.Err != nil {
		if errors.Is(execResult.Err, context.DeadlineExceeded) || errors.Is(execResult.Err, context.Canceled) {
			m.pool.ReleaseAndDestroy(session.sessionID)
			return workerbase.TerminalExecResult{}, execResult.Err
		}
		m.pool.Release(session.sessionID, nil)
		return workerbase.TerminalExecResult{}, fmt.Errorf("docker exec failed: %w", execResult.Err)
	}

	if isNoSuchContainerMessage(execResult.Stderr) {
		m.pool.ReleaseAndDestroy(session.sessionID)
		return workerbase.TerminalExecResult{}, workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
	}

	stdout, stdoutTruncated := workerbase.TruncateByBytes(execResult.Stdout, m.outputLimitBytes)
	stderr, stderrTruncated := workerbase.TruncateByBytes(execResult.Stderr, m.outputLimitBytes)
	var leaseExpiresAt time.Time
	ok := m.pool.Release(session.sessionID, func(s *terminalSession) {
		leaseExpiresAt = s.leaseExpiresAt
	})
	if !ok {
		return workerbase.TerminalExecResult{}, workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
	}

	return workerbase.TerminalExecResult{
		SessionID:          session.sessionID,
		Created:            created,
		Stdout:             stdout,
		Stderr:             stderr,
		ExitCode:           execResult.ExitCode,
		StdoutTruncated:    stdoutTruncated,
		StderrTruncated:    stderrTruncated,
		LeaseExpiresUnixMS: leaseExpiresAt.UnixMilli(),
	}, nil
}

func (m *terminalSessionManager) RenewLease(_ context.Context, req workerbase.TerminalLeaseRenewPayload) (workerbase.TerminalLeaseRenewResult, error) {
	if m == nil {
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
	defer m.pool.Unlock()
	if m.pool.ClosedLocked() {
		return workerbase.TerminalLeaseRenewResult{}, workerbase.NewCodedError("execution_failed", terminalExecNotReadyMessage)
	}
	session, ok := m.pool.GetLocked(sessionID)
	if !ok || session == nil || session.Destroying || !session.leaseExpiresAt.After(now) {
		return workerbase.TerminalLeaseRenewResult{}, workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
	}
	if session.leaseExpiresAt.Before(leaseTarget) {
		session.leaseExpiresAt = leaseTarget
		m.scheduleSessionLeaseTimerLocked(session)
	}
	return workerbase.TerminalLeaseRenewResult{
		SessionID:          sessionID,
		LeaseExpiresUnixMS: session.leaseExpiresAt.UnixMilli(),
	}, nil
}

func (m *terminalSessionManager) createAndStartContainer(ctx context.Context, session *terminalSession) (string, error) {
	containerName := session.containerName
	var volumeArgs []string
	if session.volumeKey != "" {
		path, err := m.acquireVolume(ctx, session)
		if err != nil {
			workerbase.Warnf("volume acquisition failed: key=%s err=%v", session.volumeKey, err)
			return "", workerbase.NewCodedError(volumeproto.CodeUnavailable, "persistent volume could not be acquired")
		}
		volumeArgs = []string{
			"--label", volumeKeyLabel + "=" + session.volumeKey,
			"--label", volumeLeaseLabel + "=" + session.volumeLease,
			"--mount", "type=bind,source=" + path + ",target=/workspace",
		}
	}
	args := terminalExecDockerCreateArgs(
		containerName,
		m.dockerImage,
		m.memoryLimit,
		m.cpuLimit,
		m.pidsLimit,
		m.dockerNetwork,
		volumeArgs...,
	)
	createResult := runDockerCommand(ctx, args...)
	if createResult.Err != nil {
		return "", fmt.Errorf("docker create failed: %w", createResult.Err)
	}
	if createResult.ExitCode != 0 {
		return "", fmt.Errorf("docker create failed: %s", dockerCommandFailureMessage("exit code", createResult.ExitCode, createResult.Stderr))
	}

	startResult := runDockerCommand(ctx, terminalExecDockerStartArgs(containerName)...)
	if startResult.Err != nil {
		forceRemoveContainer("terminalExec", containerName, terminalExecCleanupTimeout)
		return "", fmt.Errorf("docker start failed: %w", startResult.Err)
	}
	if startResult.ExitCode != 0 {
		forceRemoveContainer("terminalExec", containerName, terminalExecCleanupTimeout)
		return "", fmt.Errorf("docker start failed: %s", dockerCommandFailureMessage("exit code", startResult.ExitCode, startResult.Stderr))
	}
	if m.dockerNetwork == "" {
		return "", nil
	}
	containerIP, err := inspectTerminalContainerIP(ctx, containerName, m.dockerNetwork)
	if err != nil {
		forceRemoveContainer("terminalExec", containerName, terminalExecCleanupTimeout)
		return "", err
	}
	return containerIP, nil
}

func (m *terminalSessionManager) cleanupExpiredSessions() {
	now := time.Now()
	m.pool.CleanupExpired(func(session *terminalSession, _ *workerbase.SessionState) bool {
		return !session.leaseExpiresAt.After(now)
	})
}

func (m *terminalSessionManager) expireSessionLease(session *terminalSession) {
	if m == nil || session == nil {
		return
	}

	now := time.Now()
	m.pool.Lock()
	current, ok := m.pool.GetLocked(session.sessionID)
	if m.pool.ClosedLocked() || !ok || current != session || session.Destroying {
		m.pool.Unlock()
		return
	}
	if session.leaseExpiresAt.After(now) {
		m.scheduleSessionLeaseTimerLocked(session)
		m.pool.Unlock()
		return
	}
	m.pool.MarkDestroyingLocked(session)
	m.pool.RetireLocked(session.sessionID, session)
	m.pool.AddCleanup()
	m.pool.Unlock()

	m.pool.RunCleanup(session)
}

func (m *terminalSessionManager) scheduleSessionLeaseTimerLocked(session *terminalSession) {
	if m == nil || session == nil || m.pool.ClosedLocked() || session.Destroying {
		return
	}
	if session.leaseTimer != nil {
		session.leaseTimer.Stop()
	}
	delay := time.Until(session.leaseExpiresAt)
	if delay < 0 {
		delay = 0
	}
	session.leaseTimer = time.AfterFunc(delay, func() {
		m.expireSessionLease(session)
	})
}

func (m *terminalSessionManager) stopSessionLeaseTimerLocked(session *terminalSession) {
	if session == nil || session.leaseTimer == nil {
		return
	}
	session.leaseTimer.Stop()
	session.leaseTimer = nil
}

type terminalProxyTarget struct {
	IP             string
	SessionContext context.Context
}

var errTerminalProxySessionNotFound = errors.New("proxy session not found")

func (m *terminalSessionManager) ResolveProxyTarget(ctx context.Context, sessionID string, now time.Time) (terminalProxyTarget, error) {
	if m == nil {
		return terminalProxyTarget{}, errTerminalProxySessionNotFound
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return terminalProxyTarget{}, errTerminalProxySessionNotFound
	}
	if ctx == nil {
		ctx = context.Background()
	}

	m.pool.Lock()
	session, ok := m.pool.GetLocked(sessionID)
	if !ok || session == nil || session.Destroying {
		m.pool.Unlock()
		return terminalProxyTarget{}, errTerminalProxySessionNotFound
	}
	ready := session.Ready
	m.pool.Unlock()

	select {
	case <-ctx.Done():
		return terminalProxyTarget{}, ctx.Err()
	case <-ready:
	}

	if now.IsZero() {
		now = time.Now()
	}
	m.pool.Lock()
	current, ok := m.pool.GetLocked(sessionID)
	if !ok || current != session || session.Destroying || session.InitErr != nil {
		m.pool.Unlock()
		return terminalProxyTarget{}, errTerminalProxySessionNotFound
	}
	if !session.leaseExpiresAt.After(now) {
		m.pool.MarkDestroyingLocked(session)
		m.pool.RetireLocked(session.sessionID, session)
		m.pool.AddCleanup()
		m.pool.Unlock()
		go m.pool.RunCleanup(session)
		return terminalProxyTarget{}, errTerminalProxySessionNotFound
	}
	address, err := netip.ParseAddr(strings.TrimSpace(session.containerIP))
	if err != nil || address.IsUnspecified() {
		m.pool.Unlock()
		return terminalProxyTarget{}, errTerminalProxySessionNotFound
	}
	sessionContext := session.proxyCtx
	if sessionContext == nil {
		sessionContext = context.Background()
	}
	target := terminalProxyTarget{
		IP:             address.Unmap().String(),
		SessionContext: sessionContext,
	}
	m.pool.Unlock()
	return target, nil
}

func inspectTerminalContainerIP(ctx context.Context, containerName string, dockerNetwork string) (string, error) {
	inspectCtx, cancel := context.WithTimeout(ctx, terminalExecInspectTimeout)
	defer cancel()
	result := runDockerCommand(inspectCtx, terminalExecDockerInspectIPArgs(containerName, dockerNetwork)...)
	if result.Err != nil {
		return "", fmt.Errorf("docker inspect proxy target failed: %w", result.Err)
	}
	if result.ExitCode != 0 {
		return "", fmt.Errorf("docker inspect proxy target failed: %s", dockerCommandFailureMessage("exit code", result.ExitCode, result.Stderr))
	}
	address, err := netip.ParseAddr(strings.TrimSpace(result.Stdout))
	if err != nil {
		return "", errors.New("docker inspect returned an invalid proxy target IP")
	}
	address = address.Unmap()
	if !address.IsGlobalUnicast() {
		return "", errors.New("docker inspect returned an invalid proxy target IP")
	}
	return address.String(), nil
}

func terminalExecDockerInspectIPArgs(containerName string, dockerNetwork string) []string {
	format := `{{with index .NetworkSettings.Networks "` + strings.TrimSpace(dockerNetwork) + `"}}{{.IPAddress}}{{end}}`
	return []string{"inspect", "--format", format, containerName}
}

// claimSession reserves one inflight slot, creating the session when needed.
// An empty sessionID always allocates a new session.
func (m *terminalSessionManager) claimSession(
	sessionID string,
	leaseTarget time.Time,
	createIfMissing bool,
	volumeKey string,
) (*terminalSession, bool, error) {
	m.pool.Lock()
	defer m.pool.Unlock()

	if m.pool.ClosedLocked() {
		return nil, false, workerbase.NewCodedError("execution_failed", terminalExecNotReadyMessage)
	}

	if volumeKey != "" && !volumeproto.IsValidKey(volumeKey) {
		return nil, false, workerbase.NewCodedError(workerbase.CodeInvalidPayload, "invalid volume_key")
	}
	if sessionID == "" {
		sessionID = uuidv4.NewString()
		createIfMissing = true
	}

	if m.retiringVolumes[sessionID] != nil {
		return nil, false, workerbase.NewCodedError(workerbase.CodeSessionBusy, "volume release pending")
	}
	existing, ok := m.pool.GetLocked(sessionID)
	if ok && existing != nil && !existing.Destroying {
		if volumeKey != "" && existing.volumeKey != volumeKey {
			return nil, false, workerbase.NewCodedError(workerbase.CodeInvalidPayload, "session volume mismatch")
		}
		if existing.Inflight >= m.pool.SessionMaxInflight() {
			return nil, false, workerbase.NewCodedError(workerbase.CodeSessionBusy, terminalExecBusyMessage)
		}
		existing.Inflight++
		if existing.leaseExpiresAt.Before(leaseTarget) {
			existing.leaseExpiresAt = leaseTarget
			m.scheduleSessionLeaseTimerLocked(existing)
		}
		return existing, false, nil
	}

	// Sessions pending destruction still own their id, so they are reported as
	// missing rather than being silently replaced.
	if !createIfMissing || (ok && existing != nil && existing.Destroying) {
		return nil, false, workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
	}

	session, err := m.newSessionLocked(sessionID, leaseTarget)
	if session != nil {
		session.volumeKey = volumeKey
	}
	return session, true, err
}

func (m *terminalSessionManager) newSessionLocked(sessionID string, leaseTarget time.Time) (*terminalSession, error) {
	if !m.pool.CapacityAvailableLocked() {
		return nil, workerbase.NewCodedError(
			workerbase.CodeSessionCapacityExceeded,
			terminalExecCapacityMessage,
		)
	}

	proxyCtx, proxyCancel := context.WithCancel(context.Background())
	session := &terminalSession{
		SessionState: workerbase.SessionState{
			Inflight: 1,
			Ready:    make(chan struct{}),
		},
		sessionID:      sessionID,
		containerName:  terminalSessionResourceName(sessionID),
		leaseExpiresAt: leaseTarget,
		proxyCtx:       proxyCtx,
		proxyCancel:    proxyCancel,
	}
	m.pool.PutLocked(sessionID, session)
	m.pool.ReserveCapacityLocked(session)
	m.scheduleSessionLeaseTimerLocked(session)
	m.pool.AddCreate()
	return session, nil
}

// awaitSessionReady gates command execution on container creation. The creating
// caller performs the work and publishes the outcome; everyone else blocks until
// the container exists, so no command runs against a half-built session.
func (m *terminalSessionManager) awaitSessionReady(ctx context.Context, session *terminalSession, created bool) error {
	if created {
		defer m.pool.DoneCreate()
		containerIP, err := m.createAndStartContainer(ctx, session)
		m.pool.Lock()
		session.containerIP = containerIP
		session.InitErr = err
		m.pool.Unlock()
		close(session.Ready)
		if err != nil {
			m.pool.ReleaseAndDestroy(session.sessionID)
			return err
		}

		if !m.sessionIsActive(session) {
			m.cleanupInactiveCreatedSession(session)
			return workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
		}
		return nil
	}

	select {
	case <-session.Ready:
	case <-ctx.Done():
		m.pool.Release(session.sessionID, nil)
		return ctx.Err()
	}

	// Safe without the lock: InitErr is written before Ready is closed.
	if session.InitErr != nil {
		m.pool.Release(session.sessionID, nil)
		return session.InitErr
	}
	if !m.ensureActiveOrRelease(session) {
		return workerbase.NewCodedError(workerbase.CodeSessionNotFound, terminalExecNoSessionMessage)
	}
	return nil
}

func (m *terminalSessionManager) ensureActiveOrRelease(session *terminalSession) bool {
	if m == nil || session == nil {
		return false
	}
	m.pool.Lock()
	current, ok := m.pool.GetLocked(session.sessionID)
	if ok && current == session && !session.Destroying && !m.pool.ClosedLocked() {
		m.pool.Unlock()
		return true
	}
	retired := false
	if ok && current == session {
		if session.Inflight > 0 {
			session.Inflight--
		}
		if session.Destroying && session.Inflight == 0 {
			m.pool.RetireLocked(session.sessionID, session)
			m.pool.AddCleanup()
			retired = true
		}
	} else if session.Inflight > 0 {
		session.Inflight--
	}
	m.pool.Unlock()
	if retired {
		m.pool.RunCleanup(session)
	}
	return false
}

func (m *terminalSessionManager) cleanupInactiveCreatedSession(session *terminalSession) {
	if m == nil || session == nil {
		return
	}
	m.pool.Lock()
	current, owned := m.pool.GetLocked(session.sessionID)
	owned = owned && current == session
	if owned {
		m.pool.MarkDestroyingLocked(session)
		m.pool.RetireLocked(session.sessionID, session)
	}
	m.pool.Unlock()

	if owned {
		m.cleanupSession(session)
		return
	}
	// An expiry cleanup may have run before docker create completed.
	if session.volumeKey == "" {
		forceRemoveContainer("terminalExec", session.containerName, terminalExecCleanupTimeout)
	}
}

func (m *terminalSessionManager) sessionIsActive(session *terminalSession) bool {
	if m == nil || session == nil {
		return false
	}
	m.pool.Lock()
	defer m.pool.Unlock()
	current, ok := m.pool.GetLocked(session.sessionID)
	return ok && current == session && !session.Destroying && !m.pool.ClosedLocked()
}

func (m *terminalSessionManager) cleanupSession(session *terminalSession) {
	if session == nil {
		return
	}
	if session.proxyCancel != nil {
		session.proxyCancel()
	}
	if session.volumeKey != "" {
		if session.Ready != nil {
			<-session.Ready
		}
		session.cleanupMu.Lock()
		defer session.cleanupMu.Unlock()
		m.pool.Lock()
		reserved := session.CapacityReserved
		m.pool.Unlock()
		if !reserved {
			return
		}
	}
	removed := forceRemoveContainer("terminalExec", session.containerName, terminalExecCleanupTimeout)
	if session.volumeLease != "" && (!removed || !releaseUnusedVolume(session.volumeLease)) {
		return
	}
	m.releaseCapacityReservation(session)
}

func (m *terminalSessionManager) releaseCapacityReservation(session *terminalSession) {
	if session == nil {
		return
	}
	m.pool.Lock()
	defer m.pool.Unlock()
	if !session.CapacityReserved {
		return
	}
	delete(m.retiringVolumes, session.sessionID)
	m.pool.ReleaseReservationLocked(session)
}

func terminalExecDockerCreateArgs(containerName, dockerImage, memoryLimit, cpuLimit string, pidsLimit int, dockerNetwork string, extraFlags ...string) []string {
	sessionHash := strings.TrimPrefix(strings.TrimSpace(containerName), terminalExecContainerPrefix)
	args := []string{
		"create",
		"--name", containerName,
		"--label", pythonExecManagedLabel,
		"--label", terminalExecCapabilityLabel,
		"--label", pythonExecRuntimeLabel,
		"--label", terminalExecSessionLabelKey + "=" + sessionHash,
		"--label", terminalExecSchemaLabelKey + "=" + terminalExecSchemaVersion,
		"--memory", memoryLimit,
		"--cpus", cpuLimit,
		"--pids-limit", strconv.Itoa(pidsLimit),
	}
	if network := strings.TrimSpace(dockerNetwork); network != "" {
		args = append(args, "--network", network)
	}
	args = append(args, extraFlags...)
	return append(args,
		dockerImage,
		"sh",
		"-lc",
		terminalExecIdleCommand,
	)
}

func terminalExecDockerStartArgs(containerName string) []string {
	return []string{"start", containerName}
}

func terminalExecDockerExecArgs(containerName string, command string) []string {
	return []string{"exec", containerName, "sh", "-lc", command}
}

func terminalSessionResourceName(sessionID string) string {
	return terminalExecContainerPrefix + workerbase.SessionIDHash(sessionID)
}
