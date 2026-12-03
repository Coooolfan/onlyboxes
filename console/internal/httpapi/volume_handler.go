package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onlyboxes/onlyboxes/console/internal/grpcserver"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
)

type volumeItem struct {
	VolumeID  string    `json:"volume_id"`
	Status    string    `json:"status"`
	SizeBytes int64     `json:"size_bytes,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	ErrorCode string    `json:"error_code,omitempty"`
}

func volumeItemFromRecord(record sqlc.PersistentVolume) volumeItem {
	return volumeItem{
		VolumeID: record.VolumeID, Status: record.Status, SizeBytes: record.SizeBytes,
		CreatedAt: time.UnixMilli(record.CreatedAtUnixMs).UTC(),
		UpdatedAt: time.UnixMilli(record.UpdatedAtUnixMs).UTC(),
		ErrorCode: record.LastError,
	}
}

func (h *WorkerHandler) volumeOwner(c *gin.Context) (string, bool) {
	owner, ok := requireRequestOwnerID(c)
	if ok && h.registry == nil {
		writeVolumeError(c, grpcserver.ErrVolumeWorkerUnavailable)
		return "", false
	}
	return owner, ok
}

func (h *WorkerHandler) CreateVolume(c *gin.Context) {
	owner, ok := h.volumeOwner(c)
	if !ok {
		return
	}
	var req struct {
		VolumeID string `json:"volume_id"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil || decoder.Decode(new(any)) != io.EOF {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body", "code": "invalid_request"})
		return
	}
	record, err := h.registry.CreateVolume(c.Request.Context(), owner, req.VolumeID)
	if err != nil {
		writeVolumeError(c, err)
		return
	}
	if record.Status == "deleting" {
		writeVolumeError(c, grpcserver.ErrVolumeNotReady)
		return
	}
	responseStatus := http.StatusOK
	if record.Status == "creating" {
		responseStatus = http.StatusAccepted
	}
	c.Header("Location", volumeStatusURL(record.VolumeID))
	c.JSON(responseStatus, volumeItemFromRecord(record))
}

func (h *WorkerHandler) ListVolumes(c *gin.Context) {
	owner, ok := h.volumeOwner(c)
	if !ok {
		return
	}
	page, validPage := parsePositiveIntQuery(c, "page", 1)
	size, validSize := parsePositiveIntQuery(c, "page_size", defaultSessionPageSize)
	if !validPage || !validSize || size > maxPageSize || int64(page-1) > (1<<63-1)/int64(size) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid pagination", "code": "invalid_request"})
		return
	}
	rows, total, err := h.registry.ListVolumes(c.Request.Context(), owner, int64(size), int64(page-1)*int64(size))
	if err != nil {
		writeVolumeError(c, err)
		return
	}
	items := make([]volumeItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, volumeItemFromRecord(row))
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total, "page": page, "page_size": size})
}

func (h *WorkerHandler) GetVolume(c *gin.Context) {
	owner, ok := h.volumeOwner(c)
	if !ok {
		return
	}
	row, err := h.registry.GetVolume(c.Request.Context(), owner, c.Param("volume_id"))
	if err != nil {
		writeVolumeError(c, err)
		return
	}
	c.JSON(http.StatusOK, volumeItemFromRecord(row))
}

func (h *WorkerHandler) DeleteVolume(c *gin.Context) {
	owner, ok := h.volumeOwner(c)
	if !ok {
		return
	}
	id := c.Param("volume_id")
	if err := h.registry.DeleteVolume(c.Request.Context(), owner, id); err != nil {
		writeVolumeError(c, err)
		return
	}
	c.Header("Location", volumeStatusURL(id))
	c.JSON(http.StatusAccepted, gin.H{"volume_id": id, "status": "deleting"})
}

func volumeStatusURL(id string) string {
	return "/api/v1/volumes/" + url.PathEscape(id)
}

func writeVolumeError(c *gin.Context, err error) {
	code := "volume_operation_failed"
	httpStatus := http.StatusInternalServerError
	switch {
	case errors.Is(err, grpcserver.ErrVolumeNotFound):
		code, httpStatus = "volume_not_found", http.StatusNotFound
	case errors.Is(err, grpcserver.ErrVolumeInUse):
		code, httpStatus = "volume_in_use", http.StatusConflict
	case errors.Is(err, grpcserver.ErrVolumeNotReady):
		code, httpStatus = "volume_not_ready", http.StatusConflict
	case errors.Is(err, grpcserver.ErrInvalidVolumeID):
		code, httpStatus = "invalid_volume_id", http.StatusBadRequest
	case errors.Is(err, grpcserver.ErrVolumeWorkerUnavailable):
		code, httpStatus = "volume_worker_unavailable", http.StatusServiceUnavailable
	default:
		slog.Error("volume API operation failed", "error", err)
		err = errors.New("volume operation failed")
	}
	c.JSON(httpStatus, gin.H{"error": err.Error(), "code": code})
}
