package registry

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
)

var ErrTerminalSessionRouteNodeConflict = errors.New("terminal session route belongs to another worker")

type TerminalSessionRoute struct {
	OwnerID            string
	SessionID          string
	NodeID             string
	LeaseExpiresUnixMs int64
	LastUsedUnixMs     int64
	CreatedAtUnixMs    int64
	UpdatedAtUnixMs    int64
}

type TerminalSessionRouteRef struct {
	OwnerID   string
	SessionID string
	NodeID    string
}

func (s *Store) GetTerminalSessionRoute(ctx context.Context, ownerID string, sessionID string) (TerminalSessionRoute, bool, error) {
	if s == nil || s.queries == nil {
		return TerminalSessionRoute{}, false, ErrPersistenceDBRequired
	}
	row, err := s.queries.GetTerminalSessionRouteByOwnerAndSession(ctx, sqlc.GetTerminalSessionRouteByOwnerAndSessionParams{
		OwnerID:   strings.TrimSpace(ownerID),
		SessionID: strings.TrimSpace(sessionID),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return TerminalSessionRoute{}, false, nil
	}
	if err != nil {
		return TerminalSessionRoute{}, false, err
	}
	return terminalSessionRouteFromSQL(row), true, nil
}

func (s *Store) LoadActiveTerminalSessionRoutes(ctx context.Context, nowUnixMs int64) ([]TerminalSessionRoute, error) {
	if s == nil || s.queries == nil {
		return nil, ErrPersistenceDBRequired
	}
	rows, err := s.queries.ListActiveTerminalSessionRoutes(ctx, nowUnixMs)
	if err != nil {
		return nil, err
	}
	routes := make([]TerminalSessionRoute, 0, len(rows))
	for _, row := range rows {
		routes = append(routes, terminalSessionRouteFromSQL(row))
	}
	return routes, nil
}

func (s *Store) ListActiveTerminalSessionRoutesByOwner(ctx context.Context, ownerID string, nowUnixMs int64) ([]TerminalSessionRoute, error) {
	if s == nil || s.queries == nil {
		return nil, ErrPersistenceDBRequired
	}
	rows, err := s.queries.ListActiveTerminalSessionRoutesByOwner(ctx, sqlc.ListActiveTerminalSessionRoutesByOwnerParams{
		OwnerID:            strings.TrimSpace(ownerID),
		LeaseExpiresUnixMs: nowUnixMs,
	})
	if err != nil {
		return nil, err
	}
	routes := make([]TerminalSessionRoute, 0, len(rows))
	for _, row := range rows {
		routes = append(routes, terminalSessionRouteFromSQL(row))
	}
	return routes, nil
}

func (s *Store) ListActiveTerminalSessionRoutesByNode(ctx context.Context, nodeID string, nowUnixMs int64) ([]TerminalSessionRoute, error) {
	if s == nil || s.queries == nil {
		return nil, ErrPersistenceDBRequired
	}
	rows, err := s.queries.ListActiveTerminalSessionRoutesByNode(ctx, sqlc.ListActiveTerminalSessionRoutesByNodeParams{
		NodeID:             strings.TrimSpace(nodeID),
		LeaseExpiresUnixMs: nowUnixMs,
	})
	if err != nil {
		return nil, err
	}
	routes := make([]TerminalSessionRoute, 0, len(rows))
	for _, row := range rows {
		routes = append(routes, terminalSessionRouteFromSQL(row))
	}
	return routes, nil
}

func (s *Store) TouchTerminalSessionRouteLastUsed(ctx context.Context, ownerID string, sessionID string, nodeID string, nowUnixMs int64) (bool, error) {
	if s == nil || s.queries == nil {
		return false, ErrPersistenceDBRequired
	}
	rows, err := s.queries.TouchTerminalSessionRouteLastUsed(ctx, sqlc.TouchTerminalSessionRouteLastUsedParams{
		LastUsedUnixMs:  nowUnixMs,
		UpdatedAtUnixMs: nowUnixMs,
		OwnerID:         strings.TrimSpace(ownerID),
		SessionID:       strings.TrimSpace(sessionID),
		NodeID:          strings.TrimSpace(nodeID),
	})
	return rows > 0, err
}

func (s *Store) UpsertConfirmedTerminalSessionRoute(ctx context.Context, route TerminalSessionRoute) error {
	if s == nil || s.queries == nil {
		return ErrPersistenceDBRequired
	}
	route.OwnerID = strings.TrimSpace(route.OwnerID)
	route.SessionID = strings.TrimSpace(route.SessionID)
	route.NodeID = strings.TrimSpace(route.NodeID)
	if route.OwnerID == "" || route.SessionID == "" || route.NodeID == "" || route.LeaseExpiresUnixMs <= 0 {
		return errors.New("invalid terminal session route")
	}
	rows, err := s.queries.UpsertTerminalSessionRoute(ctx, sqlc.UpsertTerminalSessionRouteParams{
		OwnerID:            route.OwnerID,
		SessionID:          route.SessionID,
		NodeID:             route.NodeID,
		LeaseExpiresUnixMs: route.LeaseExpiresUnixMs,
		LastUsedUnixMs:     route.LastUsedUnixMs,
		CreatedAtUnixMs:    route.CreatedAtUnixMs,
		UpdatedAtUnixMs:    route.UpdatedAtUnixMs,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrTerminalSessionRouteNodeConflict
	}
	return nil
}

func (s *Store) DeleteTerminalSessionRouteByOwnerAndSession(ctx context.Context, ownerID string, sessionID string) (bool, error) {
	if s == nil || s.queries == nil {
		return false, ErrPersistenceDBRequired
	}
	rows, err := s.queries.DeleteTerminalSessionRouteByOwnerAndSession(ctx, sqlc.DeleteTerminalSessionRouteByOwnerAndSessionParams{
		OwnerID:   strings.TrimSpace(ownerID),
		SessionID: strings.TrimSpace(sessionID),
	})
	return rows > 0, err
}

func (s *Store) DeleteTerminalSessionRoute(ctx context.Context, ownerID string, sessionID string, expectedNodeID string) (bool, error) {
	if s == nil || s.queries == nil {
		return false, ErrPersistenceDBRequired
	}
	rows, err := s.queries.DeleteTerminalSessionRouteBySessionAndNode(ctx, sqlc.DeleteTerminalSessionRouteBySessionAndNodeParams{
		OwnerID:   strings.TrimSpace(ownerID),
		SessionID: strings.TrimSpace(sessionID),
		NodeID:    strings.TrimSpace(expectedNodeID),
	})
	return rows > 0, err
}

func (s *Store) DeleteTerminalSessionRoutes(ctx context.Context, routes []TerminalSessionRouteRef) error {
	if s == nil || s.db == nil {
		return ErrPersistenceDBRequired
	}
	return s.db.WithTx(ctx, func(q *sqlc.Queries) error {
		for _, route := range routes {
			if _, err := q.DeleteTerminalSessionRouteBySessionAndNode(ctx, sqlc.DeleteTerminalSessionRouteBySessionAndNodeParams{
				OwnerID:   strings.TrimSpace(route.OwnerID),
				SessionID: strings.TrimSpace(route.SessionID),
				NodeID:    strings.TrimSpace(route.NodeID),
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) DeleteTerminalSessionRoutesByNode(ctx context.Context, nodeID string) (int64, error) {
	if s == nil || s.queries == nil {
		return 0, ErrPersistenceDBRequired
	}
	return s.queries.DeleteTerminalSessionRoutesByNode(ctx, strings.TrimSpace(nodeID))
}

func (s *Store) DeleteExpiredTerminalSessionRoutes(ctx context.Context, nowUnixMs int64) (int64, error) {
	if s == nil || s.queries == nil {
		return 0, ErrPersistenceDBRequired
	}
	return s.queries.DeleteExpiredTerminalSessionRoutes(ctx, nowUnixMs)
}

func terminalSessionRouteFromSQL(row sqlc.TerminalSessionRoute) TerminalSessionRoute {
	return TerminalSessionRoute{
		OwnerID:            row.OwnerID,
		SessionID:          row.SessionID,
		NodeID:             row.NodeID,
		LeaseExpiresUnixMs: row.LeaseExpiresUnixMs,
		LastUsedUnixMs:     row.LastUsedUnixMs,
		CreatedAtUnixMs:    row.CreatedAtUnixMs,
		UpdatedAtUnixMs:    row.UpdatedAtUnixMs,
	}
}
