package registry

import (
	"database/sql"
	"maps"
	"slices"
	"strings"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
)

const (
	LabelOwnerIDKey    = "obx.owner_id"
	LabelWorkerTypeKey = "obx.worker_type"

	WorkerTypeNormal = "normal"
	WorkerTypeSys    = "worker-sys"
)

func statusOf(lastSeenAt time.Time, now time.Time, offlineTTL time.Duration) WorkerStatus {
	if now.Sub(lastSeenAt) <= offlineTTL {
		return StatusOnline
	}
	return StatusOffline
}

func cloneProtoCapabilities(capabilities []*registryv1.CapabilityDeclaration) []CapabilityDeclaration {
	if len(capabilities) == 0 {
		return []CapabilityDeclaration{}
	}
	cloned := make([]CapabilityDeclaration, 0, len(capabilities))
	for _, capability := range capabilities {
		if capability == nil {
			continue
		}
		name := strings.TrimSpace(capability.GetName())
		if name == "" {
			continue
		}
		maxInflight := capability.GetMaxInflight()
		if maxInflight <= 0 {
			maxInflight = DefaultCapabilityMaxInflight
		}
		cloned = append(cloned, CapabilityDeclaration{
			Name:        name,
			MaxInflight: maxInflight,
		})
	}
	return cloned
}

func cloneCapabilities(capabilities []CapabilityDeclaration) []CapabilityDeclaration {
	if len(capabilities) == 0 {
		return []CapabilityDeclaration{}
	}
	return slices.Clone(capabilities)
}

func cloneMap(input map[string]string) map[string]string {
	if len(input) == 0 {
		return map[string]string{}
	}
	return maps.Clone(input)
}

func stripReservedWorkerLabels(input map[string]string) map[string]string {
	labels := cloneMap(input)
	delete(labels, LabelOwnerIDKey)
	delete(labels, LabelWorkerTypeKey)
	return labels
}

func nullableOwnerID(ownerID string) sql.NullString {
	trimmed := strings.TrimSpace(ownerID)
	if trimmed == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: trimmed, Valid: true}
}

func NormalizeWorkerType(workerType string) string {
	switch normalizeLower(workerType) {
	case WorkerTypeNormal:
		return WorkerTypeNormal
	case WorkerTypeSys:
		return WorkerTypeSys
	default:
		return ""
	}
}

func shortNodeID(nodeID string) string {
	if len(nodeID) <= 8 {
		return nodeID
	}
	return nodeID[:8]
}

func normalizeLower(value string) string {
	return strings.TrimSpace(strings.ToLower(value))
}
