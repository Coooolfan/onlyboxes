package grpcserver

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/volumeproto"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"google.golang.org/protobuf/proto"
)

const (
	volumeOperationTimeout   = 5 * time.Minute
	volumeCheckTimeout       = 5 * time.Second
	volumeRetryInterval      = 5 * time.Second
	volumeManualRecoveryCode = "volume_manual_recovery_required"
)

var (
	ErrVolumeNotFound          = errors.New("volume not found")
	ErrVolumeInUse             = errors.New("volume is in use")
	ErrVolumeNotReady          = errors.New("volume is not ready")
	ErrInvalidVolumeID         = errors.New("volume_id must start with a letter or number and contain at most 256 letters, numbers, '.', '_', ':', or '-'")
	ErrVolumeWorkerUnavailable = errors.New("volume storage is temporarily unavailable")
)

type volumeMountTarget struct {
	req   TerminalExecPayload
	owner string
	id    string
}

func (s *RegistryService) SetPersistentVolumeConfig(cfg *registryv1.PersistentVolumeConfig) {
	s.volumeConfig = cfg
}

func (s *RegistryService) configureWorkerVolumes(hello *registryv1.ConnectHello) (*registryv1.ConnectHello, *registryv1.PersistentVolumeConfig) {
	var config *registryv1.PersistentVolumeConfig
	if hello.GetSupportsManagedVolumes() && s.volumeConfig != nil {
		config = s.volumeConfig
	}
	capabilities := make([]*registryv1.CapabilityDeclaration, 0, len(hello.GetCapabilities())+1)
	for _, capability := range hello.GetCapabilities() {
		if normalizeCapability(capability.GetName()) != volumeproto.CapabilityNormalized {
			capabilities = append(capabilities, capability)
		}
	}
	if config != nil {
		capabilities = append(capabilities,
			&registryv1.CapabilityDeclaration{Name: volumeproto.Capability, MaxInflight: 8},
		)
	}
	if config == nil && len(capabilities) == len(hello.GetCapabilities()) {
		return hello, nil
	}
	resolved := proto.CloneOf(hello)
	resolved.Capabilities = capabilities
	return resolved, config
}

func volumeDigest(owner, id string) [32]byte {
	return sha256.Sum256([]byte(scopeTerminalSessionID(owner, id)))
}

func volumeKey(owner, id string) string {
	sum := volumeDigest(owner, id)
	return hex.EncodeToString(sum[:])
}

// Each volume shares a lock between admission and the deletion transition.
func (s *RegistryService) lockVolume(owner, id string) func() {
	hash := volumeDigest(owner, id)
	lock := &s.volumeLocks[int(hash[0])%len(s.volumeLocks)]
	lock.Lock()
	return lock.Unlock
}

func (s *RegistryService) CreateVolume(ctx context.Context, owner, id string) (sqlc.PersistentVolume, error) {
	if !isValidExternalID(id) {
		return sqlc.PersistentVolume{}, ErrInvalidVolumeID
	}
	unlock := s.lockVolume(owner, id)
	defer unlock()
	if s.volumeConfig == nil {
		record, err := s.GetVolume(ctx, owner, id)
		if errors.Is(err, ErrVolumeNotFound) {
			err = ErrVolumeWorkerUnavailable
		}
		return record, err
	}
	now := s.nowFn().UnixMilli()
	err := s.store.Persistence().Queries.CreatePersistentVolume(ctx, sqlc.CreatePersistentVolumeParams{
		OwnerID: owner, VolumeID: id, CreatedAtUnixMs: now, UpdatedAtUnixMs: now,
	})
	if err != nil {
		return sqlc.PersistentVolume{}, err
	}
	return s.GetVolume(ctx, owner, id)
}

func (s *RegistryService) GetVolume(ctx context.Context, owner, id string) (sqlc.PersistentVolume, error) {
	record, err := s.store.Persistence().Queries.GetPersistentVolume(ctx, sqlc.GetPersistentVolumeParams{
		OwnerID: owner, VolumeID: id,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return record, ErrVolumeNotFound
	}
	return record, err
}

func (s *RegistryService) ListVolumes(ctx context.Context, owner string, limit, offset int64) ([]sqlc.PersistentVolume, int64, error) {
	db := s.store.Persistence()
	var records []sqlc.PersistentVolume
	var total int64
	err := db.WithTx(ctx, func(q *sqlc.Queries) error {
		var err error
		records, err = q.ListPersistentVolumes(ctx, sqlc.ListPersistentVolumesParams{
			OwnerID: owner, Limit: limit, Offset: offset,
		})
		if err != nil {
			return err
		}
		total, err = q.CountPersistentVolumes(ctx, owner)
		return err
	})
	return records, total, err
}

func (s *RegistryService) DeleteVolume(ctx context.Context, owner, id string) error {
	unlock := s.lockVolume(owner, id)
	defer unlock()

	record, err := s.GetVolume(ctx, owner, id)
	if err != nil {
		return err
	}
	switch record.Status {
	case "deleting":
		return nil
	case "ready":
	default:
		return ErrVolumeNotReady
	}

	if err := s.checkVolumeIdle(ctx, record); err != nil {
		return err
	}
	return s.store.Persistence().Queries.BeginPersistentVolumeDeletion(ctx, sqlc.BeginPersistentVolumeDeletionParams{
		OwnerID: owner, VolumeID: id, UpdatedAtUnixMs: s.nowFn().UnixMilli(),
	})
}

func (s *RegistryService) admitVolumeMount(ctx context.Context, session, node, command string, target volumeMountTarget) ([]byte, error) {
	backend, err := s.reserveVolumeMount(ctx, target.owner, target.id, session, node, command)
	if err != nil {
		return nil, err
	}
	req := target.req
	req.VolumeID = ""
	payload, err := json.Marshal(struct {
		TerminalExecPayload
		volumeproto.Mount
	}{
		TerminalExecPayload: req,
		Mount: volumeproto.Mount{
			VolumeKey:     volumeKey(target.owner, target.id),
			VolumeBackend: backend,
		},
	})
	if err != nil {
		s.completeVolumeMount(command)
	}
	return payload, err
}

// Every potential attachment is admitted through the volume row. A lost
// command result keeps its admission until the worker's attach deadline, so an
// idle probe cannot overtake a delayed attach.
func (s *RegistryService) reserveVolumeMount(ctx context.Context, owner, id, session, node, command string) (string, error) {
	unlock := s.lockVolume(owner, id)
	defer unlock()
	record, err := s.getReadyVolume(ctx, owner, id)
	if err != nil {
		return "", err
	}
	if record.MountNode != "" && (record.MountNode != node || record.MountSession != session) {
		if err := s.checkVolumeIdle(ctx, record); err != nil {
			return "", err
		}
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return "", errors.New("volume mount requires a dispatch deadline")
	}
	err = s.store.Persistence().WithTx(ctx, func(q *sqlc.Queries) error {
		if err := q.SetPersistentVolumeMount(ctx, sqlc.SetPersistentVolumeMountParams{
			OwnerID: record.OwnerID, VolumeID: record.VolumeID, MountNode: node, MountSession: session, UpdatedAtUnixMs: s.nowFn().UnixMilli(),
		}); err != nil {
			return err
		}
		return q.CreatePersistentVolumeMountAttempt(ctx, sqlc.CreatePersistentVolumeMountAttemptParams{
			OwnerID: record.OwnerID, VolumeID: record.VolumeID, CommandID: command, ExpiresAtUnixMs: deadline.UnixMilli(),
		})
	})
	return record.Backend, err
}

func (s *RegistryService) getReadyVolume(ctx context.Context, owner, id string) (sqlc.PersistentVolume, error) {
	record, err := s.GetVolume(ctx, owner, id)
	if err == nil && record.Status != "ready" {
		err = ErrVolumeNotReady
	}
	if err == nil && record.Backend != "" && (s.volumeConfig == nil || (s.volumeConfig.GetEndpoint() != "" && volumeproto.BackendID(s.volumeConfig) != record.Backend)) {
		err = ErrVolumeWorkerUnavailable
	}
	return record, err
}

func (s *RegistryService) completeVolumeMount(command string) {
	ctx, cancel := context.WithTimeout(context.Background(), volumeCheckTimeout)
	defer cancel()
	if err := s.store.Persistence().Queries.CompletePersistentVolumeMountAttempt(ctx, command); err != nil {
		slog.Warn("failed to complete volume mount attempt", "command_id", command, "error", err)
	}
}

func (s *RegistryService) checkVolumeIdle(ctx context.Context, record sqlc.PersistentVolume) error {
	q := s.store.Persistence().Queries
	deadline, err := q.LatestPersistentVolumeMountDeadline(ctx, sqlc.LatestPersistentVolumeMountDeadlineParams{
		OwnerID: record.OwnerID, VolumeID: record.VolumeID,
	})
	if err != nil {
		return err
	}
	if deadline > s.nowFn().UnixMilli() {
		return ErrVolumeInUse
	}
	targetNode := record.MountNode
	removed, err := s.volumeWorkerRemoved(ctx, targetNode)
	if err != nil {
		return err
	}
	if removed {
		// Only another Worker can inspect S3 after the old registration
		// is removed. A lost mount reply still needs the original host.
		if deadline != 0 {
			return ErrVolumeWorkerUnavailable
		}
		targetNode = ""
	}
	// The previous worker also checks this deadline on its own clock before
	// reporting idle, even if Console has already waited out the dispatch.
	req := volumeproto.LifecycleRequest{
		Operation: volumeproto.OpCheck, Key: volumeKey(record.OwnerID, record.VolumeID),
		Backend: record.Backend, NotBeforeUnixMS: deadline,
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	outcome, err := s.dispatchCommand(ctx, volumeproto.CapabilityNormalized, payload, volumeCheckTimeout, dispatchOptions{
		ownerID: record.OwnerID, targetNodeID: targetNode,
	})
	if isCommandErrorCode(outcome.err, volumeproto.CodeInUse) {
		return ErrVolumeInUse
	}
	if err != nil || outcome.err != nil {
		return ErrVolumeWorkerUnavailable
	}
	return q.ClearPersistentVolumeMountAttempts(ctx, sqlc.ClearPersistentVolumeMountAttemptsParams{
		OwnerID: record.OwnerID, VolumeID: record.VolumeID,
	})
}

func (s *RegistryService) volumeWorkerRemoved(ctx context.Context, nodeID string) (bool, error) {
	if nodeID == "" || s.getSession(nodeID) != nil {
		return false, nil
	}
	_, err := s.store.Persistence().Queries.GetWorkerNodeByID(ctx, nodeID)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	return false, err
}

func VolumeErrorCode(err error) string {
	switch {
	case errors.Is(err, ErrVolumeNotFound):
		return "volume_not_found"
	case errors.Is(err, ErrVolumeNotReady):
		return "volume_not_ready"
	case errors.Is(err, ErrVolumeInUse):
		return volumeproto.CodeInUse
	case errors.Is(err, ErrInvalidVolumeID):
		return "invalid_volume_id"
	case errors.Is(err, ErrVolumeWorkerUnavailable):
		return volumeproto.CodeUnavailable
	default:
		return volumeproto.CodeOperationFailed
	}
}

func volumeMountError(err error) *CommandExecutionError {
	code := VolumeErrorCode(err)
	if code == volumeproto.CodeOperationFailed {
		slog.Error("failed to admit volume mount", "error", err)
		err = ErrVolumeWorkerUnavailable
		code = VolumeErrorCode(err)
	}
	return &CommandExecutionError{Code: code, Message: err.Error()}
}

func (s *RegistryService) RunVolumeOperations(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	active := make(map[[2]string]bool)
	done := make(chan [2]string, 4)
	q := s.store.Persistence().Queries
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-done:
			delete(active, id)
		case <-ticker.C:
			now := s.nowFn().UnixMilli()
			if len(active) == cap(done) {
				continue
			}
			rows, err := q.ListPendingVolumeOperations(ctx, now)
			if err != nil {
				if ctx.Err() == nil {
					slog.Warn("failed to load volume operations", "error", err)
				}
				continue
			}
			for _, record := range rows {
				id := [2]string{record.OwnerID, record.VolumeID}
				if active[id] {
					continue
				}
				active[id] = true
				go func() {
					s.runVolumeOperation(ctx, record)
					done <- id
				}()
				if len(active) == cap(done) {
					break
				}
			}
		}
	}
}

func (s *RegistryService) runVolumeOperation(ctx context.Context, record sqlc.PersistentVolume) {
	q := s.store.Persistence().Queries
	operationNode := record.OperationNode
	retry := func(code string, after time.Time) {
		if ctx.Err() != nil {
			return
		}
		if err := q.UpdatePersistentVolumeOperation(ctx, sqlc.UpdatePersistentVolumeOperationParams{
			OwnerID: record.OwnerID, VolumeID: record.VolumeID, OperationNode: operationNode,
			OperationUntilUnixMs: after.UnixMilli(), UpdatedAtUnixMs: s.nowFn().UnixMilli(), LastError: code,
		}); err != nil {
			slog.Warn("failed to reschedule volume operation", "error", err)
		}
	}
	removed, err := s.volumeWorkerRemoved(ctx, operationNode)
	if err != nil {
		retry(volumeproto.CodeOperationFailed, s.nowFn().Add(volumeRetryInterval))
		return
	}
	if removed {
		// Registration removal does not establish that the operation stopped.
		if err := q.MarkPersistentVolumeRecoveryRequired(ctx, sqlc.MarkPersistentVolumeRecoveryRequiredParams{
			OwnerID: record.OwnerID, VolumeID: record.VolumeID,
			UpdatedAtUnixMs: s.nowFn().UnixMilli(), LastError: volumeManualRecoveryCode,
		}); err != nil {
			slog.Warn("failed to mark volume recovery required", "error", err)
		}
		return
	}
	op := volumeproto.OpCreate
	if record.Status == "deleting" {
		op = volumeproto.OpDelete
	}
	payload, err := json.Marshal(volumeproto.LifecycleRequest{
		Operation: op, Key: volumeKey(record.OwnerID, record.VolumeID), Backend: record.Backend,
		NotBeforeUnixMS: record.OperationUntilUnixMs,
	})
	if err != nil {
		retry(volumeproto.CodeOperationFailed, s.nowFn().Add(volumeRetryInterval))
		return
	}
	session, _, err := s.pickSessionForDispatch(volumeproto.CapabilityNormalized, record.OwnerID, "", sessionPickOptions{
		targetNodeID: operationNode,
	})
	if err != nil {
		retry(volumeproto.CodeUnavailable, s.nowFn().Add(volumeRetryInterval))
		return
	}
	commandCtx, cancel := context.WithTimeout(ctx, volumeOperationTimeout)
	defer cancel()
	deadline, _ := commandCtx.Deadline()
	// Persist the worker and deadline before sending a mutating command. A
	// replacement console waits out any dispatch whose outcome was lost.
	if err := q.UpdatePersistentVolumeOperation(ctx, sqlc.UpdatePersistentVolumeOperationParams{
		OwnerID: record.OwnerID, VolumeID: record.VolumeID, OperationNode: session.nodeID,
		OperationUntilUnixMs: deadline.UnixMilli(), UpdatedAtUnixMs: s.nowFn().UnixMilli(), LastError: record.LastError,
	}); err != nil {
		session.releaseCapability(volumeproto.CapabilityNormalized)
		retry(volumeproto.CodeOperationFailed, s.nowFn().Add(volumeRetryInterval))
		return
	}
	operationNode = session.nodeID
	result, err := s.dispatchCommandAttempt(commandCtx, volumeproto.CapabilityNormalized, payload, nil, "", session, 0, nil)
	if err != nil || result.outcome.completedAt.IsZero() {
		retry(volumeproto.CodeUnavailable, deadline.Add(volumeRetryInterval))
		return
	}
	if result.outcome.err != nil {
		code := volumeproto.CodeOperationFailed
		switch {
		case op == volumeproto.OpCreate && isCommandErrorCode(result.outcome.err, volumeproto.CodeNoNBDDevice):
			operationNode = ""
			code = volumeproto.CodeUnavailable
		case isCommandErrorCode(result.outcome.err, volumeproto.CodeInUse):
			code = volumeproto.CodeInUse
		}
		retry(code, s.nowFn().Add(volumeRetryInterval))
		return
	}
	if op == volumeproto.OpDelete {
		err = q.CompletePersistentVolumeDeletion(ctx, sqlc.CompletePersistentVolumeDeletionParams{
			OwnerID: record.OwnerID, VolumeID: record.VolumeID,
		})
	} else {
		var created volumeproto.LifecycleResult
		if json.Unmarshal(result.outcome.payloadJSON, &created) != nil || created.SizeBytes <= 0 || created.Backend == "" {
			retry(volumeproto.CodeOperationFailed, s.nowFn().Add(volumeRetryInterval))
			return
		}
		err = q.CompletePersistentVolumeCreation(ctx, sqlc.CompletePersistentVolumeCreationParams{
			OwnerID: record.OwnerID, VolumeID: record.VolumeID, SizeBytes: created.SizeBytes,
			Backend: created.Backend, UpdatedAtUnixMs: s.nowFn().UnixMilli(),
		})
	}
	if err != nil {
		retry(volumeproto.CodeOperationFailed, s.nowFn().Add(volumeRetryInterval))
	}
}
