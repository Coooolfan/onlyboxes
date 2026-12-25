package grpcserver

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/onlyboxes/onlyboxes/api/uuidv4"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var ErrInvalidWorkerType = errors.New("invalid worker type")

func (s *RegistryService) SetHasher(hasher *persistence.Hasher) {
	if s == nil {
		return
	}
	s.credentialsMu.Lock()
	defer s.credentialsMu.Unlock()
	s.hasher = hasher
	if hasher != nil {
		s.credentialHashAlgo = persistence.HashAlgorithmHMACSHA256
	} else {
		s.credentialHashAlgo = "legacy-plain"
	}
}

func (s *RegistryService) GetWorkerSecret(nodeID string) (string, bool) {
	secret, ok := s.getCredential(nodeID)
	if !ok || strings.TrimSpace(secret) == "" {
		return "", false
	}
	return secret, true
}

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
	normalizedWorkerType := normalizeProvisioningWorkerType(workerType)
	if normalizedWorkerType == "" {
		return "", "", ErrInvalidWorkerType
	}
	for attempt := 0; attempt < maxProvisioningCreateAttempts; attempt++ {
		workerID, err := uuidv4.New()
		if err != nil {
			return "", "", fmt.Errorf("generate worker_id: %w", err)
		}
		workerSecret, err := generateSecretHex(32)
		if err != nil {
			return "", "", fmt.Errorf("generate worker_secret: %w", err)
		}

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
		credentialValue := workerSecret
		hasher, hashAlgo := func() (*persistence.Hasher, string) {
			s.credentialsMu.RLock()
			defer s.credentialsMu.RUnlock()
			hashAlgo := "legacy-plain"
			if strings.TrimSpace(s.credentialHashAlgo) != "" {
				hashAlgo = s.credentialHashAlgo
			}
			return s.hasher, hashAlgo
		}()
		if hasher != nil {
			credentialValue = hasher.Hash(workerSecret)
		}

		if !s.store.PutCredentialHashIfAbsent(workerID, credentialValue, hashAlgo, now) {
			s.store.Delete(workerID)
			continue
		}

		return workerID, workerSecret, nil
	}
	return "", "", errors.New("failed to allocate unique worker_id")
}

func normalizeProvisioningWorkerType(workerType string) string {
	switch strings.TrimSpace(strings.ToLower(workerType)) {
	case registry.WorkerTypeNormal:
		return registry.WorkerTypeNormal
	case registry.WorkerTypeSys:
		return registry.WorkerTypeSys
	default:
		return ""
	}
}

func (s *RegistryService) DeleteProvisionedWorker(nodeID string) (bool, error) {
	trimmedNodeID := strings.TrimSpace(nodeID)
	if trimmedNodeID == "" {
		return false, nil
	}
	if _, err := s.deleteTerminalSessionRoutesByNode(trimmedNodeID); err != nil {
		return false, err
	}

	deletedCredentialInMemory := s.deleteCredential(trimmedNodeID)
	deletedCredentialInDB := s.store.DeleteCredential(trimmedNodeID)
	deletedNode := s.store.Delete(trimmedNodeID)
	if !deletedCredentialInMemory && !deletedCredentialInDB && !deletedNode {
		return false, nil
	}

	s.disconnectWorker(trimmedNodeID, "worker credential revoked")
	return true, nil
}

// EvictAccountRuntime cancels inflight tasks and drops in-memory terminal
// routes owned by a deleted account or bound to cascade-deleted workers, and
// disconnects any active worker sessions whose backing row was removed by
// foreign-key cascade.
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
	for scopedSessionID, route := range s.terminalSessionToNode {
		ownerID, _, ok := parseScopedTerminalSessionID(scopedSessionID)
		if ok && ownerID == normalizedAccountID {
			s.deleteTerminalSessionRouteLocked(scopedSessionID, route)
		}
	}
	for nodeID := range s.terminalNodeToSessionIDIndex {
		candidateNodes[nodeID] = struct{}{}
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
		exists, err := s.store.NodeExists(nodeID)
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

	if len(orphanedNodes) > 0 {
		s.terminalRoutesMu.Lock()
		for _, nodeID := range orphanedNodes {
			for sessionID := range s.terminalNodeToSessionIDIndex[nodeID] {
				if route, ok := s.terminalSessionToNode[sessionID]; ok && route.NodeID == nodeID {
					s.deleteTerminalSessionRouteLocked(sessionID, route)
				}
			}
		}
		s.terminalRoutesMu.Unlock()
	}

	for _, nodeID := range orphanedNodes {
		s.deleteCredential(nodeID)
		s.disconnectWorker(nodeID, "owner account deleted")
	}
}

func (s *RegistryService) lookupCredential(nodeID string) (string, bool, bool) {
	trimmedNodeID := strings.TrimSpace(nodeID)
	if trimmedNodeID == "" {
		return "", false, false
	}

	if s.store != nil {
		if hash, exists := s.store.GetCredentialHash(trimmedNodeID); exists {
			return hash, true, true
		}
	}

	s.credentialsMu.RLock()
	defer s.credentialsMu.RUnlock()
	secret, ok := s.credentials[trimmedNodeID]
	return secret, false, ok
}

func (s *RegistryService) getCredential(nodeID string) (string, bool) {
	secret, _, ok := s.lookupCredential(nodeID)
	return secret, ok
}

func (s *RegistryService) deleteCredential(nodeID string) bool {
	trimmedNodeID := strings.TrimSpace(nodeID)
	if trimmedNodeID == "" {
		return false
	}

	s.credentialsMu.Lock()
	defer s.credentialsMu.Unlock()

	if _, exists := s.credentials[trimmedNodeID]; !exists {
		return false
	}
	delete(s.credentials, trimmedNodeID)
	return true
}

func (s *RegistryService) disconnectWorker(nodeID string, reason string) {
	trimmedNodeID := strings.TrimSpace(nodeID)
	if trimmedNodeID == "" {
		return
	}

	session := func() *activeSession {
		s.sessionsMu.Lock()
		defer s.sessionsMu.Unlock()
		session := s.sessions[trimmedNodeID]
		if session != nil {
			delete(s.sessions, trimmedNodeID)
		}
		return session
	}()
	if s.store != nil {
		if err := s.store.ClearSessionByNode(trimmedNodeID); err != nil {
			slog.Error("failed to clear worker session by node", "node_id", trimmedNodeID, "error", err)
		}
	}

	if session != nil {
		session.close(status.Error(codes.PermissionDenied, reason))
	}
}

func generateSecretHex(length int) (string, error) {
	if length <= 0 {
		return "", errors.New("length must be positive")
	}
	raw := make([]byte, length)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}
