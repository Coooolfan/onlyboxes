package registry

import (
	"maps"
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

func stripReservedWorkerLabels(input map[string]string) map[string]string {
	labels := maps.Clone(input)
	delete(labels, LabelOwnerIDKey)
	delete(labels, LabelWorkerTypeKey)
	return labels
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
	return nodeID[:min(len(nodeID), 8)]
}

func normalizeLower(value string) string {
	return strings.TrimSpace(strings.ToLower(value))
}
