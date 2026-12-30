package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/onlyboxes/onlyboxes/console/internal/grpcserver"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func invalidParamsError(message string) error {
	trimmed := strings.TrimSpace(message)
	if trimmed == "" {
		trimmed = "invalid params"
	}
	return &jsonrpc.Error{
		Code:    jsonrpc.CodeInvalidParams,
		Message: trimmed,
	}
}

func classifyEchoError(err error) (int, string) {
	var commandErr *grpcserver.CommandExecutionError
	switch {
	case errors.Is(err, grpcserver.ErrNoWorkerCapacity):
		return http.StatusTooManyRequests, "no online worker capacity for requested capability"
	case errors.Is(err, grpcserver.ErrNoEchoWorker):
		return http.StatusServiceUnavailable, "no online worker supports echo"
	case errors.Is(err, grpcserver.ErrEchoTimeout), errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "echo command timed out"
	case errors.As(err, &commandErr):
		return http.StatusBadGateway, commandErr.Error()
	default:
		return http.StatusBadGateway, "failed to execute echo command"
	}
}

func classifyTaskSubmitError(err error) (int, string) {
	var commandErr *grpcserver.CommandExecutionError
	switch {
	case errors.Is(err, grpcserver.ErrTaskRequestInProgress):
		return http.StatusConflict, "task request already in progress"
	case errors.Is(err, grpcserver.ErrNoCapabilityWorker):
		return http.StatusServiceUnavailable, "no online worker supports requested capability"
	case errors.Is(err, grpcserver.ErrTargetWorkerOffline):
		return http.StatusServiceUnavailable, grpcserver.ErrTargetWorkerOffline.Error()
	case errors.Is(err, grpcserver.ErrTargetWorkerCapabilityUnavailable):
		return http.StatusServiceUnavailable, grpcserver.ErrTargetWorkerCapabilityUnavailable.Error()
	case errors.Is(err, grpcserver.ErrNoWorkerCapacity):
		return http.StatusTooManyRequests, "no online worker capacity for requested capability"
	case errors.As(err, &commandErr):
		if strings.EqualFold(strings.TrimSpace(commandErr.Code), terminalExecSessionUnavailableCode) {
			return http.StatusServiceUnavailable, commandErr.Error()
		}
		return http.StatusBadGateway, commandErr.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "task timed out"
	case status.Code(err) == codes.InvalidArgument:
		return http.StatusBadRequest, status.Convert(err).Message()
	case status.Code(err) == codes.PermissionDenied:
		return http.StatusForbidden, status.Convert(err).Message()
	default:
		return http.StatusBadGateway, "failed to submit task"
	}
}

func mapMCPToolEchoError(err error) error {
	_, msg := classifyEchoError(err)
	return errors.New(msg)
}

func mapMCPToolTaskSubmitError(err error) error {
	_, msg := classifyTaskSubmitError(err)
	return errors.New(msg)
}

func formatTaskFailureError(task grpcserver.TaskSnapshot) error {
	errorCode := strings.TrimSpace(task.ErrorCode)
	errorMessage := strings.TrimSpace(task.ErrorMessage)

	switch {
	case errorCode != "" && errorMessage != "":
		return errors.New(errorCode + ": " + errorMessage)
	case errorMessage != "":
		return errors.New(errorMessage)
	case errorCode != "":
		return errors.New(errorCode)
	default:
		return errors.New("task failed")
	}
}

func boolPtr(value bool) *bool {
	return &value
}
