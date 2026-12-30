package registry

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/onlyboxes/onlyboxes/console/internal/persistence"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
)

var (
	ErrProxyRouteTerminalSessionNotFound = errors.New("proxy route terminal session not found")
	ErrProxyRouteAccountLimitReached     = errors.New("account proxy route limit reached")
	ErrProxyRouteSessionLimitReached     = errors.New("session proxy route limit reached")
)

func (s *Store) InsertProxyRoute(ctx context.Context, route sqlc.ProxyRoute, maxPerAccount int, maxPerSession int) (bool, error) {
	if s == nil || s.db == nil || s.queries == nil {
		return false, ErrPersistenceDBRequired
	}
	route.RouteKey = strings.TrimSpace(route.RouteKey)
	route.OwnerID = strings.TrimSpace(route.OwnerID)
	route.SessionID = strings.TrimSpace(route.SessionID)
	route.NodeID = strings.TrimSpace(route.NodeID)
	if route.RouteKey == "" || route.OwnerID == "" || route.SessionID == "" || route.NodeID == "" ||
		route.Port < 1 || route.Port > 65535 || route.ExpiresAtUnixMs <= route.CreatedAtUnixMs {
		return false, errors.New("invalid proxy route")
	}

	// Concurrent transactions can both see the last free slot. Serialize
	// quota checks through commit in this Console instance.
	s.proxyInsertMu.Lock()
	defer s.proxyInsertMu.Unlock()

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
			Port:            route.Port,
			CreatedAtUnixMs: route.CreatedAtUnixMs,
			ExpiresAtUnixMs: route.ExpiresAtUnixMs,
		})
		if persistence.IsForeignKeyViolation(err) {
			return ErrProxyRouteTerminalSessionNotFound
		}
		if err != nil {
			return err
		}
		inserted = rows > 0
		return nil
	})
	return inserted, err
}
