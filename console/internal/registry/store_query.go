package registry

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
)

func (s *Store) List(status WorkerStatus, page int, pageSize int, now time.Time, offlineTTL time.Duration) ([]WorkerView, int) {
	return s.ListScoped(status, page, pageSize, now, offlineTTL, "", "")
}

func (s *Store) ListByOwnerAndType(ownerID string, workerType string, now time.Time, offlineTTL time.Duration) []WorkerView {
	return s.listFilteredViews(StatusAll, now, offlineTTL, ownerID, workerType)
}

func (s *Store) ListScoped(
	status WorkerStatus,
	page int,
	pageSize int,
	now time.Time,
	offlineTTL time.Duration,
	ownerID string,
	workerType string,
) ([]WorkerView, int) {
	filtered := s.listFilteredViews(status, now, offlineTTL, ownerID, workerType)
	total := len(filtered)
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if page-1 > total/pageSize {
		return []WorkerView{}, total
	}

	start := (page - 1) * pageSize
	if start >= total {
		return []WorkerView{}, total
	}
	end := total
	if pageSize < total-start {
		end = start + pageSize
	}
	return filtered[start:end], total
}

func statusForWorker(
	nodeID string,
	lastSeenAt time.Time,
	now time.Time,
	offlineTTL time.Duration,
	onlineNodes map[string]struct{},
	hasOnlineProvider bool,
) WorkerStatus {
	if hasOnlineProvider {
		if _, online := onlineNodes[nodeID]; online {
			return StatusOnline
		}
		return StatusOffline
	}
	return statusOf(lastSeenAt, now, offlineTTL)
}

func (s *Store) listFilteredViews(
	status WorkerStatus,
	now time.Time,
	offlineTTL time.Duration,
	ownerID string,
	workerType string,
) []WorkerView {
	if s == nil || s.queries == nil {
		return []WorkerView{}
	}

	nodes, err := s.queries.ListWorkerNodesOrdered(context.Background())
	if err != nil {
		return []WorkerView{}
	}
	capabilityRows, err := s.queries.ListWorkerCapabilitiesAll(context.Background())
	if err != nil {
		return []WorkerView{}
	}
	labelRows, err := s.queries.ListWorkerLabelsAll(context.Background())
	if err != nil {
		return []WorkerView{}
	}

	capabilityByNode := make(map[string][]CapabilityDeclaration, len(nodes))
	for _, row := range capabilityRows {
		capabilityByNode[row.NodeID] = append(capabilityByNode[row.NodeID], CapabilityDeclaration{
			Name:        row.CapabilityName,
			MaxInflight: int32(row.MaxInflight),
		})
	}
	labelsByNode := make(map[string]map[string]string, len(nodes))
	for _, row := range labelRows {
		if _, ok := labelsByNode[row.NodeID]; !ok {
			labelsByNode[row.NodeID] = map[string]string{}
		}
		labelsByNode[row.NodeID][row.LabelKey] = row.LabelValue
	}

	onlineNodes, hasOnlineProvider := s.onlineNodesSnapshot(now)
	filtered := make([]WorkerView, 0, len(nodes))
	normalizedOwnerID := strings.TrimSpace(ownerID)
	normalizedWorkerType := normalizeLower(workerType)
	for _, node := range nodes {
		worker := Worker{
			NodeID:       node.NodeID,
			Provisioned:  node.Provisioned != 0,
			OwnerID:      node.OwnerID.String,
			WorkerType:   node.WorkerType,
			NodeName:     node.NodeName,
			ExecutorKind: node.ExecutorKind,
			Capabilities: cloneCapabilities(capabilityByNode[node.NodeID]),
			Labels:       cloneMap(labelsByNode[node.NodeID]),
			Version:      node.Version,
			RegisteredAt: time.UnixMilli(node.RegisteredAtUnixMs),
			LastSeenAt:   time.UnixMilli(node.LastSeenAtUnixMs),
		}
		workerStatus := statusForWorker(worker.NodeID, worker.LastSeenAt, now, offlineTTL, onlineNodes, hasOnlineProvider)
		if status != StatusAll && status != workerStatus {
			continue
		}
		if normalizedOwnerID != "" {
			if worker.OwnerID != normalizedOwnerID {
				continue
			}
			if normalizedWorkerType != "" && worker.WorkerType != normalizedWorkerType {
				continue
			}
		}
		filtered = append(filtered, WorkerView{Worker: worker, Status: workerStatus})
	}
	return filtered
}

func (s *Store) Stats(now time.Time, offlineTTL time.Duration, staleAfter time.Duration) WorkerStats {
	return s.StatsScoped(now, offlineTTL, staleAfter, "", "")
}

func (s *Store) NodeExists(nodeID string) (bool, error) {
	trimmedNodeID := strings.TrimSpace(nodeID)
	if trimmedNodeID == "" || s == nil || s.queries == nil {
		return false, nil
	}
	_, err := s.queries.GetWorkerNodeByID(context.Background(), trimmedNodeID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (s *Store) GetByNodeID(nodeID string, now time.Time, offlineTTL time.Duration) (WorkerView, bool) {
	trimmedNodeID := strings.TrimSpace(nodeID)
	if trimmedNodeID == "" || s == nil || s.queries == nil {
		return WorkerView{}, false
	}

	node, err := s.queries.GetWorkerNodeByID(context.Background(), trimmedNodeID)
	if err != nil {
		return WorkerView{}, false
	}
	capabilityRows, err := s.queries.ListWorkerCapabilitiesByNode(context.Background(), trimmedNodeID)
	if err != nil {
		return WorkerView{}, false
	}
	labelRows, err := s.queries.ListWorkerLabelsByNode(context.Background(), trimmedNodeID)
	if err != nil {
		return WorkerView{}, false
	}

	capabilities := make([]CapabilityDeclaration, 0, len(capabilityRows))
	for _, row := range capabilityRows {
		capabilities = append(capabilities, CapabilityDeclaration{
			Name:        row.CapabilityName,
			MaxInflight: int32(row.MaxInflight),
		})
	}
	labels := make(map[string]string, len(labelRows))
	for _, row := range labelRows {
		labels[row.LabelKey] = row.LabelValue
	}

	worker := Worker{
		NodeID:       node.NodeID,
		Provisioned:  node.Provisioned != 0,
		OwnerID:      node.OwnerID.String,
		WorkerType:   node.WorkerType,
		NodeName:     node.NodeName,
		ExecutorKind: node.ExecutorKind,
		Capabilities: capabilities,
		Labels:       labels,
		Version:      node.Version,
		RegisteredAt: time.UnixMilli(node.RegisteredAtUnixMs),
		LastSeenAt:   time.UnixMilli(node.LastSeenAtUnixMs),
	}
	onlineNodes, hasOnlineProvider := s.onlineNodesSnapshot(now)
	return WorkerView{
		Worker: worker,
		Status: statusForWorker(worker.NodeID, worker.LastSeenAt, now, offlineTTL, onlineNodes, hasOnlineProvider),
	}, true
}

func (s *Store) WorkerTypeByNodeID(nodeID string) string {
	trimmedNodeID := strings.TrimSpace(nodeID)
	if trimmedNodeID == "" || s == nil || s.queries == nil {
		return ""
	}
	node, err := s.queries.GetWorkerNodeByID(context.Background(), trimmedNodeID)
	if err != nil {
		return ""
	}
	return node.WorkerType
}

func (s *Store) StatsScoped(
	now time.Time,
	offlineTTL time.Duration,
	staleAfter time.Duration,
	ownerID string,
	workerType string,
) WorkerStats {
	workers := s.listFilteredViews(StatusAll, now, offlineTTL, ownerID, workerType)
	stats := WorkerStats{}
	for _, worker := range workers {
		stats.Total++
		if worker.Status == StatusOnline {
			stats.Online++
		} else {
			stats.Offline++
		}
		if now.Sub(worker.LastSeenAt) > staleAfter {
			stats.Stale++
		}
	}
	return stats
}

func (s *Store) ListNodeIDsByOwnerAndType(ownerID string, workerType string) []string {
	trimmedOwnerID := strings.TrimSpace(ownerID)
	normalizedWorkerType := normalizeLower(workerType)
	if trimmedOwnerID == "" || normalizedWorkerType == "" || s == nil || s.queries == nil {
		return []string{}
	}

	nodeIDs, err := s.queries.ListWorkerNodeIDsByOwnerAndType(context.Background(), sqlc.ListWorkerNodeIDsByOwnerAndTypeParams{
		OwnerID:    trimmedOwnerID,
		WorkerType: normalizedWorkerType,
	})
	if err != nil {
		return []string{}
	}
	return append([]string(nil), nodeIDs...)
}

func (s *Store) ListOnlineNodeIDsByOwnerTypeAndCapability(
	ownerID string,
	workerType string,
	capability string,
	now time.Time,
	offlineTTL time.Duration,
) []string {
	trimmedOwnerID := strings.TrimSpace(ownerID)
	normalizedWorkerType := normalizeLower(workerType)
	normalizedCapability := normalizeLower(capability)
	if trimmedOwnerID == "" || normalizedWorkerType == "" || normalizedCapability == "" || s == nil || s.queries == nil {
		return []string{}
	}

	views := s.listFilteredViews(StatusOnline, now, offlineTTL, trimmedOwnerID, normalizedWorkerType)
	return filterNodeIDsByCapability(views, normalizedCapability)
}

func (s *Store) ListOnlineNodeIDsByCapability(capability string, now time.Time, offlineTTL time.Duration) []string {
	trimmed := normalizeLower(capability)
	if trimmed == "" || s == nil || s.queries == nil {
		return []string{}
	}

	views := s.listFilteredViews(StatusOnline, now, offlineTTL, "", "")
	return filterNodeIDsByCapability(views, trimmed)
}

func filterNodeIDsByCapability(views []WorkerView, normalizedCapability string) []string {
	nodeIDs := make([]string, 0, len(views))
	for _, view := range views {
		for _, capDecl := range view.Capabilities {
			if normalizeLower(capDecl.Name) == normalizedCapability {
				nodeIDs = append(nodeIDs, view.NodeID)
				break
			}
		}
	}
	sort.Strings(nodeIDs)
	return nodeIDs
}

func (s *Store) PruneOffline(now time.Time, offlineTTL time.Duration) int {
	if s == nil || s.queries == nil {
		return 0
	}

	rows, err := s.queries.DeleteOfflineRuntimeWorkers(context.Background(), now.Add(-offlineTTL).UnixMilli())
	if err != nil {
		return 0
	}
	return int(rows)
}
