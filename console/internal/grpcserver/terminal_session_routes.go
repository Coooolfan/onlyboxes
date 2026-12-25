package grpcserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
)

type terminalSessionRouteStore interface {
	GetTerminalSessionRoute(context.Context, string, string) (registry.TerminalSessionRoute, bool, error)
	LoadActiveTerminalSessionRoutes(context.Context, int64) ([]registry.TerminalSessionRoute, error)
	ListActiveTerminalSessionRoutesByOwner(context.Context, string, int64) ([]registry.TerminalSessionRoute, error)
	ListActiveTerminalSessionRoutesByNode(context.Context, string, int64) ([]registry.TerminalSessionRoute, error)
	UpsertConfirmedTerminalSessionRoute(context.Context, registry.TerminalSessionRoute) error
	TouchTerminalSessionRouteLastUsed(context.Context, string, string, string, int64) (bool, error)
	DeleteTerminalSessionRouteByOwnerAndSession(context.Context, string, string) (bool, error)
	DeleteTerminalSessionRoute(context.Context, string, string, string) (bool, error)
	DeleteTerminalSessionRoutes(context.Context, []registry.TerminalSessionRouteRef) error
	DeleteTerminalSessionRoutesByNode(context.Context, string) (int64, error)
	DeleteExpiredTerminalSessionRoutes(context.Context, int64) (int64, error)
}

type routeReservationReleaseResult int

const (
	routeReservationNotOwned routeReservationReleaseResult = iota
	routeReservationStillInUse
	routeReservationRemoved
)

// terminalRouteReservation tracks only an in-flight provisional first dispatch
// (or a conservatively pinned canceled/timed-out first dispatch awaiting an
// authoritative worker lease) before a confirmed route is persisted to SQLite.
type terminalRouteReservation struct {
	NodeID                 string
	ReservationID          uint64
	ConfirmedReservationID uint64
	ProvisionalUses        uint64
	LastUsedUnixMs         int64
	ExpiresAtUnixMs        int64
}

type terminalSessionRoute struct {
	NodeID             string
	LastUsedUnixMs     int64
	LeaseExpiresUnixMs int64
	CreatedAtUnixMs    int64
	RecoveryState      terminalSessionRecoveryState
	ReservationID      uint64
}

const (
	TerminalSessionStatusReady       = "ready"
	TerminalSessionStatusUnavailable = "unavailable"
	TerminalSessionStatusReconciling = "reconciling"
)

// TerminalSessionView is the owner-scoped confirmed terminal session snapshot
// exposed by the session HTTP APIs.
type TerminalSessionView struct {
	AccountID          string
	SessionID          string
	WorkerID           string
	Status             string
	LeaseExpiresUnixMs int64
	LastUsedUnixMs     int64
	CreatedAtUnixMs    int64
}

type terminalSessionRecoveryState uint8

const (
	terminalSessionRecoveryReady terminalSessionRecoveryState = iota
	terminalSessionRecoveryUnavailable
	terminalSessionRecoveryReconciling
)

func (s *RegistryService) terminalSessionRecoveryStateForNode(nodeID string) terminalSessionRecoveryState {
	if s == nil {
		return terminalSessionRecoveryUnavailable
	}
	session := s.getSession(strings.TrimSpace(nodeID))
	if session == nil {
		return terminalSessionRecoveryUnavailable
	}
	if !session.isReady() {
		return terminalSessionRecoveryReconciling
	}
	return terminalSessionRecoveryReady
}

func (s *RegistryService) loadActiveConfirmedRoute(scopedSessionID string, nowUnixMs int64) (registry.TerminalSessionRoute, bool, error) {
	if s == nil || s.terminalRouteStore == nil {
		return registry.TerminalSessionRoute{}, false, nil
	}
	ownerID, externalSessionID, ok := parseScopedTerminalSessionID(scopedSessionID)
	if !ok {
		return registry.TerminalSessionRoute{}, false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), terminalRouteStoreTimeout)
	defer cancel()
	route, found, err := s.terminalRouteStore.GetTerminalSessionRoute(ctx, ownerID, externalSessionID)
	if err != nil || !found {
		return registry.TerminalSessionRoute{}, false, err
	}
	if route.LeaseExpiresUnixMs <= nowUnixMs {
		if _, delErr := s.terminalRouteStore.DeleteTerminalSessionRoute(ctx, ownerID, externalSessionID, route.NodeID); delErr != nil {
			slog.Error("failed to delete expired terminal session route", "node_id", route.NodeID, "error", delErr)
		}
		return registry.TerminalSessionRoute{}, false, nil
	}
	return route, true, nil
}

func (s *RegistryService) touchConfirmedRouteLastUsed(scopedSessionID string, nodeID string, nowUnixMs int64) {
	if s == nil || s.terminalRouteStore == nil {
		return
	}
	ownerID, externalSessionID, ok := parseScopedTerminalSessionID(scopedSessionID)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), terminalRouteStoreTimeout)
	_, err := s.terminalRouteStore.TouchTerminalSessionRouteLastUsed(ctx, ownerID, externalSessionID, nodeID, nowUnixMs)
	cancel()
	if err != nil {
		slog.Warn("failed to update terminal session route last_used", "node_id", nodeID, "error", err)
	}
}

func (s *RegistryService) reserveTerminalSessionRoute(sessionID string, preferredNodeID string, now time.Time) (string, uint64) {
	if s == nil {
		return "", 0
	}
	normalizedSessionID := strings.TrimSpace(sessionID)
	normalizedNodeID := strings.TrimSpace(preferredNodeID)
	if normalizedSessionID == "" || normalizedNodeID == "" {
		return "", 0
	}

	nowUnixMs := routeNowUnixMs(now)
	s.terminalRoutesMu.Lock()
	defer s.terminalRoutesMu.Unlock()

	if existing, exists := s.terminalRouteReservations[normalizedSessionID]; exists {
		if existing.ExpiresAtUnixMs > 0 && existing.ExpiresAtUnixMs <= nowUnixMs {
			delete(s.terminalRouteReservations, normalizedSessionID)
		} else {
			existing.LastUsedUnixMs = nowUnixMs
			if existing.ReservationID != 0 {
				existing.ProvisionalUses++
			}
			s.terminalRouteReservations[normalizedSessionID] = existing
			return existing.NodeID, existing.ReservationID
		}
	}

	if persisted, found, err := s.loadActiveConfirmedRoute(normalizedSessionID, nowUnixMs); err == nil && found {
		s.touchConfirmedRouteLastUsed(normalizedSessionID, persisted.NodeID, nowUnixMs)
		return persisted.NodeID, 0
	}

	s.terminalRouteReservationSeq++
	if s.terminalRouteReservationSeq == 0 {
		s.terminalRouteReservationSeq++
	}
	reservationID := s.terminalRouteReservationSeq
	s.terminalRouteReservations[normalizedSessionID] = terminalRouteReservation{
		NodeID:          normalizedNodeID,
		ReservationID:   reservationID,
		ProvisionalUses: 1,
		LastUsedUnixMs:  nowUnixMs,
	}
	return normalizedNodeID, reservationID
}

// claimTerminalSessionRoute refreshes a confirmed route in SQLite or joins an
// active provisional reservation when the first dispatch has not completed yet.
func (s *RegistryService) claimTerminalSessionRoute(sessionID string, now time.Time) (string, uint64, bool) {
	if s == nil {
		return "", 0, false
	}
	normalizedSessionID := strings.TrimSpace(sessionID)
	if normalizedSessionID == "" {
		return "", 0, false
	}

	nowUnixMs := routeNowUnixMs(now)
	s.terminalRoutesMu.Lock()
	defer s.terminalRoutesMu.Unlock()

	if res, ok := s.terminalRouteReservations[normalizedSessionID]; ok && strings.TrimSpace(res.NodeID) != "" {
		if res.ExpiresAtUnixMs > 0 && res.ExpiresAtUnixMs <= nowUnixMs {
			delete(s.terminalRouteReservations, normalizedSessionID)
		} else {
			res.LastUsedUnixMs = nowUnixMs
			if res.ReservationID != 0 {
				res.ProvisionalUses++
			}
			s.terminalRouteReservations[normalizedSessionID] = res
			return res.NodeID, res.ReservationID, true
		}
	}

	persisted, found, err := s.loadActiveConfirmedRoute(normalizedSessionID, nowUnixMs)
	if err != nil || !found || strings.TrimSpace(persisted.NodeID) == "" {
		return "", 0, false
	}
	s.touchConfirmedRouteLastUsed(normalizedSessionID, persisted.NodeID, nowUnixMs)
	return persisted.NodeID, 0, true
}

// confirmTerminalSessionRoute pins an in-flight provisional reservation in
// memory until an authoritative worker lease arrives (e.g. after client
// cancel/timeout) without exposing it in SQLite management/proxy views, or
// refreshes last_used on an already-confirmed SQLite route.
func (s *RegistryService) confirmTerminalSessionRoute(
	sessionID string,
	expectedNodeID string,
	reservationID uint64,
	now time.Time,
) bool {
	if s == nil {
		return false
	}
	normalizedSessionID := strings.TrimSpace(sessionID)
	normalizedNodeID := strings.TrimSpace(expectedNodeID)
	if normalizedSessionID == "" || normalizedNodeID == "" {
		return false
	}

	nowUnixMs := routeNowUnixMs(now)
	s.terminalRoutesMu.Lock()
	defer s.terminalRoutesMu.Unlock()

	if res, ok := s.terminalRouteReservations[normalizedSessionID]; ok {
		if res.NodeID != normalizedNodeID || (res.ReservationID != reservationID && res.ConfirmedReservationID != reservationID) {
			return false
		}
		res.LastUsedUnixMs = nowUnixMs
		if reservationID != 0 {
			res.ReservationID = 0
			res.ConfirmedReservationID = reservationID
			res.ProvisionalUses = 0
			if s.terminalRouteTTL > 0 {
				res.ExpiresAtUnixMs = nowUnixMs + s.terminalRouteTTL.Milliseconds()
			}
		}
		s.terminalRouteReservations[normalizedSessionID] = res
		return true
	}

	if reservationID != 0 {
		return false
	}
	persisted, found, err := s.loadActiveConfirmedRoute(normalizedSessionID, nowUnixMs)
	if err != nil || !found || persisted.NodeID != normalizedNodeID {
		return false
	}
	s.touchConfirmedRouteLastUsed(normalizedSessionID, normalizedNodeID, nowUnixMs)
	return true
}

func (s *RegistryService) commitConfirmedTerminalSessionRoute(
	sessionID string,
	expectedNodeID string,
	reservationID uint64,
	leaseExpiresUnixMs int64,
	now time.Time,
) (bool, error) {
	if s == nil || leaseExpiresUnixMs <= 0 {
		return false, errors.New("terminal session result is missing a valid lease")
	}
	normalizedSessionID := strings.TrimSpace(sessionID)
	normalizedNodeID := strings.TrimSpace(expectedNodeID)
	if normalizedSessionID == "" || normalizedNodeID == "" {
		return false, errors.New("terminal session route identity is required")
	}
	nowUnixMs := routeNowUnixMs(now)

	s.terminalRoutesMu.Lock()
	defer s.terminalRoutesMu.Unlock()

	if reservationID != 0 {
		res, ok := s.terminalRouteReservations[normalizedSessionID]
		if ok {
			if res.NodeID != normalizedNodeID || (res.ReservationID != reservationID && res.ConfirmedReservationID != reservationID) {
				return false, nil
			}
		} else {
			// Concurrent request sharing the same reservation already committed it.
			persisted, found, err := s.loadActiveConfirmedRoute(normalizedSessionID, nowUnixMs)
			if err != nil {
				return false, fmt.Errorf("lookup terminal session route: %w", err)
			}
			if !found || persisted.NodeID != normalizedNodeID {
				return false, nil
			}
		}
	}

	if s.terminalRouteStore != nil {
		ownerID, externalSessionID, ok := parseScopedTerminalSessionID(normalizedSessionID)
		if !ok {
			return false, errors.New("terminal session route identity is invalid")
		}
		ctx, cancel := context.WithTimeout(context.Background(), terminalRouteStoreTimeout)
		err := s.terminalRouteStore.UpsertConfirmedTerminalSessionRoute(ctx, registry.TerminalSessionRoute{
			OwnerID:            ownerID,
			SessionID:          externalSessionID,
			NodeID:             normalizedNodeID,
			LeaseExpiresUnixMs: leaseExpiresUnixMs,
			LastUsedUnixMs:     nowUnixMs,
			CreatedAtUnixMs:    nowUnixMs,
			UpdatedAtUnixMs:    nowUnixMs,
		})
		cancel()
		if err != nil {
			if errors.Is(err, registry.ErrTerminalSessionRouteNodeConflict) {
				return false, nil
			}
			return false, fmt.Errorf("persist terminal session route: %w", err)
		}
	}
	delete(s.terminalRouteReservations, normalizedSessionID)
	return true, nil
}

func (s *RegistryService) terminalSessionRouteSnapshot(sessionID string, now time.Time) (terminalSessionRoute, bool) {
	if s == nil {
		return terminalSessionRoute{}, false
	}
	normalizedSessionID := strings.TrimSpace(sessionID)
	if normalizedSessionID == "" {
		return terminalSessionRoute{}, false
	}
	nowUnixMs := routeNowUnixMs(now)

	s.terminalRoutesMu.Lock()
	defer s.terminalRoutesMu.Unlock()

	if res, ok := s.terminalRouteReservations[normalizedSessionID]; ok {
		if res.ExpiresAtUnixMs > 0 && res.ExpiresAtUnixMs <= nowUnixMs {
			delete(s.terminalRouteReservations, normalizedSessionID)
		} else {
			return terminalSessionRoute{
				NodeID:         res.NodeID,
				LastUsedUnixMs: res.LastUsedUnixMs,
				RecoveryState:  s.terminalSessionRecoveryStateForNode(res.NodeID),
				ReservationID:  res.ReservationID,
			}, true
		}
	}

	persisted, found, err := s.loadActiveConfirmedRoute(normalizedSessionID, nowUnixMs)
	if err != nil || !found {
		return terminalSessionRoute{}, false
	}
	return terminalSessionRoute{
		NodeID:             persisted.NodeID,
		LastUsedUnixMs:     persisted.LastUsedUnixMs,
		LeaseExpiresUnixMs: persisted.LeaseExpiresUnixMs,
		CreatedAtUnixMs:    persisted.CreatedAtUnixMs,
		RecoveryState:      s.terminalSessionRecoveryStateForNode(persisted.NodeID),
	}, true
}

func (s *RegistryService) beginTerminalSessionRecoveryWithError(nodeID string, now time.Time) ([]*registryv1.TerminalSessionRecoveryCandidate, error) {
	if s == nil || s.terminalRouteStore == nil {
		return nil, nil
	}
	normalizedNodeID := strings.TrimSpace(nodeID)
	if normalizedNodeID == "" {
		return nil, nil
	}
	nowUnixMs := routeNowUnixMs(now)

	s.terminalRoutesMu.Lock()
	defer s.terminalRoutesMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), terminalRouteStoreTimeout)
	defer cancel()
	if _, err := s.terminalRouteStore.DeleteExpiredTerminalSessionRoutes(ctx, nowUnixMs); err != nil {
		return nil, fmt.Errorf("delete expired recovery candidates: %w", err)
	}
	persisted, err := s.terminalRouteStore.ListActiveTerminalSessionRoutesByNode(ctx, normalizedNodeID, nowUnixMs)
	if err != nil {
		return nil, fmt.Errorf("load recovery candidates: %w", err)
	}

	candidates := make([]*registryv1.TerminalSessionRecoveryCandidate, 0, len(persisted))
	for _, route := range persisted {
		scopedID := scopeTerminalSessionID(route.OwnerID, route.SessionID)
		if _, reserved := s.terminalRouteReservations[scopedID]; reserved {
			continue
		}
		candidates = append(candidates, &registryv1.TerminalSessionRecoveryCandidate{
			SessionId:          scopedID,
			LeaseExpiresUnixMs: route.LeaseExpiresUnixMs,
		})
	}
	slices.SortFunc(candidates, func(a, b *registryv1.TerminalSessionRecoveryCandidate) int {
		return cmp.Compare(a.GetSessionId(), b.GetSessionId())
	})
	return candidates, nil
}

func (s *RegistryService) applyTerminalSessionRecoveryReport(session *activeSession, report *registryv1.TerminalSessionRecoveryReport, now time.Time) error {
	if s == nil || session == nil || report == nil {
		return nil
	}
	candidates := session.recoveryCandidateSnapshot()
	results := make(map[string]registryv1.TerminalSessionRecoveryResult_Status, len(report.GetResults()))
	for _, result := range report.GetResults() {
		if result == nil {
			continue
		}
		sessionID := strings.TrimSpace(result.GetSessionId())
		if _, ok := candidates[sessionID]; !ok {
			return errors.New("recovery result is not a candidate")
		}
		if _, duplicate := results[sessionID]; duplicate {
			return errors.New("duplicate recovery result")
		}
		status := result.GetStatus()
		if status != registryv1.TerminalSessionRecoveryResult_RECOVERED && status != registryv1.TerminalSessionRecoveryResult_MISSING && status != registryv1.TerminalSessionRecoveryResult_INVALID {
			return errors.New("invalid recovery status")
		}
		results[sessionID] = status
	}
	if len(results) != len(candidates) {
		return errors.New("recovery report must cover every candidate")
	}

	nowUnixMs := routeNowUnixMs(now)
	recovered := 0
	failures := 0

	s.terminalRoutesMu.Lock()
	if s.terminalRouteStore != nil {
		ctx, cancel := context.WithTimeout(context.Background(), terminalRouteStoreTimeout)
		deleteRefs := make([]registry.TerminalSessionRouteRef, 0)
		touchRefs := make([]registry.TerminalSessionRouteRef, 0)

		for scopedSessionID, leaseExpiresUnixMs := range candidates {
			ownerID, externalSessionID, valid := parseScopedTerminalSessionID(scopedSessionID)
			if !valid {
				continue
			}
			route, found, err := s.terminalRouteStore.GetTerminalSessionRoute(ctx, ownerID, externalSessionID)
			if err != nil {
				cancel()
				s.terminalRoutesMu.Unlock()
				return fmt.Errorf("lookup recovery candidate: %w", err)
			}
			if !found {
				continue
			}
			if route.NodeID != session.nodeID {
				cancel()
				s.terminalRoutesMu.Unlock()
				return errors.New("recovery candidate no longer belongs to worker")
			}
			if results[scopedSessionID] != registryv1.TerminalSessionRecoveryResult_RECOVERED || (leaseExpiresUnixMs > 0 && leaseExpiresUnixMs <= nowUnixMs) {
				deleteRefs = append(deleteRefs, registry.TerminalSessionRouteRef{
					OwnerID:   ownerID,
					SessionID: externalSessionID,
					NodeID:    session.nodeID,
				})
				failures++
			} else {
				touchRefs = append(touchRefs, registry.TerminalSessionRouteRef{
					OwnerID:   ownerID,
					SessionID: externalSessionID,
					NodeID:    session.nodeID,
				})
				recovered++
			}
		}

		if len(deleteRefs) > 0 {
			if err := s.terminalRouteStore.DeleteTerminalSessionRoutes(ctx, deleteRefs); err != nil {
				cancel()
				s.terminalRoutesMu.Unlock()
				return fmt.Errorf("persist terminal session recovery report: %w", err)
			}
		}
		for _, ref := range touchRefs {
			_, _ = s.terminalRouteStore.TouchTerminalSessionRouteLastUsed(ctx, ref.OwnerID, ref.SessionID, ref.NodeID, nowUnixMs)
		}
		cancel()
	}
	s.terminalRoutesMu.Unlock()

	session.setRecoveryResults(results)
	slog.Info(
		"terminal session recovery metrics",
		"executor_kind", session.executorKind,
		"recovery_duration_ms", now.Sub(session.connectedAt).Milliseconds(),
		"recovered_session_count", recovered,
		"recovery_failures", failures,
	)
	return nil
}

// clearTerminalSessionRouteReservation releases one provisional dispatch. The
// reservation is removed only after every dispatch sharing it has failed.
func (s *RegistryService) clearTerminalSessionRouteReservation(sessionID string, expectedNodeID string, reservationID uint64) routeReservationReleaseResult {
	if s == nil || reservationID == 0 {
		return routeReservationNotOwned
	}
	normalizedSessionID := strings.TrimSpace(sessionID)
	normalizedNodeID := strings.TrimSpace(expectedNodeID)
	if normalizedSessionID == "" || normalizedNodeID == "" {
		return routeReservationNotOwned
	}

	s.terminalRoutesMu.Lock()
	defer s.terminalRoutesMu.Unlock()

	res, ok := s.terminalRouteReservations[normalizedSessionID]
	if !ok || res.NodeID != normalizedNodeID || res.ReservationID != reservationID {
		return routeReservationNotOwned
	}
	if res.ProvisionalUses > 1 {
		res.ProvisionalUses--
		s.terminalRouteReservations[normalizedSessionID] = res
		return routeReservationStillInUse
	}
	delete(s.terminalRouteReservations, normalizedSessionID)
	return routeReservationRemoved
}

func (s *RegistryService) clearTerminalRouteReservationsByNode(nodeID string) {
	if s == nil {
		return
	}
	normalizedNodeID := strings.TrimSpace(nodeID)
	if normalizedNodeID == "" {
		return
	}
	s.terminalRoutesMu.Lock()
	defer s.terminalRoutesMu.Unlock()
	for scopedSessionID, res := range s.terminalRouteReservations {
		if res.NodeID == normalizedNodeID {
			delete(s.terminalRouteReservations, scopedSessionID)
		}
	}
}

func (s *RegistryService) clearTerminalSessionRoute(sessionID string, expectedNodeID string) error {
	if s == nil {
		return nil
	}
	normalizedSessionID := strings.TrimSpace(sessionID)
	if normalizedSessionID == "" {
		return nil
	}
	normalizedExpectedNodeID := strings.TrimSpace(expectedNodeID)

	s.terminalRoutesMu.Lock()
	defer s.terminalRoutesMu.Unlock()

	if res, ok := s.terminalRouteReservations[normalizedSessionID]; ok {
		if normalizedExpectedNodeID == "" || res.NodeID == normalizedExpectedNodeID {
			delete(s.terminalRouteReservations, normalizedSessionID)
		}
	}

	if s.terminalRouteStore != nil {
		if ownerID, externalSessionID, valid := parseScopedTerminalSessionID(normalizedSessionID); valid {
			ctx, cancel := context.WithTimeout(context.Background(), terminalRouteStoreTimeout)
			var err error
			if normalizedExpectedNodeID != "" {
				_, err = s.terminalRouteStore.DeleteTerminalSessionRoute(ctx, ownerID, externalSessionID, normalizedExpectedNodeID)
			} else {
				_, err = s.terminalRouteStore.DeleteTerminalSessionRouteByOwnerAndSession(ctx, ownerID, externalSessionID)
			}
			cancel()
			if err != nil {
				return fmt.Errorf("delete terminal session route: %w", err)
			}
		}
	}
	return nil
}

func (s *RegistryService) deleteTerminalSessionRoutesByNode(nodeID string) (int, error) {
	if s == nil {
		return 0, nil
	}
	normalizedNodeID := strings.TrimSpace(nodeID)
	if normalizedNodeID == "" {
		return 0, nil
	}
	s.terminalRoutesMu.Lock()
	defer s.terminalRoutesMu.Unlock()

	var removed int64
	if s.terminalRouteStore != nil {
		ctx, cancel := context.WithTimeout(context.Background(), terminalRouteStoreTimeout)
		var err error
		removed, err = s.terminalRouteStore.DeleteTerminalSessionRoutesByNode(ctx, normalizedNodeID)
		cancel()
		if err != nil {
			return 0, fmt.Errorf("delete terminal session routes for worker: %w", err)
		}
	}
	for scopedSessionID, res := range s.terminalRouteReservations {
		if res.NodeID == normalizedNodeID {
			delete(s.terminalRouteReservations, scopedSessionID)
		}
	}
	return int(removed), nil
}

// PruneExpiredTerminalSessionRoutes removes terminal routes whose lease has expired.
func (s *RegistryService) PruneExpiredTerminalSessionRoutes(now time.Time) int {
	if s == nil || s.terminalRouteStore == nil {
		return 0
	}
	nowUnixMs := routeNowUnixMs(now)
	ctx, cancel := context.WithTimeout(context.Background(), terminalRouteStoreTimeout)
	removed, err := s.terminalRouteStore.DeleteExpiredTerminalSessionRoutes(ctx, nowUnixMs)
	cancel()
	if err != nil {
		slog.Error("failed to prune persisted terminal session routes", "error", err)
		return 0
	}
	return int(removed)
}

func (s *RegistryService) maybePruneTerminalSessionRoutes(now time.Time) {
	if s == nil {
		return
	}
	nowUnixMs := routeNowUnixMs(now)
	minIntervalMs := terminalRoutePruneMinInterval.Milliseconds()

	for {
		last := s.lastTerminalRoutePruneUnixMs.Load()
		if last > 0 && nowUnixMs-last < minIntervalMs {
			return
		}
		if s.lastTerminalRoutePruneUnixMs.CompareAndSwap(last, nowUnixMs) {
			break
		}
	}
	s.PruneExpiredTerminalSessionRoutes(now)
}

func routeNowUnixMs(now time.Time) int64 {
	if now.IsZero() {
		return time.Now().UnixMilli()
	}
	return now.UnixMilli()
}

func terminalSessionStatusName(state terminalSessionRecoveryState) string {
	switch state {
	case terminalSessionRecoveryUnavailable:
		return TerminalSessionStatusUnavailable
	case terminalSessionRecoveryReconciling:
		return TerminalSessionStatusReconciling
	default:
		return TerminalSessionStatusReady
	}
}

func (s *RegistryService) terminalSessionViewFromPersisted(route registry.TerminalSessionRoute) TerminalSessionView {
	createdAtUnixMs := route.CreatedAtUnixMs
	if createdAtUnixMs <= 0 {
		createdAtUnixMs = route.LastUsedUnixMs
	}
	return TerminalSessionView{
		AccountID:          route.OwnerID,
		SessionID:          route.SessionID,
		WorkerID:           route.NodeID,
		Status:             terminalSessionStatusName(s.terminalSessionRecoveryStateForNode(route.NodeID)),
		LeaseExpiresUnixMs: route.LeaseExpiresUnixMs,
		LastUsedUnixMs:     route.LastUsedUnixMs,
		CreatedAtUnixMs:    createdAtUnixMs,
	}
}

func (s *RegistryService) ListTerminalSessions(ownerID string, now time.Time) []TerminalSessionView {
	if s == nil || s.terminalRouteStore == nil {
		return nil
	}
	normalizedOwnerID := normalizeTaskOwnerID(ownerID)
	s.maybePruneTerminalSessionRoutes(now)
	nowUnixMs := routeNowUnixMs(now)

	ctx, cancel := context.WithTimeout(context.Background(), terminalRouteStoreTimeout)
	var (
		routes []registry.TerminalSessionRoute
		err    error
	)
	if normalizedOwnerID != "" {
		routes, err = s.terminalRouteStore.ListActiveTerminalSessionRoutesByOwner(ctx, normalizedOwnerID, nowUnixMs)
	} else {
		routes, err = s.terminalRouteStore.LoadActiveTerminalSessionRoutes(ctx, nowUnixMs)
	}
	cancel()
	if err != nil {
		slog.Error("failed to list terminal session routes", "owner_id", normalizedOwnerID, "error", err)
		return nil
	}

	views := make([]TerminalSessionView, 0, len(routes))
	for _, route := range routes {
		views = append(views, s.terminalSessionViewFromPersisted(route))
	}
	slices.SortFunc(views, func(a, b TerminalSessionView) int {
		return cmp.Or(
			cmp.Compare(b.CreatedAtUnixMs, a.CreatedAtUnixMs),
			cmp.Compare(a.AccountID, b.AccountID),
			cmp.Compare(a.SessionID, b.SessionID),
		)
	})
	return views
}

func (s *RegistryService) GetTerminalSession(ownerID string, sessionID string, now time.Time) (TerminalSessionView, bool) {
	if s == nil || s.terminalRouteStore == nil {
		return TerminalSessionView{}, false
	}
	normalizedOwnerID := normalizeTaskOwnerID(ownerID)
	normalizedSessionID := strings.TrimSpace(sessionID)
	if normalizedOwnerID == "" || normalizedSessionID == "" {
		return TerminalSessionView{}, false
	}
	scopedSessionID := scopeTerminalSessionID(normalizedOwnerID, normalizedSessionID)
	route, found, err := s.loadActiveConfirmedRoute(scopedSessionID, routeNowUnixMs(now))
	if err != nil || !found {
		return TerminalSessionView{}, false
	}
	return s.terminalSessionViewFromPersisted(route), true
}

func (s *RegistryService) DeleteTerminalSession(ownerID string, sessionID string, now time.Time) (bool, error) {
	if s == nil || s.terminalRouteStore == nil {
		return false, nil
	}
	normalizedOwnerID := normalizeTaskOwnerID(ownerID)
	normalizedSessionID := strings.TrimSpace(sessionID)
	if normalizedOwnerID == "" || normalizedSessionID == "" {
		return false, nil
	}
	scopedSessionID := scopeTerminalSessionID(normalizedOwnerID, normalizedSessionID)
	route, found, err := s.loadActiveConfirmedRoute(scopedSessionID, routeNowUnixMs(now))
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	if err := s.clearTerminalSessionRoute(scopedSessionID, route.NodeID); err != nil {
		return false, err
	}
	return true, nil
}
