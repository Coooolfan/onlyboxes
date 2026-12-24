package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onlyboxes/onlyboxes/console/internal/grpcserver"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
)

const (
	defaultEchoTimeoutMS               = 5000
	minEchoTimeoutMS                   = 1
	maxEchoTimeoutMS                   = 60000
	defaultTerminalTimeoutMS           = defaultTaskTimeoutMS
	minTerminalTimeoutMS               = 1
	maxTerminalTimeoutMS               = maxTaskTimeoutMS
	defaultComputerUseTimeoutMS        = defaultTaskTimeoutMS
	minComputerUseTimeoutMS            = 1
	maxComputerUseTimeoutMS            = maxTaskTimeoutMS
	terminalExecCapability             = "terminalExec"
	computerUseCapability              = "computerUse"
	terminalExecSessionNotFoundCode    = "session_not_found"
	terminalExecSessionBusyCode        = "session_busy"
	terminalExecSessionCapacityCode    = "session_capacity_exceeded"
	terminalExecSessionUnavailableCode = "session_unavailable"
	terminalExecInvalidPayloadCode     = "invalid_payload"
	terminalTaskNoWorkerCode           = "no_worker"
	terminalTaskNoCapacityCode         = "no_capacity"
	terminalTaskTimeoutCode            = "timeout"
)

type CommandDispatcher interface {
	DispatchEcho(ctx context.Context, message string, timeout time.Duration) (string, error)
	SubmitTask(ctx context.Context, req grpcserver.SubmitTaskRequest) (grpcserver.SubmitTaskResult, error)
	GetTask(taskID string, ownerID string) (grpcserver.TaskSnapshot, bool)
	CancelTask(taskID string, ownerID string) (grpcserver.TaskSnapshot, error)
}

type echoCommandRequest struct {
	Message   string `json:"message"`
	TimeoutMS *int   `json:"timeout_ms,omitempty"`
}

type echoCommandResponse struct {
	Message string `json:"message"`
}

type terminalCommandRequest struct {
	grpcserver.TerminalExecPayload
	TimeoutMS *int   `json:"timeout_ms,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

type computerUseCommandRequest struct {
	Command   string          `json:"command"`
	WorkerID  json.RawMessage `json:"worker_id,omitempty"`
	TimeoutMS *int            `json:"timeout_ms,omitempty"`
	RequestID string          `json:"request_id,omitempty"`
}

type computerUsePayload struct {
	Command  string `json:"command,omitempty"`
	WorkerID string `json:"worker_id,omitempty"`
}

type terminalCommandResponse struct {
	SessionID          string `json:"session_id"`
	Created            bool   `json:"created"`
	Stdout             string `json:"stdout"`
	Stderr             string `json:"stderr"`
	ExitCode           int    `json:"exit_code"`
	StdoutTruncated    bool   `json:"stdout_truncated"`
	StderrTruncated    bool   `json:"stderr_truncated"`
	LeaseExpiresUnixMS int64  `json:"lease_expires_unix_ms"`
}

type computerUseResult struct {
	WorkerList      []computerUseWorkerItem `json:"worker_list,omitempty"`
	Stdout          string                  `json:"stdout"`
	Stderr          string                  `json:"stderr"`
	ExitCode        int                     `json:"exit_code"`
	StdoutTruncated bool                    `json:"stdout_truncated"`
	StderrTruncated bool                    `json:"stderr_truncated"`
}

func (r computerUseResult) MarshalJSON() ([]byte, error) {
	if r.WorkerList != nil {
		return json.Marshal(struct {
			WorkerList []computerUseWorkerItem `json:"worker_list"`
		}{WorkerList: r.WorkerList})
	}
	type executionResult computerUseResult
	return json.Marshal(executionResult(r))
}

type computerUseCommandResponse = computerUseResult

type computerUseWorkerItem struct {
	WorkerID     string                           `json:"worker_id"`
	NodeName     string                           `json:"node_name"`
	Status       registry.WorkerStatus            `json:"status"`
	Capabilities []registry.CapabilityDeclaration `json:"capabilities"`
}

func (h *WorkerHandler) EchoCommand(c *gin.Context) {
	if h.dispatcher == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "echo command dispatcher is unavailable"})
		return
	}

	var req echoCommandRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	if strings.TrimSpace(req.Message) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "message is required"})
		return
	}
	timeout, errMsg := parseTimeoutMS(req.TimeoutMS, defaultEchoTimeoutMS, minEchoTimeoutMS, maxEchoTimeoutMS)
	if errMsg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": errMsg})
		return
	}

	result, err := h.dispatcher.DispatchEcho(c.Request.Context(), req.Message, timeout)
	if err != nil {
		var commandErr *grpcserver.CommandExecutionError
		switch {
		case errors.Is(err, grpcserver.ErrNoWorkerCapacity):
			c.JSON(http.StatusTooManyRequests, gin.H{"error": "no online worker capacity for requested capability"})
		case errors.Is(err, grpcserver.ErrNoEchoWorker):
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "no online worker supports echo"})
		case errors.Is(err, grpcserver.ErrEchoTimeout), errors.Is(err, context.DeadlineExceeded):
			c.JSON(http.StatusGatewayTimeout, gin.H{"error": "echo command timed out"})
		case errors.As(err, &commandErr):
			c.JSON(http.StatusBadGateway, gin.H{"error": commandErr.Error()})
		default:
			c.JSON(http.StatusBadGateway, gin.H{"error": "failed to execute echo command"})
		}
		return
	}

	c.JSON(http.StatusOK, echoCommandResponse{Message: result})
}

func execSyncCommand[Res any](
	h *WorkerHandler,
	c *gin.Context,
	ownerID string,
	capability string,
	payload any,
	timeout time.Duration,
	requestID string,
	defaultFailMsg string,
	includeTerminalCodes bool,
) {
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to encode " + capability + " payload"})
		return
	}
	taskResult, err := h.dispatcher.SubmitTask(c.Request.Context(), grpcserver.SubmitTaskRequest{
		Capability: capability,
		InputJSON:  payloadJSON,
		Mode:       grpcserver.TaskModeSync,
		Timeout:    timeout,
		RequestID:  strings.TrimSpace(requestID),
		OwnerID:    ownerID,
	})
	if err != nil {
		h.writeTaskSubmitError(c, err)
		return
	}
	if !taskResult.Completed {
		c.JSON(http.StatusGatewayTimeout, gin.H{"error": "task timed out"})
		return
	}

	task := taskResult.Task
	switch task.Status {
	case grpcserver.TaskStatusSucceeded:
		var response Res
		if err := json.Unmarshal(task.ResultJSON, &response); err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": "invalid " + capability + " result payload"})
			return
		}
		c.JSON(http.StatusOK, response)
	case grpcserver.TaskStatusTimeout:
		c.JSON(http.StatusGatewayTimeout, gin.H{"error": "task timed out"})
	case grpcserver.TaskStatusCanceled:
		c.JSON(http.StatusConflict, gin.H{"error": "task canceled"})
	case grpcserver.TaskStatusFailed:
		statusCode, message := mapSyncCommandFailure(task, defaultFailMsg, includeTerminalCodes)
		c.JSON(statusCode, gin.H{"error": message})
	default:
		c.JSON(http.StatusBadGateway, gin.H{"error": "unexpected task status"})
	}
}

func (h *WorkerHandler) TerminalCommand(c *gin.Context) {
	if h.dispatcher == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "task dispatcher is unavailable"})
		return
	}
	ownerID, ok := requireRequestOwnerID(c)
	if !ok {
		return
	}

	var req terminalCommandRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	if strings.TrimSpace(req.Command) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "command is required"})
		return
	}
	timeout, errMsg := parseTimeoutMS(req.TimeoutMS, defaultTerminalTimeoutMS, minTerminalTimeoutMS, maxTerminalTimeoutMS)
	if errMsg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": errMsg})
		return
	}

	req.SessionID = strings.TrimSpace(req.SessionID)
	execSyncCommand[terminalCommandResponse](h, c, ownerID, terminalExecCapability, req.TerminalExecPayload, timeout, req.RequestID, "terminal command failed", true)
}

func (h *WorkerHandler) ComputerUseCommand(c *gin.Context) {
	if h.dispatcher == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "task dispatcher is unavailable"})
		return
	}
	ownerID, ok := requireRequestOwnerID(c)
	if !ok {
		return
	}

	var req computerUseCommandRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	workerID := ""
	if len(req.WorkerID) != 0 {
		if err := json.Unmarshal(req.WorkerID, &workerID); err != nil || strings.TrimSpace(workerID) == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "worker_id is invalid"})
			return
		}
		workerID = strings.TrimSpace(workerID)
		if strings.TrimSpace(req.Command) == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "command is required"})
			return
		}
	}
	timeout, errMsg := parseTimeoutMS(req.TimeoutMS, defaultComputerUseTimeoutMS, minComputerUseTimeoutMS, maxComputerUseTimeoutMS)
	if errMsg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": errMsg})
		return
	}

	execSyncCommand[computerUseCommandResponse](h, c, ownerID, computerUseCapability, computerUsePayload{Command: req.Command, WorkerID: workerID}, timeout, req.RequestID, "computerUse command failed", false)
}

func mapSyncCommandFailure(task grpcserver.TaskSnapshot, defaultMessage string, includeTerminalCodes bool) (int, string) {
	code := strings.TrimSpace(task.ErrorCode)
	message := strings.TrimSpace(task.ErrorMessage)
	if message == "" {
		message = defaultMessage
	}

	if includeTerminalCodes {
		if status := volumeErrorStatus(code); status != 0 {
			return status, message
		}
		switch code {
		case terminalExecSessionNotFoundCode:
			return http.StatusNotFound, message
		case terminalExecSessionCapacityCode:
			return http.StatusTooManyRequests, message
		case terminalExecSessionUnavailableCode:
			return http.StatusServiceUnavailable, message
		}
	}
	switch code {
	case terminalExecSessionBusyCode:
		return http.StatusConflict, message
	case terminalTaskNoWorkerCode:
		return http.StatusServiceUnavailable, "no online worker supports requested capability"
	case terminalTaskNoCapacityCode:
		return http.StatusTooManyRequests, "no online worker capacity for requested capability"
	case terminalExecInvalidPayloadCode:
		return http.StatusBadRequest, message
	case terminalTaskTimeoutCode, "deadline_exceeded":
		return http.StatusGatewayTimeout, message
	default:
		return http.StatusBadGateway, message
	}
}
