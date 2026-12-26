package httpapi

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onlyboxes/onlyboxes/console/internal/grpcserver"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
)

const defaultStaleAfterSec = 30

type InflightStatsProvider interface {
	InflightStats() []grpcserver.WorkerInflightSnapshot
}

type workerStatsResponse struct {
	registry.WorkerStats
	StaleAfterSec int       `json:"stale_after_sec"`
	GeneratedAt   time.Time `json:"generated_at"`
}

type workerInflightResponse struct {
	Workers     []grpcserver.WorkerInflightSnapshot `json:"workers"`
	GeneratedAt time.Time                           `json:"generated_at"`
}

func (h *WorkerHandler) WorkerStats(c *gin.Context) {
	account, ok := requireSessionAccount(c)
	if !ok {
		return
	}

	staleAfterSec, ok := parsePositiveIntQuery(c, "stale_after_sec", defaultStaleAfterSec)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "stale_after_sec must be a positive integer"})
		return
	}

	now := h.nowFn()
	ownerID, workerType := "", ""
	if !account.IsAdmin {
		ownerID, workerType = account.AccountID, registry.WorkerTypeSys
	}
	stats := h.store.Stats(now, h.offlineTTL, time.Duration(staleAfterSec)*time.Second, ownerID, workerType)
	c.JSON(http.StatusOK, workerStatsResponse{
		WorkerStats:   stats,
		StaleAfterSec: staleAfterSec,
		GeneratedAt:   now,
	})
}

func (h *WorkerHandler) WorkerInflight(c *gin.Context) {
	account, ok := requireSessionAccount(c)
	if !ok {
		return
	}

	if h.inflightStats == nil {
		c.JSON(http.StatusOK, workerInflightResponse{
			Workers:     []grpcserver.WorkerInflightSnapshot{},
			GeneratedAt: h.nowFn(),
		})
		return
	}

	snapshots := h.inflightStats.InflightStats()
	allowedNodeIDs := map[string]struct{}{}
	if !account.IsAdmin {
		for _, nodeID := range h.store.ListNodeIDsByOwnerAndType(account.AccountID, registry.WorkerTypeSys) {
			allowedNodeIDs[strings.TrimSpace(nodeID)] = struct{}{}
		}
	}

	workers := make([]grpcserver.WorkerInflightSnapshot, 0, len(snapshots))
	for _, snap := range snapshots {
		if !account.IsAdmin {
			if _, ok := allowedNodeIDs[strings.TrimSpace(snap.NodeID)]; !ok {
				continue
			}
		}
		if snap.Capabilities == nil {
			snap.Capabilities = []grpcserver.CapabilityInflightEntry{}
		}
		workers = append(workers, snap)
	}
	c.JSON(http.StatusOK, workerInflightResponse{
		Workers:     workers,
		GeneratedAt: h.nowFn(),
	})
}
