package httpapi

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
)

const (
	sandboxProviderName       = "onlyboxes"
	sandboxMetadataAPIVersion = "2026-05-25"
	defaultTerminalLeaseSec   = 60
)

type sandboxMetadataResponse struct {
	Provider     string                      `json:"provider"`
	APIVersion   string                      `json:"api_version"`
	Console      sandboxMetadataConsole      `json:"console"`
	Limits       sandboxMetadataLimits       `json:"limits"`
	Capabilities []sandboxMetadataCapability `json:"capabilities"`
	Workers      registry.WorkerStats        `json:"workers"`
}

type sandboxMetadataConsole struct {
	Version string `json:"version"`
}

type sandboxMetadataLimits struct {
	MaxTaskTimeoutMS        int `json:"max_task_timeout_ms"`
	MaxTaskWaitMS           int `json:"max_task_wait_ms"`
	MaxTerminalTimeoutMS    int `json:"max_terminal_timeout_ms"`
	DefaultTerminalLeaseSec int `json:"default_terminal_lease_sec"`
	MaxTerminalLeaseSec     int `json:"max_terminal_lease_sec"`
}

type sandboxMetadataCapability struct {
	Name        string `json:"name"`
	Available   bool   `json:"available"`
	OnlineNodes int    `json:"online_nodes"`
	MaxInflight int    `json:"max_inflight,omitempty"`
}

func (h *WorkerHandler) SandboxMetadata(c *gin.Context) {
	ownerID, ok := requireRequestOwnerID(c)
	if !ok {
		return
	}
	if h == nil || h.store == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "worker registry is unavailable"})
		return
	}

	now := h.nowFn()
	offlineTTL := h.offlineTTL
	response := sandboxMetadataResponse{
		Provider:   sandboxProviderName,
		APIVersion: sandboxMetadataAPIVersion,
		Console: sandboxMetadataConsole{
			Version: consoleVersion(),
		},
		Limits: sandboxMetadataLimits{
			MaxTaskTimeoutMS:        maxTaskTimeoutMS,
			MaxTaskWaitMS:           maxTaskWaitMS,
			MaxTerminalTimeoutMS:    maxTaskTimeoutMS,
			DefaultTerminalLeaseSec: defaultTerminalLeaseSec,
			MaxTerminalLeaseSec:     maxMCPTerminalLeaseSec,
		},
		Capabilities: h.sandboxCapabilityMetadata(ownerID, now, offlineTTL),
		Workers:      h.store.Stats(now, offlineTTL, time.Duration(defaultStaleAfterSec)*time.Second, "", ""),
	}
	c.JSON(http.StatusOK, response)
}

func (h *WorkerHandler) sandboxCapabilityMetadata(ownerID string, now time.Time, offlineTTL time.Duration) []sandboxMetadataCapability {
	capabilities := []string{
		"computerUse",
		"echo",
		"pythonExec",
		"readImage",
		"terminalExec",
		"terminalResource",
	}

	out := make([]sandboxMetadataCapability, 0, len(capabilities))
	for _, capability := range capabilities {
		onlineNodes := h.onlineNodeIDsForCapability(ownerID, capability, now, offlineTTL)
		out = append(out, sandboxMetadataCapability{
			Name:        capability,
			Available:   len(onlineNodes) > 0,
			OnlineNodes: len(onlineNodes),
			MaxInflight: h.maxInflightForCapability(onlineNodes, capability, now, offlineTTL),
		})
	}
	return out
}

func (h *WorkerHandler) onlineNodeIDsForCapability(ownerID string, capability string, now time.Time, offlineTTL time.Duration) []string {
	normalizedCapability := normalizeToolCapabilityKey(capability)
	switch normalizedCapability {
	case "computeruse", "readimage":
		trimmedOwner := strings.TrimSpace(ownerID)
		if trimmedOwner == "" {
			return []string{}
		}
		return h.store.ListOnlineNodeIDsByCapability(
			normalizedCapability,
			now,
			offlineTTL,
			trimmedOwner,
			registry.WorkerTypeSys,
		)
	default:
		return h.store.ListOnlineNodeIDsByCapability(normalizedCapability, now, offlineTTL, "", "")
	}
}

func (h *WorkerHandler) maxInflightForCapability(nodeIDs []string, capability string, now time.Time, offlineTTL time.Duration) int {
	maxInflight := 0
	normalizedCapability := normalizeToolCapabilityKey(capability)
	for _, nodeID := range nodeIDs {
		worker, ok := h.store.GetByNodeID(nodeID, now, offlineTTL)
		if !ok {
			continue
		}
		for _, capDecl := range worker.Capabilities {
			if normalizeToolCapabilityKey(capDecl.Name) != normalizedCapability {
				continue
			}
			if int(capDecl.MaxInflight) > maxInflight {
				maxInflight = int(capDecl.MaxInflight)
			}
		}
	}
	return maxInflight
}
