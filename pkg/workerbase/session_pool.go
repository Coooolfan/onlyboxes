package workerbase

import (
	"strings"
	"sync"
	"time"
)

// SessionState tracks the lifecycle fields shared by pooled terminal sessions.
type SessionState struct {
	Inflight         int
	Destroying       bool
	CapacityReserved bool
	Ready            chan struct{}
	InitErr          error
}

type SessionPoolConfig[T any] struct {
	MaxActiveSessions  int
	SessionMaxInflight int
	PreserveOnClose    bool
	State              func(T) *SessionState
	OnDestroy          func(T)
	OnRetire           func(string, T)
	NeedsEvictCleanup  func(T) bool
	Cleanup            func(T)
}

// SessionPool manages the shared concurrency, capacity reservation, retirement,
// eviction, janitor, and shutdown lifecycle for terminal session managers.
type SessionPool[T any] struct {
	mu                        sync.Mutex
	sessions                  map[string]T
	closed                    bool
	maxActiveSessions         int
	sessionMaxInflight        int
	activeSessionReservations int
	preserveOnClose           bool

	state             func(T) *SessionState
	onDestroy         func(T)
	onRetire          func(string, T)
	needsEvictCleanup func(T) bool
	cleanup           func(T)

	stopCh    chan struct{}
	doneCh    chan struct{}
	createWG  sync.WaitGroup
	cleanupWG sync.WaitGroup
	closeOnce sync.Once
}

func NewSessionPool[T any](cfg SessionPoolConfig[T]) *SessionPool[T] {
	return &SessionPool[T]{
		sessions:           make(map[string]T),
		maxActiveSessions:  max(cfg.MaxActiveSessions, 0),
		sessionMaxInflight: max(cfg.SessionMaxInflight, 1),
		preserveOnClose:    cfg.PreserveOnClose,
		state:              cfg.State,
		onDestroy:          cfg.OnDestroy,
		onRetire:           cfg.OnRetire,
		needsEvictCleanup:  cfg.NeedsEvictCleanup,
		cleanup:            cfg.Cleanup,
		stopCh:             make(chan struct{}),
	}
}

func (p *SessionPool[T]) StartJanitor(interval time.Duration, tick func()) {
	if p == nil || interval <= 0 || tick == nil {
		return
	}
	p.mu.Lock()
	if p.closed || p.doneCh != nil {
		p.mu.Unlock()
		return
	}
	doneCh := make(chan struct{})
	p.doneCh = doneCh
	p.mu.Unlock()
	go p.RunJanitor(interval, tick)
}

func (p *SessionPool[T]) RunJanitor(interval time.Duration, tick func()) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	defer close(p.doneCh)
	for {
		select {
		case <-p.stopCh:
			return
		case <-ticker.C:
			tick()
		}
	}
}

func (p *SessionPool[T]) Lock()                   { p.mu.Lock() }
func (p *SessionPool[T]) Unlock()                 { p.mu.Unlock() }
func (p *SessionPool[T]) ClosedLocked() bool      { return p.closed }
func (p *SessionPool[T]) MaxActiveSessions() int  { return p.maxActiveSessions }
func (p *SessionPool[T]) SessionMaxInflight() int { return p.sessionMaxInflight }
func (p *SessionPool[T]) AddCreate()              { p.createWG.Add(1) }
func (p *SessionPool[T]) DoneCreate()             { p.createWG.Done() }
func (p *SessionPool[T]) AddCleanup()             { p.cleanupWG.Add(1) }

func (p *SessionPool[T]) SetPreserveOnClose(preserve bool) {
	p.mu.Lock()
	p.preserveOnClose = preserve
	p.mu.Unlock()
}

func (p *SessionPool[T]) ActiveSessionCount() int32 {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return int32(p.activeSessionReservations)
}

func (p *SessionPool[T]) GetLocked(id string) (T, bool) {
	session, ok := p.sessions[id]
	return session, ok
}

func (p *SessionPool[T]) PutLocked(id string, session T) {
	p.sessions[id] = session
}

func (p *SessionPool[T]) LenLocked() int {
	return len(p.sessions)
}

func (p *SessionPool[T]) ForEachLocked(fn func(id string, session T)) {
	for id, session := range p.sessions {
		fn(id, session)
	}
}

func (p *SessionPool[T]) CapacityAvailableLocked() bool {
	return p.maxActiveSessions <= 0 || p.activeSessionReservations < p.maxActiveSessions
}

func (p *SessionPool[T]) ReserveCapacityLocked(session T) {
	st := p.state(session)
	if st.CapacityReserved {
		return
	}
	st.CapacityReserved = true
	p.activeSessionReservations++
}

func (p *SessionPool[T]) ReleaseReservationLocked(session T) {
	st := p.state(session)
	if !st.CapacityReserved {
		return
	}
	st.CapacityReserved = false
	if p.activeSessionReservations > 0 {
		p.activeSessionReservations--
	}
}

func (p *SessionPool[T]) ReleaseReservation(session T) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ReleaseReservationLocked(session)
}

func (p *SessionPool[T]) MarkDestroyingLocked(session T) {
	p.state(session).Destroying = true
	if p.onDestroy != nil {
		p.onDestroy(session)
	}
}

func (p *SessionPool[T]) RetireLocked(id string, session T) {
	delete(p.sessions, id)
	if p.onRetire != nil {
		p.onRetire(id, session)
	}
}

func (p *SessionPool[T]) RunCleanup(session T) {
	defer p.cleanupWG.Done()
	if p.cleanup != nil {
		p.cleanup(session)
	}
}

func (p *SessionPool[T]) Release(sessionID string, readLocked func(T)) bool {
	return p.release(sessionID, false, readLocked)
}

func (p *SessionPool[T]) ReleaseAndDestroy(sessionID string) {
	p.release(sessionID, true, nil)
}

func (p *SessionPool[T]) release(sessionID string, destroy bool, readLocked func(T)) bool {
	sessionID = strings.TrimSpace(sessionID)
	if p == nil || sessionID == "" {
		return false
	}

	p.mu.Lock()
	session, ok := p.sessions[sessionID]
	if !ok {
		p.mu.Unlock()
		return false
	}
	st := p.state(session)
	if destroy {
		p.MarkDestroyingLocked(session)
	}
	if st.Inflight > 0 {
		st.Inflight--
	}
	if readLocked != nil {
		readLocked(session)
	}
	retired := false
	if st.Destroying && st.Inflight == 0 {
		p.RetireLocked(sessionID, session)
		p.cleanupWG.Add(1)
		retired = true
	}
	p.mu.Unlock()

	if retired {
		p.RunCleanup(session)
	}
	return true
}

func (p *SessionPool[T]) CleanupExpired(shouldExpire func(T, *SessionState) bool) {
	var expired []T
	p.mu.Lock()
	for id, session := range p.sessions {
		st := p.state(session)
		if st.Destroying || !shouldExpire(session, st) {
			continue
		}
		p.MarkDestroyingLocked(session)
		p.RetireLocked(id, session)
		p.cleanupWG.Add(1)
		expired = append(expired, session)
	}
	p.mu.Unlock()

	for _, session := range expired {
		p.RunCleanup(session)
	}
}

func (p *SessionPool[T]) Evict(sessionID string) {
	var toCleanup []T
	p.mu.Lock()
	if session, ok := p.sessions[sessionID]; ok {
		if p.evictLocked(sessionID, session) {
			if p.needsEvictCleanup != nil && p.needsEvictCleanup(session) {
				p.cleanupWG.Add(1)
				toCleanup = append(toCleanup, session)
			} else {
				p.ReleaseReservationLocked(session)
			}
		}
	}
	p.mu.Unlock()
	for _, session := range toCleanup {
		p.RunCleanup(session)
	}
}

func (p *SessionPool[T]) EvictOrphans(keep func(sessionID string, session T) bool) {
	var toCleanup []T
	p.mu.Lock()
	for sessionID, session := range p.sessions {
		if keep != nil && keep(sessionID, session) {
			continue
		}
		if p.evictLocked(sessionID, session) {
			if p.needsEvictCleanup != nil && p.needsEvictCleanup(session) {
				p.cleanupWG.Add(1)
				toCleanup = append(toCleanup, session)
			} else {
				p.ReleaseReservationLocked(session)
			}
		}
	}
	p.mu.Unlock()
	for _, session := range toCleanup {
		p.RunCleanup(session)
	}
}

func (p *SessionPool[T]) evictLocked(sessionID string, session T) bool {
	if p.closed {
		return false
	}
	st := p.state(session)
	if st.Destroying || st.Inflight > 0 || !isSessionReady(st) {
		return false
	}
	p.MarkDestroyingLocked(session)
	p.RetireLocked(sessionID, session)
	return true
}

func isSessionReady(st *SessionState) bool {
	if st.Ready == nil {
		return true
	}
	select {
	case <-st.Ready:
		return true
	default:
		return false
	}
}

func (p *SessionPool[T]) Close() {
	if p == nil {
		return
	}
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		doneCh := p.doneCh
		p.mu.Unlock()
		close(p.stopCh)
		if doneCh != nil {
			<-doneCh
		}
		p.createWG.Wait()

		p.mu.Lock()
		preserve := p.preserveOnClose
		sessions := make([]T, 0, len(p.sessions))
		for _, session := range p.sessions {
			if p.onDestroy != nil {
				p.onDestroy(session)
			}
			sessions = append(sessions, session)
		}
		clear(p.sessions)
		p.mu.Unlock()

		p.cleanupWG.Wait()
		for _, session := range sessions {
			if preserve {
				p.ReleaseReservation(session)
				continue
			}
			if p.cleanup != nil {
				p.cleanup(session)
			}
		}
	})
}
