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

// UpsertIfCredentialExists atomically verifies inside the write transaction
// that the worker credential and worker_nodes row still exist before updating
// the registration, preventing a concurrent deletion from being resurrected.
func (s *Store) UpsertIfCredentialExists(req *registryv1.ConnectHello, expectedSecretHash string, now time.Time) error {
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
	expectedSecretHash = strings.TrimSpace(expectedSecretHash)
	nodeName := strings.TrimSpace(req.GetNodeName())
	labels := stripReservedWorkerLabels(req.GetLabels())
	capabilities := cloneProtoCapabilities(req.GetCapabilities())
	nowMS := now.UnixMilli()

	return s.db.WithTx(ctx, func(q *sqlc.Queries) error {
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

		existingNode, err := q.GetWorkerNodeByID(ctx, nodeID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrWorkerCredentialMissing
		}
		if err != nil {
			return err
		}
		resolvedNodeName := nodeName
		if resolvedNodeName == "" {
			resolvedNodeName = existingNode.NodeName
		}

		provisioned := int64(0)
		if existingNode.Provisioned != 0 {
			provisioned = 1
		}

		if err := q.UpsertWorkerNode(ctx, sqlc.UpsertWorkerNodeParams{
			NodeID:             nodeID,
			Provisioned:        provisioned,
			OwnerID:            existingNode.OwnerID,
			WorkerType:         existingNode.WorkerType,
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

var errProvisionedWorkerConflict = errors.New("provisioned worker conflict")

func buildProvisionedWorkerNodeParams(worker ProvisionedWorker, now time.Time, offlineTTL time.Duration) sqlc.InsertProvisionedWorkerNodeIfAbsentParams {
	nodeID := strings.TrimSpace(worker.NodeID)
	lastSeenAt := now.Add(-time.Second)
	if offlineTTL > 0 {
		lastSeenAt = now.Add(-(offlineTTL + time.Second))
	}
	trimmedOwnerID := strings.TrimSpace(worker.OwnerID)
	return sqlc.InsertProvisionedWorkerNodeIfAbsentParams{
		NodeID:             nodeID,
		OwnerID:            sql.NullString{String: trimmedOwnerID, Valid: trimmedOwnerID != ""},
		WorkerType:         NormalizeWorkerType(worker.WorkerType),
		NodeName:           fmt.Sprintf("worker-%s", shortNodeID(nodeID)),
		RegisteredAtUnixMs: now.UnixMilli(),
		LastSeenAtUnixMs:   lastSeenAt.UnixMilli(),
	}
}

func (s *Store) SeedProvisionedWorker(worker ProvisionedWorker, now time.Time, offlineTTL time.Duration) (bool, error) {
	if s == nil || s.queries == nil {
		return false, errors.New("registry store is unavailable")
	}
	nodeID := strings.TrimSpace(worker.NodeID)
	if nodeID == "" {
		return false, nil
	}

	inserted, err := s.queries.InsertProvisionedWorkerNodeIfAbsent(context.Background(), buildProvisionedWorkerNodeParams(worker, now, offlineTTL))
	if err != nil {
		return false, err
	}
	return inserted == 1, nil
}

func (s *Store) SeedProvisionedWorkerWithCredential(
	ctx context.Context,
	worker ProvisionedWorker,
	secretHash string,
	hashAlgo string,
	now time.Time,
	offlineTTL time.Duration,
) (bool, error) {
	if s == nil || s.db == nil || s.queries == nil {
		return false, errors.New("registry store is unavailable")
	}
	nodeID := strings.TrimSpace(worker.NodeID)
	if nodeID == "" {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	params := buildProvisionedWorkerNodeParams(worker, now, offlineTTL)
	nowMS := now.UnixMilli()

	err := s.db.WithTx(ctx, func(q *sqlc.Queries) error {
		inserted, err := q.InsertProvisionedWorkerNodeIfAbsent(ctx, params)
		if err != nil {
			return err
		}
		if inserted != 1 {
			return errProvisionedWorkerConflict
		}
		credInserted, err := q.InsertWorkerCredentialIfAbsent(ctx, sqlc.InsertWorkerCredentialIfAbsentParams{
			NodeID:          nodeID,
			SecretHash:      secretHash,
			HashAlgo:        hashAlgo,
			CreatedAtUnixMs: nowMS,
			UpdatedAtUnixMs: nowMS,
		})
		if err != nil {
			return err
		}
		if credInserted != 1 {
			return errProvisionedWorkerConflict
		}
		return nil
	})
	if errors.Is(err, errProvisionedWorkerConflict) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) Delete(nodeID string) bool {
	trimmedNodeID := strings.TrimSpace(nodeID)
	if trimmedNodeID == "" || s == nil || s.queries == nil {
		return false
	}

	rows, err := s.queries.DeleteWorkerNodeByID(context.Background(), trimmedNodeID)
	return err == nil && rows > 0
}

func (s *Store) TouchLastSeen(nodeID string, now time.Time) error {
	if s == nil || s.queries == nil {
		return ErrNodeNotFound
	}
	rows, err := s.queries.UpdateWorkerLastSeen(context.Background(), sqlc.UpdateWorkerLastSeenParams{
		LastSeenAtUnixMs: now.UnixMilli(),
		NodeID:           strings.TrimSpace(nodeID),
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNodeNotFound
	}
	return nil
}
