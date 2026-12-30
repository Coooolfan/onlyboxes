package grpcserver

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
)

type routeReservationReleaseResult int

const (
	routeReservationNotOwned routeReservationReleaseResult = iota
	routeReservationStillInUse
	routeReservationRemoved
)

// terminalRouteReservation tracks only an in-flight provisional first dispatch
// (or a conservatively pinned canceled/timed-out first dispatch awaiting an
// authoritative worker lease) before a confirmed route is persisted to the database.
type terminalRouteReservation struct {
	NodeID                 string
	ReservationID          uint64
	ConfirmedReservationID uint64
	ProvisionalUses        uint64
	ExpiresAtUnixMs        int64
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
	if session == nil || !session.isActivated() {
		return terminalSessionRecoveryUnavailable
	}
	if !session.isReady() {
		return terminalSessionRecoveryReconciling
	}
	return terminalSessionRecoveryReady
}

func (s *RegistryService) loadActiveConfirmedRoute(scopedSessionID string, nowUnixMs int64) (sqlc.TerminalSessionRoute, bool, error) {
	db := s.persistenceDB()
	if db == nil {
		return sqlc.TerminalSessionRoute{}, false, nil
	}
	ownerID, externalSessionID, ok := parseScopedTerminalSessionID(scopedSessionID)
	if !ok {
		return sqlc.TerminalSessionRoute{}, false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), terminalRouteStoreTimeout)
	defer cancel()
	route, err := db.Queries.GetTerminalSessionRouteByOwnerAndSession(ctx, sqlc.GetTerminalSessionRouteByOwnerAndSessionParams{
		OwnerID:   ownerID,
		SessionID: externalSessionID,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return sqlc.TerminalSessionRoute{}, false, nil
	}
	if err != nil {
		return sqlc.TerminalSessionRoute{}, false, err
	}
	if route.LeaseExpiresUnixMs <= nowUnixMs {
		if _, delErr := db.Queries.DeleteTerminalSessionRouteBySessionAndNode(ctx, sqlc.DeleteTerminalSessionRouteBySessionAndNodeParams{
			OwnerID:   ownerID,
			SessionID: externalSessionID,
			NodeID:    route.NodeID,
		}); delErr != nil {
			slog.Error("failed to delete expired terminal session route", "node_id", route.NodeID, "error", delErr)
		}
		return sqlc.TerminalSessionRoute{}, false, nil
	}
	return route, true, nil
}

func (s *RegistryService) touchConfirmedRouteLastUsed(scopedSessionID string, nodeID string, nowUnixMs int64) {
	db := s.persistenceDB()
	if db == nil {
		return
	}
	ownerID, externalSessionID, ok := parseScopedTerminalSessionID(scopedSessionID)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), terminalRouteStoreTimeout)
	_, err := db.Queries.TouchTerminalSessionRouteLastUsed(ctx, sqlc.TouchTerminalSessionRouteLastUsedParams{
		LastUsedUnixMs:  nowUnixMs,
		UpdatedAtUnixMs: nowUnixMs,
		OwnerID:         ownerID,
		SessionID:       externalSessionID,
		NodeID:          strings.TrimSpace(nodeID),
	})
	cancel()
	if err != nil {
		slog.Warn("failed to update terminal session route last_used", "node_id", nodeID, "error", err)
	}
}

func (s *RegistryService) claimTerminalSessionRouteLocked(normalizedSessionID string, nowUnixMs int64) (string, uint64, bool, error) {
	if res, ok := s.terminalRouteReservations[normalizedSessionID]; ok && strings.TrimSpace(res.NodeID) != "" {
		if res.ExpiresAtUnixMs > 0 && res.ExpiresAtUnixMs <= nowUnixMs {
			delete(s.terminalRouteReservations, normalizedSessionID)
		} else {
			if res.ReservationID != 0 {
				res.ProvisionalUses++
				s.terminalRouteReservations[normalizedSessionID] = res
			}
			return res.NodeID, res.ReservationID, true, nil
		}
	}

	persisted, found, err := s.loadActiveConfirmedRoute(normalizedSessionID, nowUnixMs)
	if err != nil {
		return "", 0, false, fmt.Errorf("lookup terminal session route: %w", err)
	}
	if !found || strings.TrimSpace(persisted.NodeID) == "" {
		return "", 0, false, nil
	}
	s.touchConfirmedRouteLastUsed(normalizedSessionID, persisted.NodeID, nowUnixMs)
	return persisted.NodeID, 0, true, nil
}

func (s *RegistryService) reserveTerminalSessionRoute(sessionID string, preferredNodeID string, now time.Time) (string, uint64, error) {
	if s == nil {
		return "", 0, nil
	}
	normalizedSessionID := strings.TrimSpace(sessionID)
	normalizedNodeID := strings.TrimSpace(preferredNodeID)
	if normalizedSessionID == "" || normalizedNodeID == "" {
		return "", 0, nil
	}

	nowUnixMs := routeNowUnixMs(now)
	s.terminalRoutesMu.Lock()
	defer s.terminalRoutesMu.Unlock()

	nodeID, reservationID, ok, err := s.claimTerminalSessionRouteLocked(normalizedSessionID, nowUnixMs)
	if err != nil {
		return "", 0, err
	}
	if ok {
		return nodeID, reservationID, nil
	}

	s.terminalRouteReservationSeq++
	if s.terminalRouteReservationSeq == 0 {
		s.terminalRouteReservationSeq++
	}
	reservationID = s.terminalRouteReservationSeq
	s.terminalRouteReservations[normalizedSessionID] = terminalRouteReservation{
		NodeID:          normalizedNodeID,
		ReservationID:   reservationID,
		ProvisionalUses: 1,
	}
	return normalizedNodeID, reservationID, nil
}

// claimTerminalSessionRoute refreshes a confirmed route in the database or joins an
// active provisional reservation when the first dispatch has not completed yet.
func (s *RegistryService) claimTerminalSessionRoute(sessionID string, now time.Time) (string, uint64, bool, error) {
	if s == nil {
		return "", 0, false, nil
	}
	normalizedSessionID := strings.TrimSpace(sessionID)
	if normalizedSessionID == "" {
		return "", 0, false, nil
	}

	s.terminalRoutesMu.Lock()
	defer s.terminalRoutesMu.Unlock()
	return s.claimTerminalSessionRouteLocked(normalizedSessionID, routeNowUnixMs(now))
}

// confirmTerminalSessionRoute pins an in-flight provisional reservation in
// memory until an authoritative worker lease arrives (e.g. after client
// cancel/timeout) without exposing it in management/proxy views, or
// refreshes last_used on an already-confirmed route.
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

	shouldInsert := false
	if res, ok := s.terminalRouteReservations[normalizedSessionID]; ok {
		if reservationID != 0 {
			if res.NodeID != normalizedNodeID || (res.ReservationID != reservationID && res.ConfirmedReservationID != reservationID) {
				return false, nil
			}
			shouldInsert = true
		} else {
			if res.NodeID != normalizedNodeID || res.ReservationID != 0 || res.ConfirmedReservationID == 0 {
				return false, nil
			}
			shouldInsert = true
		}
	} else if reservationID != 0 {
		// Concurrent request sharing the same reservation may have already committed it.
		persisted, found, err := s.loadActiveConfirmedRoute(normalizedSessionID, nowUnixMs)
		if err != nil {
			return false, fmt.Errorf("lookup terminal session route: %w", err)
		}
		if !found || persisted.NodeID != normalizedNodeID {
			return false, nil
		}
	}

	if db := s.persistenceDB(); db != nil {
		ownerID, externalSessionID, ok := parseScopedTerminalSessionID(normalizedSessionID)
		if !ok {
			return false, errors.New("terminal session route identity is invalid")
		}
		ctx, cancel := context.WithTimeout(context.Background(), terminalRouteStoreTimeout)
		var rows int64
		var err error
		if shouldInsert {
			rows, err = db.Queries.UpsertTerminalSessionRoute(ctx, sqlc.UpsertTerminalSessionRouteParams{
				OwnerID:            ownerID,
				SessionID:          externalSessionID,
				NodeID:             normalizedNodeID,
				LeaseExpiresUnixMs: leaseExpiresUnixMs,
				LastUsedUnixMs:     nowUnixMs,
				CreatedAtUnixMs:    nowUnixMs,
				UpdatedAtUnixMs:    nowUnixMs,
			})
		} else {
			rows, err = db.Queries.UpdateTerminalSessionRouteLease(ctx, sqlc.UpdateTerminalSessionRouteLeaseParams{
				LeaseExpiresUnixMs: leaseExpiresUnixMs,
				LastUsedUnixMs:     nowUnixMs,
				UpdatedAtUnixMs:    nowUnixMs,
				OwnerID:            ownerID,
				SessionID:          externalSessionID,
				NodeID:             normalizedNodeID,
			})
		}
		cancel()
		if err != nil {
			return false, fmt.Errorf("persist terminal session route: %w", err)
		}
		if rows == 0 {
			if shouldInsert {
				delete(s.terminalRouteReservations, normalizedSessionID)
			}
			return false, nil
		}
	}
	if shouldInsert {
		delete(s.terminalRouteReservations, normalizedSessionID)
	}
	return true, nil
}

func (s *RegistryService) beginTerminalSessionRecoveryWithError(nodeID string, now time.Time) ([]*registryv1.TerminalSessionRecoveryCandidate, error) {
	db := s.persistenceDB()
	if db == nil {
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
	if _, err := db.Queries.DeleteExpiredTerminalSessionRoutes(ctx, nowUnixMs); err != nil {
		return nil, fmt.Errorf("delete expired recovery candidates: %w", err)
	}
	persisted, err := db.Queries.ListActiveTerminalSessionRoutesByNode(ctx, sqlc.ListActiveTerminalSessionRoutesByNodeParams{
		NodeID:             normalizedNodeID,
		LeaseExpiresUnixMs: nowUnixMs,
	})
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
	if db := s.persistenceDB(); db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), terminalRouteStoreTimeout)
		var deleteRefs []sqlc.DeleteTerminalSessionRouteBySessionAndNodeParams
		var touchRefs []sqlc.TouchTerminalSessionRouteLastUsedParams

		for scopedSessionID, leaseExpiresUnixMs := range candidates {
			ownerID, externalSessionID, valid := parseScopedTerminalSessionID(scopedSessionID)
			if !valid {
				continue
			}
			route, err := db.Queries.GetTerminalSessionRouteByOwnerAndSession(ctx, sqlc.GetTerminalSessionRouteByOwnerAndSessionParams{
				OwnerID:   ownerID,
				SessionID: externalSessionID,
			})
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				cancel()
				s.terminalRoutesMu.Unlock()
				return fmt.Errorf("lookup recovery candidate: %w", err)
			}
			if route.NodeID != session.nodeID {
				cancel()
				s.terminalRoutesMu.Unlock()
				return errors.New("recovery candidate no longer belongs to worker")
			}
			if results[scopedSessionID] != registryv1.TerminalSessionRecoveryResult_RECOVERED || (leaseExpiresUnixMs > 0 && leaseExpiresUnixMs <= nowUnixMs) {
				deleteRefs = append(deleteRefs, sqlc.DeleteTerminalSessionRouteBySessionAndNodeParams{
					OwnerID:   ownerID,
					SessionID: externalSessionID,
					NodeID:    session.nodeID,
				})
				failures++
			} else {
				touchRefs = append(touchRefs, sqlc.TouchTerminalSessionRouteLastUsedParams{
					LastUsedUnixMs:  nowUnixMs,
					UpdatedAtUnixMs: nowUnixMs,
					OwnerID:         ownerID,
					SessionID:       externalSessionID,
					NodeID:          session.nodeID,
				})
				recovered++
			}
		}

		if len(deleteRefs) > 0 {
			slices.SortFunc(deleteRefs, func(a, b sqlc.DeleteTerminalSessionRouteBySessionAndNodeParams) int {
				if c := cmp.Compare(a.OwnerID, b.OwnerID); c != 0 {
					return c
				}
				return cmp.Compare(a.SessionID, b.SessionID)
			})
			if err := db.WithTx(ctx, func(q *sqlc.Queries) error {
				for _, ref := range deleteRefs {
					if _, err := q.DeleteTerminalSessionRouteBySessionAndNode(ctx, ref); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				cancel()
				s.terminalRoutesMu.Unlock()
				return fmt.Errorf("persist terminal session recovery report: %w", err)
			}
		}
		for _, ref := range touchRefs {
			_, _ = db.Queries.TouchTerminalSessionRouteLastUsed(ctx, ref)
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
	normalizedExpectedNodeID := strings.TrimSpace(expectedNodeID)
	if normalizedSessionID == "" || normalizedExpectedNodeID == "" {
		return nil
	}

	s.terminalRoutesMu.Lock()
	defer s.terminalRoutesMu.Unlock()

	if res, ok := s.terminalRouteReservations[normalizedSessionID]; ok && res.NodeID == normalizedExpectedNodeID {
		delete(s.terminalRouteReservations, normalizedSessionID)
	}

	if db := s.persistenceDB(); db != nil {
		if ownerID, externalSessionID, valid := parseScopedTerminalSessionID(normalizedSessionID); valid {
			ctx, cancel := context.WithTimeout(context.Background(), terminalRouteStoreTimeout)
			_, err := db.Queries.DeleteTerminalSessionRouteBySessionAndNode(ctx, sqlc.DeleteTerminalSessionRouteBySessionAndNodeParams{
				OwnerID:   ownerID,
				SessionID: externalSessionID,
				NodeID:    normalizedExpectedNodeID,
			})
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
	if db := s.persistenceDB(); db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), terminalRouteStoreTimeout)
		var err error
		removed, err = db.Queries.DeleteTerminalSessionRoutesByNode(ctx, normalizedNodeID)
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

// PruneExpiredTerminalSessionRoutes removes terminal routes and in-memory
// reservations whose lease has expired.
func (s *RegistryService) PruneExpiredTerminalSessionRoutes(now time.Time) int {
	if s == nil {
		return 0
	}
	nowUnixMs := routeNowUnixMs(now)

	prunedReservations := 0
	s.terminalRoutesMu.Lock()
	for scopedSessionID, res := range s.terminalRouteReservations {
		if res.ExpiresAtUnixMs > 0 && res.ExpiresAtUnixMs <= nowUnixMs {
			delete(s.terminalRouteReservations, scopedSessionID)
			prunedReservations++
		}
	}
	s.terminalRoutesMu.Unlock()

	db := s.persistenceDB()
	if db == nil {
		return prunedReservations
	}
	ctx, cancel := context.WithTimeout(context.Background(), terminalRouteStoreTimeout)
	removed, err := db.Queries.DeleteExpiredTerminalSessionRoutes(ctx, nowUnixMs)
	cancel()
	if err != nil {
		slog.Error("failed to prune persisted terminal session routes", "error", err)
		return prunedReservations
	}
	return prunedReservations + int(removed)
}

func (s *RegistryService) maybePruneTerminalSessionRoutes(now time.Time) {
	if s == nil {
		return
	}
	if !claimPruneSlot(&s.lastTerminalRoutePruneUnixMs, routeNowUnixMs(now), terminalRoutePruneMinInterval.Milliseconds()) {
		return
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

func (s *RegistryService) terminalSessionViewFromPersisted(route sqlc.TerminalSessionRoute) TerminalSessionView {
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
	db := s.persistenceDB()
	if db == nil {
		return nil
	}
	normalizedOwnerID := normalizeTaskOwnerID(ownerID)
	s.maybePruneTerminalSessionRoutes(now)
	nowUnixMs := routeNowUnixMs(now)

	ctx, cancel := context.WithTimeout(context.Background(), terminalRouteStoreTimeout)
	routes, err := db.Queries.ListActiveTerminalSessionRoutes(ctx, sqlc.ListActiveTerminalSessionRoutesParams{
		OwnerID:            normalizedOwnerID,
		LeaseExpiresUnixMs: nowUnixMs,
	})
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
	if s.persistenceDB() == nil {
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
	if s.persistenceDB() == nil {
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
