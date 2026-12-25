package registry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
)

func (s *Store) Upsert(req *registryv1.ConnectHello, sessionID string, now time.Time) error {
	return s.upsert(req, sessionID, now, false, "")
}

// UpsertIfCredentialExists atomically verifies inside the write transaction
// that the worker credential and worker_nodes row still exist before updating
// the registration, preventing a concurrent deletion from being resurrected.
func (s *Store) UpsertIfCredentialExists(req *registryv1.ConnectHello, sessionID string, expectedSecretHash string, now time.Time) error {
	return s.upsert(req, sessionID, now, true, strings.TrimSpace(expectedSecretHash))
}

func (s *Store) upsert(req *registryv1.ConnectHello, sessionID string, now time.Time, requireCredential bool, expectedSecretHash string) error {
	if s == nil || s.db == nil || s.queries == nil {
		return errors.New("registry store is unavailable")
	}
	if req == nil {
		return errors.New("connect hello is required")
	}

	ctx := context.Background()
	nodeID := strings.TrimSpace(req.GetNodeId())
	if nodeID == "" {
		return errors.New("node_id is required")
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return errors.New("session_id is required")
	}
	nodeName := strings.TrimSpace(req.GetNodeName())
	labels := stripReservedWorkerLabels(req.GetLabels())
	capabilities := cloneProtoCapabilities(req.GetCapabilities())
	nowMS := now.UnixMilli()

	return s.db.WithTx(ctx, func(q *sqlc.Queries) error {
		if requireCredential {
			cred, err := q.GetWorkerCredentialByNode(ctx, nodeID)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrWorkerCredentialMissing
			}
			if err != nil {
				return err
			}
			secretHash := strings.TrimSpace(cred.SecretHash)
			if secretHash == "" || (expectedSecretHash != "" && secretHash != expectedSecretHash) {
				return ErrWorkerCredentialMissing
			}
		}

		existingNode, err := q.GetWorkerNodeByID(ctx, nodeID)
		hasExisting := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if requireCredential && !hasExisting {
			return ErrWorkerCredentialMissing
		}
		resolvedNodeName := nodeName
		if resolvedNodeName == "" && hasExisting {
			resolvedNodeName = existingNode.NodeName
		}

		provisioned := int64(0)
		var ownerID sql.NullString
		workerType := ""
		if hasExisting {
			ownerID = existingNode.OwnerID
			workerType = existingNode.WorkerType
			if existingNode.Provisioned != 0 {
				provisioned = 1
			}
		}

		if err := q.UpsertWorkerNode(ctx, sqlc.UpsertWorkerNodeParams{
			NodeID:             nodeID,
			SessionID:          sessionID,
			Provisioned:        provisioned,
			OwnerID:            ownerID,
			WorkerType:         workerType,
			NodeName:           resolvedNodeName,
			ExecutorKind:       req.GetExecutorKind(),
			Version:            req.GetVersion(),
			RegisteredAtUnixMs: nowMS,
			LastSeenAtUnixMs:   nowMS,
		}); err != nil {
			return err
		}
		if err := q.DeleteWorkerCapabilitiesByNode(ctx, nodeID); err != nil {
			return err
		}
		for _, capability := range capabilities {
			if err := q.InsertWorkerCapability(ctx, sqlc.InsertWorkerCapabilityParams{
				NodeID:         nodeID,
				CapabilityName: capability.Name,
				MaxInflight:    int64(capability.MaxInflight),
			}); err != nil {
				return err
			}
		}
		if err := q.DeleteWorkerLabelsByNode(ctx, nodeID); err != nil {
			return err
		}
		for key, value := range labels {
			if err := q.InsertWorkerLabel(ctx, sqlc.InsertWorkerLabelParams{
				NodeID:     nodeID,
				LabelKey:   key,
				LabelValue: value,
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) SeedProvisionedWorker(worker ProvisionedWorker, now time.Time, offlineTTL time.Duration) (bool, error) {
	if s == nil || s.queries == nil {
		return false, errors.New("registry store is unavailable")
	}
	nodeID := strings.TrimSpace(worker.NodeID)
	if nodeID == "" {
		return false, nil
	}

	lastSeenAt := now.Add(-time.Second)
	if offlineTTL > 0 {
		lastSeenAt = now.Add(-(offlineTTL + time.Second))
	}
	registeredMS := now.UnixMilli()
	lastSeenMS := lastSeenAt.UnixMilli()
	nodeName := fmt.Sprintf("worker-%s", shortNodeID(nodeID))
	ownerID := nullableOwnerID(worker.OwnerID)
	workerType := normalizeWorkerType(worker.WorkerType)

	inserted, err := s.queries.InsertProvisionedWorkerNodeIfAbsent(context.Background(), sqlc.InsertProvisionedWorkerNodeIfAbsentParams{
		NodeID:             nodeID,
		OwnerID:            ownerID,
		WorkerType:         workerType,
		NodeName:           nodeName,
		RegisteredAtUnixMs: registeredMS,
		LastSeenAtUnixMs:   lastSeenMS,
	})
	if err != nil {
		return false, err
	}
	return inserted == 1, nil
}

func (s *Store) SeedProvisionedWorkers(workers []ProvisionedWorker, now time.Time, offlineTTL time.Duration) int {
	if len(workers) == 0 || s == nil || s.queries == nil {
		return 0
	}

	added := 0
	for _, worker := range workers {
		inserted, err := s.SeedProvisionedWorker(worker, now, offlineTTL)
		if err == nil && inserted {
			added++
		}
	}
	return added
}

func (s *Store) Delete(nodeID string) bool {
	trimmedNodeID := strings.TrimSpace(nodeID)
	if trimmedNodeID == "" || s == nil || s.queries == nil {
		return false
	}

	rows, err := s.queries.DeleteWorkerNodeByID(context.Background(), trimmedNodeID)
	return err == nil && rows > 0
}

func (s *Store) TouchWithSession(nodeID string, sessionID string, now time.Time) error {
	if s == nil || s.queries == nil {
		return ErrNodeNotFound
	}

	rows, err := s.queries.UpdateWorkerHeartbeatBySession(context.Background(), sqlc.UpdateWorkerHeartbeatBySessionParams{
		LastSeenAtUnixMs: now.UnixMilli(),
		NodeID:           strings.TrimSpace(nodeID),
		SessionID:        strings.TrimSpace(sessionID),
	})
	if err != nil {
		return err
	}
	if rows > 0 {
		return nil
	}

	node, err := s.queries.GetWorkerNodeByID(context.Background(), strings.TrimSpace(nodeID))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNodeNotFound
	}
	if err != nil {
		return err
	}
	if node.SessionID != strings.TrimSpace(sessionID) {
		return ErrSessionMismatch
	}
	return nil
}

func (s *Store) ClearSession(nodeID string, sessionID string) error {
	if s == nil || s.queries == nil {
		return errors.New("registry store is unavailable")
	}
	_, err := s.queries.ClearWorkerSessionByNodeAndSession(context.Background(), sqlc.ClearWorkerSessionByNodeAndSessionParams{
		NodeID:    strings.TrimSpace(nodeID),
		SessionID: strings.TrimSpace(sessionID),
	})
	return err
}

func (s *Store) ClearSessionByNode(nodeID string) error {
	if s == nil || s.queries == nil {
		return errors.New("registry store is unavailable")
	}
	_, err := s.queries.ClearWorkerSessionByNode(context.Background(), strings.TrimSpace(nodeID))
	return err
}
