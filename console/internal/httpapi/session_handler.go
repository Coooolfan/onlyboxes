package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onlyboxes/onlyboxes/console/internal/grpcserver"
)

const defaultSessionPageSize = 20

type renewSessionLeaseRequest struct {
	LeaseTTLSec int `json:"lease_ttl_sec"`
}

type sessionItem struct {
	AccountID      string    `json:"account_id"`
	SessionID      string    `json:"session_id"`
	WorkerID       string    `json:"worker_id"`
	Status         string    `json:"status"`
	LeaseExpiresAt time.Time `json:"lease_expires_at"`
	LastUsedAt     time.Time `json:"last_used_at"`
	CreatedAt      time.Time `json:"created_at"`
}

func (h *WorkerHandler) requireSessionTarget(c *gin.Context) (string, string, bool) {
	ownerID, ok := resolveScopedOwner(c, true, "session not found")
	if !ok {
		return "", "", false
	}
	if h.registry == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "session registry is unavailable"})
		return "", "", false
	}
	sessionID := strings.TrimSpace(c.Param("session_id"))
	if sessionID == "" {
		c.JSON(http.StatusNotFound, gin.H{"error": "session not found"})
		return "", "", false
	}
	return ownerID, sessionID, true
}

func (h *WorkerHandler) ListSessions(c *gin.Context) {
	ownerID, ok := resolveScopedOwner(c, false, "session not found")
	if !ok {
		return
	}
	if h.registry == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "session registry is unavailable"})
		return
	}

	page, pageSize, ok := parsePaginationQuery(c, defaultSessionPageSize, false)
	if !ok {
		return
	}

	views := h.registry.ListTerminalSessions(ownerID, h.nowFn())
	total := len(views)
	start, end := pageBounds(total, page, pageSize)

	items := make([]sessionItem, 0, end-start)
	for _, view := range views[start:end] {
		items = append(items, sessionItemFromView(view))
	}
	c.JSON(http.StatusOK, pagedResponse[sessionItem]{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	})
}

func (h *WorkerHandler) GetSession(c *gin.Context) {
	ownerID, sessionID, ok := h.requireSessionTarget(c)
	if !ok {
		return
	}
	view, found := h.registry.GetTerminalSession(ownerID, sessionID, h.nowFn())
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "session not found"})
		return
	}
	c.JSON(http.StatusOK, sessionItemFromView(view))
}

func (h *WorkerHandler) DeleteSession(c *gin.Context) {
	ownerID, sessionID, ok := h.requireSessionTarget(c)
	if !ok {
		return
	}
	deleted, err := h.registry.DeleteTerminalSession(ownerID, sessionID, h.nowFn())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete session"})
		return
	}
	if !deleted {
		c.JSON(http.StatusNotFound, gin.H{"error": "session not found"})
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *WorkerHandler) RenewSessionLease(c *gin.Context) {
	ownerID, sessionID, ok := h.requireSessionTarget(c)
	if !ok {
		return
	}
	req := renewSessionLeaseRequest{}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	if req.LeaseTTLSec <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "lease_ttl_sec must be positive"})
		return
	}

	view, err := h.registry.RenewTerminalSessionLease(
		c.Request.Context(),
		ownerID,
		sessionID,
		req.LeaseTTLSec,
	)
	if err != nil {
		switch {
		case errors.Is(err, grpcserver.ErrTerminalLeaseInvalid):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		case errors.Is(err, grpcserver.ErrTerminalSessionNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": "session not found"})
		case errors.Is(err, grpcserver.ErrTerminalSessionUnavailable), errors.Is(err, context.Canceled):
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "session is unavailable"})
		case errors.Is(err, context.DeadlineExceeded):
			c.JSON(http.StatusGatewayTimeout, gin.H{"error": "session lease renewal timed out"})
		default:
			var commandErr *grpcserver.CommandExecutionError
			if errors.As(err, &commandErr) && commandErr.Code == "invalid_payload" {
				c.JSON(http.StatusBadRequest, gin.H{"error": commandErr.Error()})
				return
			}
			c.JSON(http.StatusBadGateway, gin.H{"error": "failed to renew session lease"})
		}
		return
	}
	c.JSON(http.StatusOK, sessionItemFromView(view))
}

func sessionItemFromView(view grpcserver.TerminalSessionView) sessionItem {
	return sessionItem{
		AccountID:      view.AccountID,
		SessionID:      view.SessionID,
		WorkerID:       view.WorkerID,
		Status:         view.Status,
		LeaseExpiresAt: unixMilliTime(view.LeaseExpiresUnixMs),
		LastUsedAt:     unixMilliTime(view.LastUsedUnixMs),
		CreatedAt:      unixMilliTime(view.CreatedAtUnixMs),
	}
}

func unixMilliTime(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}
