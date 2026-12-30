package grpcserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/onlyboxes/onlyboxes/api/uuidv4"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var ErrInvalidWorkerType = errors.New("invalid worker type")

func (s *RegistryService) CreateProvisionedWorkerForOwner(
	ownerID string,
	workerType string,
	now time.Time,
	offlineTTL time.Duration,
) (string, string, error) {
	normalizedOwnerID := strings.TrimSpace(ownerID)
	if normalizedOwnerID == "" {
		return "", "", errors.New("owner_id is required")
	}
	normalizedWorkerType := registry.NormalizeWorkerType(workerType)
	if normalizedWorkerType == "" {
		return "", "", ErrInvalidWorkerType
	}
	db := s.persistenceDB()
	if db == nil || db.Hasher == nil {
		return "", "", errors.New("credential hasher is required")
	}

	for attempt := 0; attempt < maxProvisioningCreateAttempts; attempt++ {
		workerID, err := uuidv4.New()
		if err != nil {
			return "", "", fmt.Errorf("generate worker_id: %w", err)
		}
		rawSecret := make([]byte, 32)
		if _, err := rand.Read(rawSecret); err != nil {
			return "", "", fmt.Errorf("generate worker_secret: %w", err)
		}
		workerSecret := hex.EncodeToString(rawSecret)
		credentialHash := db.Hasher.Hash(workerSecret)

		inserted, err := s.store.SeedProvisionedWorkerWithCredential(
			context.Background(),
			registry.ProvisionedWorker{
				NodeID:     workerID,
				OwnerID:    normalizedOwnerID,
				WorkerType: normalizedWorkerType,
			},
			credentialHash,
			persistence.HashAlgorithmHMACSHA256,
			now,
			offlineTTL,
		)
		if err != nil {
			return "", "", fmt.Errorf("seed provisioned worker: %w", err)
		}
		if !inserted {
			continue
		}

		return workerID, workerSecret, nil
	}
	return "", "", errors.New("failed to allocate unique worker_id")
}

func (s *RegistryService) DeleteProvisionedWorker(nodeID string) (bool, error) {
	trimmedNodeID := strings.TrimSpace(nodeID)
	if trimmedNodeID == "" {
		return false, nil
	}
	db := s.persistenceDB()
	if db == nil {
		return false, errors.New("registry store is unavailable")
	}

	ctx := context.Background()
	deleted := false
	if err := db.WithTx(ctx, func(q *sqlc.Queries) error {
		if _, err := q.DeleteTerminalSessionRoutesByNode(ctx, trimmedNodeID); err != nil {
			return fmt.Errorf("delete terminal session routes for worker: %w", err)
		}
		credRows, err := q.DeleteWorkerCredentialByNode(ctx, trimmedNodeID)
		if err != nil {
			return fmt.Errorf("delete worker credential: %w", err)
		}
		nodeRows, err := q.DeleteWorkerNodeByID(ctx, trimmedNodeID)
		if err != nil {
			return fmt.Errorf("delete worker node: %w", err)
		}
		deleted = credRows > 0 || nodeRows > 0
		return nil
	}); err != nil {
		return false, err
	}

	s.clearTerminalRouteReservationsByNode(trimmedNodeID)
	if !deleted {
		return false, nil
	}

	s.disconnectWorker(trimmedNodeID, "worker credential revoked")
	return true, nil
}

// EvictAccountRuntime cancels inflight tasks and provisional terminal route
// reservations owned by a deleted account, and disconnects any active worker
// sessions whose backing row was removed by foreign-key cascade. Confirmed
// routes in the database are removed atomically by ON DELETE CASCADE.
func (s *RegistryService) EvictAccountRuntime(accountID string) {
	if s == nil {
		return
	}
	normalizedAccountID := normalizeTaskOwnerID(accountID)
	if normalizedAccountID == "" {
		return
	}

	s.cancelTasksByOwner(normalizedAccountID)

	candidateNodes := make(map[string]struct{})
	s.terminalRoutesMu.Lock()
	for scopedSessionID, reservation := range s.terminalRouteReservations {
		ownerID, _, ok := parseScopedTerminalSessionID(scopedSessionID)
		if ok && ownerID == normalizedAccountID {
			delete(s.terminalRouteReservations, scopedSessionID)
			continue
		}
		if reservation.NodeID != "" {
			candidateNodes[reservation.NodeID] = struct{}{}
		}
	}
	s.terminalRoutesMu.Unlock()

	if s.store == nil {
		return
	}

	s.sessionsMu.RLock()
	for nodeID := range s.sessions {
		candidateNodes[nodeID] = struct{}{}
	}
	s.sessionsMu.RUnlock()

	var orphanedNodes []string
	for nodeID := range candidateNodes {
		exists, err := s.store.NodeExists(context.Background(), nodeID)
		if err != nil {
			slog.Warn(
				"failed to check worker node existence during account eviction",
				"node_id", nodeID,
				"account_id", normalizedAccountID,
				"error", err,
			)
			continue
		}
		if !exists {
			orphanedNodes = append(orphanedNodes, nodeID)
		}
	}

	for _, nodeID := range orphanedNodes {
		s.clearTerminalRouteReservationsByNode(nodeID)
		s.disconnectWorker(nodeID, "owner account deleted")
	}
}

func (s *RegistryService) disconnectWorker(nodeID string, reason string) {
	trimmedNodeID := strings.TrimSpace(nodeID)
	if trimmedNodeID == "" {
		return
	}
	message := strings.TrimSpace(reason)
	if message == "" {
		message = defaultCloseMessage
	}

	s.sessionsMu.Lock()
	session := s.sessions[trimmedNodeID]
	if session != nil {
		delete(s.sessions, trimmedNodeID)
	}
	s.sessionsMu.Unlock()

	if session != nil {
		session.close(status.Error(codes.PermissionDenied, message))
	}
}
