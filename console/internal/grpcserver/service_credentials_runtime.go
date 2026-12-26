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

	nowMS := now.UnixMilli()
	for attempt := 0; attempt < maxProvisioningCreateAttempts; attempt++ {
		workerID, err := uuidv4.New()
		if err != nil {
			return "", "", fmt.Errorf("generate worker_id: %w", err)
		}
		rawSecret := make([]byte, 32)
		_, _ = rand.Read(rawSecret)
		workerSecret := hex.EncodeToString(rawSecret)

		inserted, err := s.store.SeedProvisionedWorker(registry.ProvisionedWorker{
			NodeID:     workerID,
			OwnerID:    normalizedOwnerID,
			WorkerType: normalizedWorkerType,
		}, now, offlineTTL)
		if err != nil {
			return "", "", fmt.Errorf("seed provisioned worker: %w", err)
		}
		if !inserted {
			continue
		}

		credentialHash := db.Hasher.Hash(workerSecret)
		credInserted, err := db.Queries.InsertWorkerCredentialIfAbsent(context.Background(), sqlc.InsertWorkerCredentialIfAbsentParams{
			NodeID:          workerID,
			SecretHash:      credentialHash,
			HashAlgo:        persistence.HashAlgorithmHMACSHA256,
			CreatedAtUnixMs: nowMS,
			UpdatedAtUnixMs: nowMS,
		})
		if err != nil || credInserted != 1 {
			s.store.Delete(workerID)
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
	if _, err := s.deleteTerminalSessionRoutesByNode(trimmedNodeID); err != nil {
		return false, err
	}

	deletedCredentialInDB := false
	if db := s.persistenceDB(); db != nil {
		rows, err := db.Queries.DeleteWorkerCredentialByNode(context.Background(), trimmedNodeID)
		deletedCredentialInDB = err == nil && rows == 1
	}
	deletedNode := s.store.Delete(trimmedNodeID)
	if !deletedCredentialInDB && !deletedNode {
		return false, nil
	}

	s.disconnectWorker(trimmedNodeID, "worker credential revoked")
	return true, nil
}

// EvictAccountRuntime cancels inflight tasks and provisional terminal route
// reservations owned by a deleted account, and disconnects any active worker
// sessions whose backing row was removed by foreign-key cascade. Confirmed
// routes in SQLite are removed atomically by ON DELETE CASCADE.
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
