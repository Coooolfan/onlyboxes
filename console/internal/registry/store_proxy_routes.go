package registry

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
)

var (
	ErrProxyRouteTerminalSessionNotFound = errors.New("proxy route terminal session not found")
	ErrProxyRouteAccountLimitReached     = errors.New("account proxy route limit reached")
	ErrProxyRouteSessionLimitReached     = errors.New("session proxy route limit reached")
)

type ProxyRoute struct {
	RouteKey        string
	OwnerID         string
	SessionID       string
	NodeID          string
	Port            int
	CreatedAtUnixMs int64
	ExpiresAtUnixMs int64
}

func (s *Store) InsertProxyRoute(ctx context.Context, route ProxyRoute, maxPerAccount int, maxPerSession int) (bool, error) {
	if s == nil || s.db == nil || s.queries == nil {
		return false, ErrPersistenceDBRequired
	}
	route = normalizeProxyRoute(route)
	if !validProxyRoute(route) {
		return false, errors.New("invalid proxy route")
	}

	inserted := false
	err := s.db.WithTx(ctx, func(q *sqlc.Queries) error {
		terminalRoute, lookupErr := q.GetTerminalSessionRouteByOwnerAndSession(ctx, sqlc.GetTerminalSessionRouteByOwnerAndSessionParams{
			OwnerID:   route.OwnerID,
			SessionID: route.SessionID,
		})
		switch {
		case errors.Is(lookupErr, sql.ErrNoRows):
			return ErrProxyRouteTerminalSessionNotFound
		case lookupErr != nil:
			return lookupErr
		case terminalRoute.NodeID != route.NodeID || terminalRoute.LeaseExpiresUnixMs <= route.CreatedAtUnixMs:
			return ErrProxyRouteTerminalSessionNotFound
		}

		if maxPerAccount > 0 {
			accountCount, err := q.CountActiveProxyRoutesByOwner(ctx, sqlc.CountActiveProxyRoutesByOwnerParams{
				OwnerID:         route.OwnerID,
				ExpiresAtUnixMs: route.CreatedAtUnixMs,
			})
			if err != nil {
				return err
			}
			if int(accountCount) >= maxPerAccount {
				return ErrProxyRouteAccountLimitReached
			}
		}
		if maxPerSession > 0 {
			sessionCount, err := q.CountActiveProxyRoutesByOwnerAndSession(ctx, sqlc.CountActiveProxyRoutesByOwnerAndSessionParams{
				OwnerID:         route.OwnerID,
				SessionID:       route.SessionID,
				ExpiresAtUnixMs: route.CreatedAtUnixMs,
			})
			if err != nil {
				return err
			}
			if int(sessionCount) >= maxPerSession {
				return ErrProxyRouteSessionLimitReached
			}
		}

		rows, err := q.InsertProxyRoute(ctx, sqlc.InsertProxyRouteParams{
			RouteKey:        route.RouteKey,
			OwnerID:         route.OwnerID,
			SessionID:       route.SessionID,
			NodeID:          route.NodeID,
			Port:            int64(route.Port),
			CreatedAtUnixMs: route.CreatedAtUnixMs,
			ExpiresAtUnixMs: route.ExpiresAtUnixMs,
		})
		if err != nil {
			return err
		}
		inserted = rows > 0
		return nil
	})
	return inserted, err
}

func (s *Store) GetActiveProxyRoute(ctx context.Context, routeKey string, nowUnixMs int64) (ProxyRoute, bool, error) {
	if s == nil || s.queries == nil {
		return ProxyRoute{}, false, ErrPersistenceDBRequired
	}
	row, err := s.queries.GetActiveProxyRouteByKey(ctx, sqlc.GetActiveProxyRouteByKeyParams{
		RouteKey:        strings.TrimSpace(routeKey),
		ExpiresAtUnixMs: nowUnixMs,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return ProxyRoute{}, false, nil
	}
	if err != nil {
		return ProxyRoute{}, false, err
	}
	return proxyRouteFromSQL(row), true, nil
}

func (s *Store) DeleteProxyRoute(ctx context.Context, routeKey string, ownerID string, nowUnixMs int64) (bool, error) {
	if s == nil || s.queries == nil {
		return false, ErrPersistenceDBRequired
	}
	rows, err := s.queries.DeleteActiveProxyRouteByKeyAndOwner(ctx, sqlc.DeleteActiveProxyRouteByKeyAndOwnerParams{
		RouteKey:        strings.TrimSpace(routeKey),
		OwnerID:         strings.TrimSpace(ownerID),
		ExpiresAtUnixMs: nowUnixMs,
	})
	return rows > 0, err
}

func (s *Store) DeleteExpiredProxyRoutes(ctx context.Context, nowUnixMs int64) (int64, error) {
	if s == nil || s.queries == nil {
		return 0, ErrPersistenceDBRequired
	}
	return s.queries.DeleteExpiredProxyRoutes(ctx, nowUnixMs)
}

func (s *Store) ListActiveProxyRoutes(ctx context.Context, ownerID string, nowUnixMs int64) ([]ProxyRoute, error) {
	if s == nil || s.queries == nil {
		return nil, ErrPersistenceDBRequired
	}
	ownerID = strings.TrimSpace(ownerID)
	var (
		rows []sqlc.ProxyRoute
		err  error
	)
	if ownerID != "" {
		rows, err = s.queries.ListActiveProxyRoutesByOwner(ctx, sqlc.ListActiveProxyRoutesByOwnerParams{
			OwnerID:         ownerID,
			ExpiresAtUnixMs: nowUnixMs,
		})
	} else {
		rows, err = s.queries.ListActiveProxyRoutes(ctx, nowUnixMs)
	}
	if err != nil {
		return nil, err
	}
	routes := make([]ProxyRoute, 0, len(rows))
	for _, row := range rows {
		routes = append(routes, proxyRouteFromSQL(row))
	}
	return routes, nil
}

func proxyRouteFromSQL(row sqlc.ProxyRoute) ProxyRoute {
	return ProxyRoute{
		RouteKey:        row.RouteKey,
		OwnerID:         row.OwnerID,
		SessionID:       row.SessionID,
		NodeID:          row.NodeID,
		Port:            int(row.Port),
		CreatedAtUnixMs: row.CreatedAtUnixMs,
		ExpiresAtUnixMs: row.ExpiresAtUnixMs,
	}
}

func normalizeProxyRoute(route ProxyRoute) ProxyRoute {
	route.RouteKey = strings.TrimSpace(route.RouteKey)
	route.OwnerID = strings.TrimSpace(route.OwnerID)
	route.SessionID = strings.TrimSpace(route.SessionID)
	route.NodeID = strings.TrimSpace(route.NodeID)
	return route
}

func validProxyRoute(route ProxyRoute) bool {
	return route.RouteKey != "" &&
		route.OwnerID != "" &&
		route.SessionID != "" &&
		route.NodeID != "" &&
		route.Port >= 1 && route.Port <= 65535 &&
		route.ExpiresAtUnixMs > route.CreatedAtUnixMs
}
