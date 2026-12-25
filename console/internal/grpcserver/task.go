package grpcserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/onlyboxes/onlyboxes/api/volumeproto"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	defaultTaskWait            = 1500 * time.Millisecond
	defaultTaskTimeout         = 60 * time.Second
	maxTaskWait                = 60 * time.Second
	maxTaskTimeout             = 10 * time.Minute
	inlineTaskPruneMinInterval = 15 * time.Second
	defaultTaskNoWorkerCode    = "no_worker"
	defaultTaskNoCapacityCode  = "no_capacity"
	defaultTaskCanceledCode    = "canceled"
	defaultTaskTimeoutCode     = "timeout"
	defaultTaskDispatchErrCode = "dispatch_failed"
	defaultTaskPersistErrCode  = "persistence_error"
)

var ErrTaskNotFound = errors.New("task not found")
var ErrTaskTerminal = errors.New("task already completed")
var ErrTaskTransitionNotApplied = errors.New("task state transition was not applied")

type TaskMode string

const (
	TaskModeSync  TaskMode = "sync"
	TaskModeAsync TaskMode = "async"
	TaskModeAuto  TaskMode = "auto"
)

type TaskStatus string

const (
	TaskStatusQueued    TaskStatus = "queued"
	TaskStatusRunning   TaskStatus = "running"
	TaskStatusSucceeded TaskStatus = "succeeded"
	TaskStatusFailed    TaskStatus = "failed"
	TaskStatusTimeout   TaskStatus = "timeout"
	TaskStatusCanceled  TaskStatus = "canceled"
)

type SubmitTaskRequest struct {
	Capability string
	InputJSON  []byte
	Mode       TaskMode
	Wait       time.Duration
	Timeout    time.Duration
	RequestID  string
	OwnerID    string
}

type SubmitTaskResult struct {
	Task      TaskSnapshot
	Completed bool
}

type TaskSnapshot struct {
	TaskID       string
	RequestID    string
	CommandID    string
	Capability   string
	Status       TaskStatus
	ResultJSON   []byte
	ErrorCode    string
	ErrorMessage string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	DeadlineAt   time.Time
	CompletedAt  *time.Time
}

type taskRecord struct {
	ownerID    string
	cancel     context.CancelFunc
	cancelOnce sync.Once
	done       chan struct{}
	doneOnce   sync.Once
}

func ParseTaskMode(raw string) (TaskMode, error) {
	trimmed := strings.TrimSpace(strings.ToLower(raw))
	if trimmed == "" {
		return TaskModeAuto, nil
	}
	switch TaskMode(trimmed) {
	case TaskModeSync, TaskModeAsync, TaskModeAuto:
		return TaskMode(trimmed), nil
	default:
		return "", fmt.Errorf("mode must be one of sync|async|auto")
	}
}

func (s *RegistryService) SubmitTask(ctx context.Context, req SubmitTaskRequest) (SubmitTaskResult, error) {
	capability := normalizeCapability(req.Capability)
	if capability == "" {
		return SubmitTaskResult{}, status.Error(codes.InvalidArgument, "capability is required")
	}
	if capability == taskCapabilityTerminalProxy || capability == taskCapabilityTerminalLeaseRenew || capability == volumeproto.CapabilityNormalized {
		return SubmitTaskResult{}, status.Error(codes.PermissionDenied, "capability is internal")
	}
	ownerID := normalizeTaskOwnerID(req.OwnerID)
	if ownerID == "" {
		return SubmitTaskResult{}, status.Error(codes.InvalidArgument, "owner_id is required")
	}

	mode, err := ParseTaskMode(string(req.Mode))
	if err != nil {
		return SubmitTaskResult{}, status.Error(codes.InvalidArgument, err.Error())
	}

	inputJSON := append([]byte(nil), req.InputJSON...)
	if len(inputJSON) == 0 {
		inputJSON = []byte("{}")
	}
	if !json.Valid(inputJSON) {
		return SubmitTaskResult{}, status.Error(codes.InvalidArgument, "input must be valid JSON")
	}
	intent := terminalSessionIntentForTaskInput(capability, inputJSON)
	prepared, err := s.prepareTaskInput(capability, ownerID, inputJSON)
	if err != nil {
		return SubmitTaskResult{}, err
	}
	inputJSON = prepared.inputJSON
	dispatchCapability := prepared.dispatchCapability
	scopedInputJSON, err := s.scopeTaskInputByOwner(dispatchCapability, ownerID, inputJSON)
	if err != nil {
		return SubmitTaskResult{}, err
	}
	inputJSON = scopedInputJSON

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = defaultTaskTimeout
	}
	if timeout > maxTaskTimeout {
		return SubmitTaskResult{}, status.Error(codes.InvalidArgument, "timeout exceeds maximum allowed value")
	}

	wait := req.Wait
	if wait <= 0 {
		wait = defaultTaskWait
	}
	if wait > maxTaskWait {
		return SubmitTaskResult{}, status.Error(codes.InvalidArgument, "wait exceeds maximum allowed value")
	}
	if mode == TaskModeAuto && wait > timeout {
		wait = timeout
	}
	s.maybePruneExpiredTasks(s.nowFn())

	requestID := strings.TrimSpace(req.RequestID)
	requestKey := taskRequestScopeKey(ownerID, requestID)
	requestReserved := false
	if requestID != "" {
		reserved := func() bool {
			s.tasksMu.Lock()
			defer s.tasksMu.Unlock()
			if _, exists := s.taskRequestReservations[requestKey]; exists {
				return false
			}
			s.taskRequestReservations[requestKey] = struct{}{}
			return true
		}()
		if !reserved {
			return SubmitTaskResult{}, ErrTaskRequestInProgress
		}
		requestReserved = true
		defer func() {
			if !requestReserved {
				return
			}
			func() {
				s.tasksMu.Lock()
				defer s.tasksMu.Unlock()
				delete(s.taskRequestReservations, requestKey)
			}()
		}()
		existing, _, found := s.getTaskByOwnerAndRequest(ownerID, requestID)
		if found {
			return s.resolveSubmitTaskResult(ctx, existing.TaskID, s.getTaskRuntime(existing.TaskID), mode, wait)
		}
	}

	if prepared.immediateResult == nil {
		var availabilityErr error
		if prepared.targetNodeID != "" {
			availabilityErr = s.checkTargetCapabilityAvailability(prepared.targetNodeID, dispatchCapability)
		} else {
			availabilityErr = s.checkCapabilityAvailability(dispatchCapability, ownerID)
		}
		if availabilityErr != nil {
			return SubmitTaskResult{}, availabilityErr
		}
	}

	taskID, err := s.newTaskIDFn()
	if err != nil {
		return SubmitTaskResult{}, status.Error(codes.Internal, "failed to create task_id")
	}
	now := s.nowFn()

	insertErr := s.taskQueries().InsertTask(context.Background(), sqlc.InsertTaskParams{
		TaskID:            taskID,
		OwnerID:           ownerID,
		RequestID:         requestID,
		Capability:        capability,
		InputJson:         string(inputJSON),
		Status:            string(TaskStatusQueued),
		CommandID:         "",
		ResultJson:        "",
		ErrorCode:         "",
		ErrorMessage:      "",
		CreatedAtUnixMs:   now.UnixMilli(),
		UpdatedAtUnixMs:   now.UnixMilli(),
		DeadlineAtUnixMs:  now.Add(timeout).UnixMilli(),
		CompletedAtUnixMs: 0,
		ExpiresAtUnixMs:   0,
	})
	if insertErr != nil {
		if requestID != "" && isTaskOwnerRequestConflict(insertErr) {
			existing, _, found := s.getTaskByOwnerAndRequest(ownerID, requestID)
			if found {
				return s.resolveSubmitTaskResult(ctx, existing.TaskID, s.getTaskRuntime(existing.TaskID), mode, wait)
			}
		}
		return SubmitTaskResult{}, status.Error(codes.Internal, "failed to create task")
	}
	if prepared.immediateResult != nil {
		if err := s.finishTask(taskID, TaskStatusSucceeded, prepared.immediateResult, "", "", now); err != nil {
			return SubmitTaskResult{}, status.Error(codes.Internal, "failed to complete task")
		}
		if requestReserved {
			s.tasksMu.Lock()
			delete(s.taskRequestReservations, requestKey)
			s.tasksMu.Unlock()
			requestReserved = false
		}
		completed, _, found := s.getTaskByID(taskID)
		if !found {
			return SubmitTaskResult{}, status.Error(codes.Internal, "failed to load completed task")
		}
		return SubmitTaskResult{Task: completed, Completed: true}, nil
	}

	taskCtx, taskCancel := context.WithTimeout(context.Background(), timeout)
	runtimeRecord := &taskRecord{
		ownerID: ownerID,
		cancel:  taskCancel,
		done:    make(chan struct{}),
	}
	s.setTaskRuntime(taskID, runtimeRecord)
	if requestReserved {
		func() {
			s.tasksMu.Lock()
			defer s.tasksMu.Unlock()
			delete(s.taskRequestReservations, requestKey)
		}()
		requestReserved = false
	}

	go s.executeTask(taskCtx, taskID, ownerID, dispatchCapability, inputJSON, intent, prepared.targetNodeID)
	return s.resolveSubmitTaskResult(ctx, taskID, runtimeRecord, mode, wait)
}

func (s *RegistryService) GetTask(taskID string, ownerID string) (TaskSnapshot, bool) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return TaskSnapshot{}, false
	}
	normalizedOwnerID := normalizeTaskOwnerID(ownerID)
	snapshot, taskOwnerID, found := s.getTaskByID(taskID)
	if !found || taskOwnerID != normalizedOwnerID {
		return TaskSnapshot{}, false
	}
	return snapshot, true
}

func (s *RegistryService) CancelTask(taskID string, ownerID string) (TaskSnapshot, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return TaskSnapshot{}, ErrTaskNotFound
	}
	normalizedOwnerID := normalizeTaskOwnerID(ownerID)
	current, currentOwnerID, found := s.getTaskByID(taskID)
	if !found || currentOwnerID != normalizedOwnerID {
		return TaskSnapshot{}, ErrTaskNotFound
	}
	if isTaskTerminal(current.Status) {
		return current, ErrTaskTerminal
	}

	now := s.nowFn()
	if err := s.finishTask(taskID, TaskStatusCanceled, nil, defaultTaskCanceledCode, "task canceled", now); err != nil {
		if errors.Is(err, ErrTaskTransitionNotApplied) {
			latest, latestOwnerID, found := s.getTaskByID(taskID)
			if !found || latestOwnerID != normalizedOwnerID {
				return TaskSnapshot{}, ErrTaskNotFound
			}
			if isTaskTerminal(latest.Status) {
				return latest, ErrTaskTerminal
			}
		}
		return TaskSnapshot{}, err
	}
	updated, _, found := s.getTaskByID(taskID)
	if !found {
		return TaskSnapshot{}, ErrTaskNotFound
	}
	return updated, nil
}

func (s *RegistryService) resolveSubmitTaskResult(
	ctx context.Context,
	taskID string,
	runtime *taskRecord,
	mode TaskMode,
	wait time.Duration,
) (SubmitTaskResult, error) {
	if strings.TrimSpace(taskID) == "" {
		return SubmitTaskResult{}, ErrTaskNotFound
	}

	snapshotNow := func() (SubmitTaskResult, error) {
		snapshot, _, found := s.getTaskByID(taskID)
		if !found {
			return SubmitTaskResult{}, ErrTaskNotFound
		}
		return SubmitTaskResult{Task: snapshot, Completed: isTaskTerminal(snapshot.Status)}, nil
	}

	snap, err := snapshotNow()
	if err != nil {
		return SubmitTaskResult{}, err
	}
	if mode == TaskModeAsync || snap.Completed {
		return snap, nil
	}

	waitDone := func(waitDuration time.Duration) error {
		if runtime == nil {
			return nil
		}
		if waitDuration <= 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-runtime.done:
				return nil
			}
		}
		timer := time.NewTimer(waitDuration)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-runtime.done:
			return nil
		case <-timer.C:
			return nil
		}
	}

	switch mode {
	case TaskModeSync:
		if err := waitDone(0); err != nil {
			return SubmitTaskResult{}, err
		}
		return snapshotNow()
	case TaskModeAuto:
		if err := waitDone(wait); err != nil {
			return SubmitTaskResult{}, err
		}
		return snapshotNow()
	default:
		return SubmitTaskResult{}, status.Error(codes.InvalidArgument, "unsupported mode")
	}
}

func (s *RegistryService) handleTaskTransitionError(taskID, stage, msg string, err error) {
	if err == nil || errors.Is(err, ErrTaskTransitionNotApplied) {
		return
	}
	slog.Error(msg, "task_id", taskID, "error", err)
	if failErr := s.failTaskOnPersistenceError(taskID, stage, err); failErr != nil {
		slog.Error("failed to persist fallback task failure", "task_id", taskID, "stage", stage, "error", failErr)
	}
}

func (s *RegistryService) executeTask(
	ctx context.Context,
	taskID string,
	ownerID string,
	capability string,
	inputJSON []byte,
	intent terminalSessionIntent,
	targetNodeID string,
) {
	defer s.completeTaskRuntime(taskID)

	if err := s.markTaskDispatched(taskID); err != nil {
		s.handleTaskTransitionError(taskID, "mark_dispatched", "failed to mark task dispatched", err)
		return
	}
	var markRunningErr error
	outcome, err := s.dispatchCommand(ctx, capability, inputJSON, 0, dispatchOptions{
		ownerID:               ownerID,
		taskID:                taskID,
		terminalSessionIntent: intent,
		targetNodeID:          targetNodeID,
		onDispatched: func(commandID string) error {
			markRunningErr = s.markTaskRunning(taskID, commandID)
			if markRunningErr != nil {
				runtime := s.getTaskRuntime(taskID)
				if runtime != nil && runtime.cancel != nil {
					runtime.cancelOnce.Do(runtime.cancel)
				}
			}
			return markRunningErr
		},
	})
	if markRunningErr != nil {
		s.handleTaskTransitionError(taskID, "mark_running", "failed to mark task running", markRunningErr)
		return
	}
	if err != nil {
		s.handleTaskTransitionError(taskID, "finish_error", "failed to mark task terminal after dispatch error", s.finishTaskWithError(taskID, err))
		return
	}
	if outcome.err != nil {
		s.handleTaskTransitionError(taskID, "finish_error", "failed to mark task terminal after worker error", s.finishTaskWithError(taskID, outcome.err))
		return
	}

	resultPayload := append([]byte(nil), outcome.payloadJSON...)
	if len(resultPayload) == 0 && strings.TrimSpace(outcome.message) != "" {
		resultPayload = buildEchoPayload(outcome.message)
	}
	completedAt := outcome.completedAt
	if completedAt.IsZero() {
		completedAt = s.nowFn()
	}
	if !json.Valid(resultPayload) {
		resultPayload = buildEchoPayload(string(resultPayload))
	}

	scopedResultPayload, scopedOK := s.restoreTaskResultOwnerScope(ownerID, capability, resultPayload)
	if !scopedOK {
		s.handleTaskTransitionError(taskID, "finish_invalid_payload", "failed to mark task invalid scoped payload",
			s.finishTask(taskID, TaskStatusFailed, nil, taskOwnerScopeInvalidPayloadCode, taskOwnerScopeInvalidPayloadMessage, completedAt))
		return
	}
	s.handleTaskTransitionError(taskID, "finish_succeeded", "failed to mark task succeeded",
		s.finishTask(taskID, TaskStatusSucceeded, scopedResultPayload, "", "", completedAt))
}

func (s *RegistryService) markTaskDispatched(taskID string) error {
	if strings.TrimSpace(taskID) == "" {
		return errors.New("task_id is required")
	}
	queries := s.taskQueries()
	if queries == nil {
		return errors.New("task store is unavailable")
	}
	rows, err := queries.MarkTaskDispatched(context.Background(), sqlc.MarkTaskDispatchedParams{
		UpdatedAtUnixMs: s.nowFn().UnixMilli(),
		TaskID:          taskID,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return fmt.Errorf("%w: task %s transition to dispatched", ErrTaskTransitionNotApplied, taskID)
	}
	return nil
}

func (s *RegistryService) markTaskRunning(taskID string, commandID string) error {
	if strings.TrimSpace(taskID) == "" {
		return errors.New("task_id is required")
	}
	queries := s.taskQueries()
	if queries == nil {
		return errors.New("task store is unavailable")
	}
	rows, err := queries.MarkTaskRunning(context.Background(), sqlc.MarkTaskRunningParams{
		CommandID:       strings.TrimSpace(commandID),
		UpdatedAtUnixMs: s.nowFn().UnixMilli(),
		TaskID:          taskID,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return fmt.Errorf("%w: task %s transition to running", ErrTaskTransitionNotApplied, taskID)
	}
	return nil
}

func (s *RegistryService) finishTaskWithError(taskID string, err error) error {
	now := s.nowFn()
	var commandErr *CommandExecutionError
	switch {
	case errors.Is(err, ErrNoCapabilityWorker):
		return s.finishTask(taskID, TaskStatusFailed, nil, defaultTaskNoWorkerCode, "no online worker supports capability", now)
	case errors.Is(err, ErrTargetWorkerOffline):
		return s.finishTask(taskID, TaskStatusFailed, nil, defaultTaskNoWorkerCode, ErrTargetWorkerOffline.Error(), now)
	case errors.Is(err, ErrTargetWorkerCapabilityUnavailable):
		return s.finishTask(taskID, TaskStatusFailed, nil, defaultTaskNoWorkerCode, ErrTargetWorkerCapabilityUnavailable.Error(), now)
	case errors.Is(err, ErrNoWorkerCapacity):
		return s.finishTask(taskID, TaskStatusFailed, nil, defaultTaskNoCapacityCode, "no online worker capacity for capability", now)
	case errors.Is(err, context.DeadlineExceeded):
		return s.finishTask(taskID, TaskStatusTimeout, nil, defaultTaskTimeoutCode, "task timed out", now)
	case errors.Is(err, context.Canceled):
		return s.finishTask(taskID, TaskStatusCanceled, nil, defaultTaskCanceledCode, "task canceled", now)
	case errors.As(err, &commandErr):
		code := strings.TrimSpace(commandErr.Code)
		if code == "" {
			code = defaultTaskDispatchErrCode
		}
		return s.finishTask(taskID, TaskStatusFailed, nil, code, commandErr.Message, now)
	case status.Code(err) == codes.DeadlineExceeded:
		return s.finishTask(taskID, TaskStatusTimeout, nil, defaultTaskTimeoutCode, "task timed out", now)
	default:
		return s.finishTask(taskID, TaskStatusFailed, nil, defaultTaskDispatchErrCode, err.Error(), now)
	}
}

func (s *RegistryService) finishTask(taskID string, statusValue TaskStatus, resultJSON []byte, errorCode string, errorMessage string, completedAt time.Time) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return errors.New("task_id is required")
	}
	if completedAt.IsZero() {
		completedAt = s.nowFn()
	}

	queries := s.taskQueries()
	if queries == nil {
		s.completeTaskRuntime(taskID)
		return errors.New("task store is unavailable")
	}
	rows, err := queries.MarkTaskTerminal(context.Background(), sqlc.MarkTaskTerminalParams{
		Status:            string(statusValue),
		ResultJson:        string(resultJSON),
		ErrorCode:         strings.TrimSpace(errorCode),
		ErrorMessage:      strings.TrimSpace(errorMessage),
		UpdatedAtUnixMs:   completedAt.UnixMilli(),
		CompletedAtUnixMs: completedAt.UnixMilli(),
		ExpiresAtUnixMs:   completedAt.Add(s.taskRetention).UnixMilli(),
		TaskID:            taskID,
	})

	s.completeTaskRuntime(taskID)
	if err != nil {
		return err
	}
	if rows == 0 {
		return fmt.Errorf("%w: task %s terminal transition", ErrTaskTransitionNotApplied, taskID)
	}
	return nil
}

func (s *RegistryService) failTaskOnPersistenceError(taskID string, stage string, cause error) error {
	stage = strings.TrimSpace(stage)
	if stage == "" {
		stage = "unknown_stage"
	}
	if cause == nil {
		cause = errors.New("unknown persistence error")
	}

	message := fmt.Sprintf("failed to persist task state at %s: %v", stage, cause)
	if err := s.finishTask(taskID, TaskStatusFailed, nil, defaultTaskPersistErrCode, message, s.nowFn()); err != nil {
		criticalErr := fmt.Errorf("task %s persistence fallback failed at %s: original=%w fallback=%v", taskID, stage, cause, err)
		slog.Error("critical task persistence fallback failure", "task_id", taskID, "stage", stage, "error", criticalErr)
		if s.criticalPersistenceFailureFn != nil {
			s.criticalPersistenceFailureFn(criticalErr)
		}
		return criticalErr
	}
	return nil
}

func (s *RegistryService) closeTaskRuntimeRecord(record *taskRecord) {
	if record == nil {
		return
	}
	if record.cancel != nil {
		record.cancelOnce.Do(record.cancel)
	}
	record.doneOnce.Do(func() {
		close(record.done)
	})
}

func (s *RegistryService) cancelTasksByOwner(ownerID string) {
	normalizedOwnerID := normalizeTaskOwnerID(ownerID)
	if normalizedOwnerID == "" {
		return
	}
	var toCancel []*taskRecord
	s.tasksMu.Lock()
	for taskID, record := range s.tasks {
		if record != nil && record.ownerID == normalizedOwnerID {
			delete(s.tasks, taskID)
			toCancel = append(toCancel, record)
		}
	}
	s.tasksMu.Unlock()
	for _, record := range toCancel {
		s.closeTaskRuntimeRecord(record)
	}
}

func (s *RegistryService) checkCapabilityAvailability(capability string, ownerID string) error {
	nodeIDs := s.listOnlineNodeIDsForCapability(capability, ownerID)
	if len(nodeIDs) == 0 {
		return ErrNoCapabilityWorker
	}

	for _, nodeID := range nodeIDs {
		session := s.getSession(nodeID)
		if session == nil || !session.hasCapability(capability) {
			continue
		}
		inflight, maxInflight, ok := session.inflightSnapshot(capability)
		if !ok {
			continue
		}
		if inflight < maxInflight {
			return nil
		}
	}
	return ErrNoWorkerCapacity
}

func (s *RegistryService) maybePruneExpiredTasks(now time.Time) {
	if s == nil {
		return
	}
	nowMS := now.UnixMilli()
	minIntervalMS := inlineTaskPruneMinInterval.Milliseconds()
	for {
		last := s.lastInlineTaskPruneUnixMs.Load()
		if last > 0 && nowMS-last < minIntervalMS {
			return
		}
		if s.lastInlineTaskPruneUnixMs.CompareAndSwap(last, nowMS) {
			break
		}
	}
	if queries := s.taskQueries(); queries != nil {
		if _, err := queries.DeleteExpiredTerminalTasks(context.Background(), nowMS); err != nil {
			slog.Warn("task prune failed during submit", "error", err)
		}
	}
}

func (s *RegistryService) taskQueries() *sqlc.Queries {
	if s == nil || s.store == nil || s.store.Persistence() == nil {
		return nil
	}
	return s.store.Persistence().Queries
}

func (s *RegistryService) getTaskByID(taskID string) (TaskSnapshot, string, bool) {
	queries := s.taskQueries()
	if queries == nil {
		return TaskSnapshot{}, "", false
	}
	task, err := queries.GetTaskByID(context.Background(), taskID)
	if err != nil {
		return TaskSnapshot{}, "", false
	}
	snap, ownerID := convertDBTask(task)
	return snap, ownerID, true
}

func (s *RegistryService) getTaskByOwnerAndRequest(ownerID string, requestID string) (TaskSnapshot, string, bool) {
	queries := s.taskQueries()
	if queries == nil {
		return TaskSnapshot{}, "", false
	}
	task, err := queries.GetTaskByOwnerAndRequest(context.Background(), sqlc.GetTaskByOwnerAndRequestParams{
		OwnerID:   ownerID,
		RequestID: requestID,
	})
	if err != nil {
		return TaskSnapshot{}, "", false
	}
	snap, owner := convertDBTask(task)
	return snap, owner, true
}

func (s *RegistryService) setTaskRuntime(taskID string, record *taskRecord) {
	s.tasksMu.Lock()
	defer s.tasksMu.Unlock()
	s.tasks[taskID] = record
}

func (s *RegistryService) getTaskRuntime(taskID string) *taskRecord {
	s.tasksMu.RLock()
	defer s.tasksMu.RUnlock()
	return s.tasks[taskID]
}

func (s *RegistryService) completeTaskRuntime(taskID string) {
	record := func() *taskRecord {
		s.tasksMu.Lock()
		defer s.tasksMu.Unlock()
		record := s.tasks[taskID]
		if record != nil {
			delete(s.tasks, taskID)
		}
		return record
	}()
	s.closeTaskRuntimeRecord(record)
}

func convertDBTask(task sqlc.Task) (TaskSnapshot, string) {
	var completedAt *time.Time
	if task.CompletedAtUnixMs > 0 {
		completed := time.UnixMilli(task.CompletedAtUnixMs)
		completedAt = &completed
	}
	return TaskSnapshot{
		TaskID:       task.TaskID,
		RequestID:    task.RequestID,
		CommandID:    task.CommandID,
		Capability:   task.Capability,
		Status:       TaskStatus(task.Status),
		ResultJSON:   []byte(task.ResultJson),
		ErrorCode:    task.ErrorCode,
		ErrorMessage: task.ErrorMessage,
		CreatedAt:    time.UnixMilli(task.CreatedAtUnixMs),
		UpdatedAt:    time.UnixMilli(task.UpdatedAtUnixMs),
		DeadlineAt:   time.UnixMilli(task.DeadlineAtUnixMs),
		CompletedAt:  completedAt,
	}, task.OwnerID
}

func isTaskTerminal(statusValue TaskStatus) bool {
	switch statusValue {
	case TaskStatusSucceeded, TaskStatusFailed, TaskStatusTimeout, TaskStatusCanceled:
		return true
	default:
		return false
	}
}

func isTaskOwnerRequestConflict(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "idx_tasks_owner_request") || strings.Contains(lower, "unique constraint failed: tasks.owner_id")
}
