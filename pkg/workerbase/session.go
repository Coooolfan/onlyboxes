package workerbase

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const (
	MinHeartbeatInterval  = 1 * time.Second
	InitialReconnectDelay = 1 * time.Second
	MaxReconnectDelay     = 15 * time.Second
)

type SessionHooks struct {
	BuildHello              func() (*registryv1.ConnectHello, error)
	OnConnectAck            func(*registryv1.ConnectAck) error
	RecoverTerminalSessions func(context.Context, []*registryv1.TerminalSessionRecoveryCandidate) []*registryv1.TerminalSessionRecoveryResult
	ActiveSessionCount      func() int32
	LogDispatch             func(commandID, capability string, payload []byte)
	DispatchSummaryExtra    func(capability string, payload []byte) (string, bool)
	HandleDispatch          func(ctx context.Context, outbound chan<- *registryv1.ConnectRequest, errCh chan<- error, dispatch *registryv1.CommandDispatch) bool
	ExecuteCommand          func(context.Context, *registryv1.CommandDispatch) *registryv1.ConnectRequest
	WaitReconnect           func(context.Context, time.Duration) error
	ApplyJitter             func(time.Duration, int) time.Duration
	IsFatalError            func(error) bool
}

var errInvalidSessionHooks = errors.New("workerbase: invalid session hooks")

func validateSessionHooks(hooks SessionHooks) error {
	if hooks.BuildHello == nil {
		return fmt.Errorf("%w: BuildHello hook is required", errInvalidSessionHooks)
	}
	if hooks.HandleDispatch == nil && hooks.ExecuteCommand == nil {
		return fmt.Errorf("%w: HandleDispatch or ExecuteCommand hook is required", errInvalidSessionHooks)
	}
	return nil
}

func RunReconnectLoop(ctx context.Context, base BaseConfig, hooks SessionHooks) error {
	waitReconnect := hooks.WaitReconnect
	if waitReconnect == nil {
		waitReconnect = WaitReconnectDelay
	}
	reconnectDelay := InitialReconnectDelay
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		connected, err := RunSession(ctx, base, hooks)
		if err == nil {
			return nil
		}
		if connected {
			reconnectDelay = InitialReconnectDelay
		}
		if errCtx := ctx.Err(); errCtx != nil {
			return errCtx
		}
		if errors.Is(err, errInvalidSessionHooks) || (hooks.IsFatalError != nil && hooks.IsFatalError(err)) {
			return err
		}
		if status.Code(err) == codes.FailedPrecondition {
			Warnf("registry session replaced for node_id=%s, reconnecting", base.WorkerID)
			reconnectDelay = InitialReconnectDelay
		} else {
			Warnf("registry session interrupted: %v", err)
		}
		if err := waitReconnect(ctx, reconnectDelay); err != nil {
			return err
		}
		reconnectDelay = NextReconnectDelay(reconnectDelay)
	}
}

func RunSession(ctx context.Context, base BaseConfig, hooks SessionHooks) (bool, error) {
	if err := validateSessionHooks(hooks); err != nil {
		return false, err
	}
	conn, err := Dial(ctx, base.ConsoleGRPCTarget, base.ConsoleTLS)
	if err != nil {
		return false, fmt.Errorf("dial console: %w", err)
	}
	defer conn.Close()

	sessionCtx, cancel := context.WithCancel(ctx)
	client := registryv1.NewWorkerRegistryServiceClient(conn)
	stream, err := client.Connect(sessionCtx)
	if err != nil {
		cancel()
		return false, fmt.Errorf("open connect stream: %w", err)
	}
	senderDone := make(chan struct{})
	senderStarted := false
	defer func() {
		if senderStarted {
			<-senderDone
		}
		_ = stream.CloseSend()
	}()
	defer cancel()

	hello, err := hooks.BuildHello()
	if err != nil {
		return false, fmt.Errorf("build hello: %w", err)
	}
	if err := stream.Send(&registryv1.ConnectRequest{
		Payload: &registryv1.ConnectRequest_Hello{Hello: hello},
	}); err != nil {
		return false, fmt.Errorf("send hello: %w", err)
	}

	resp, err := RecvWithTimeout(ctx, base.CallTimeout, stream.Recv)
	if err != nil {
		return false, fmt.Errorf("recv connect_ack: %w", err)
	}
	ack := resp.GetConnectAck()
	if ack == nil {
		return false, fmt.Errorf("unexpected first response frame")
	}
	sessionID := strings.TrimSpace(ack.GetSessionId())
	if sessionID == "" {
		return false, fmt.Errorf("connect_ack.session_id is required")
	}

	if hooks.OnConnectAck != nil {
		if err := hooks.OnConnectAck(ack); err != nil {
			return false, err
		}
	}

	heartbeatInterval := DurationFromServer(ack.GetHeartbeatIntervalSec(), base.HeartbeatInterval)
	if hooks.RecoverTerminalSessions != nil {
		recoveryResults, err := RecoverTerminalSessionsWithTimeout(ctx, base.CallTimeout, ack.GetTerminalSessionRecoveryCandidates(), hooks.RecoverTerminalSessions)
		if err != nil {
			return false, fmt.Errorf("recover terminal sessions: %w", err)
		}
		if err := stream.Send(&registryv1.ConnectRequest{
			Payload: &registryv1.ConnectRequest_TerminalSessionRecoveryReport{
				TerminalSessionRecoveryReport: &registryv1.TerminalSessionRecoveryReport{Results: recoveryResults},
			},
		}); err != nil {
			return false, fmt.Errorf("send terminal session recovery report: %w", err)
		}
		recoveryResp, err := RecvWithTimeout(ctx, base.CallTimeout, stream.Recv)
		if err != nil {
			return false, fmt.Errorf("recv terminal session recovery ack: %w", err)
		}
		if recoveryResp.GetTerminalSessionRecoveryAck() == nil {
			return false, fmt.Errorf("unexpected response while waiting for terminal session recovery ack")
		}
		logTerminalRecoverySummary(recoveryResults)
	}
	Infof("worker connected: node_id=%s node_name=%s session_id=%s", hello.GetNodeId(), hello.GetNodeName(), sessionID)

	outbound := make(chan *registryv1.ConnectRequest, 64)
	heartbeatAckCh := make(chan *registryv1.HeartbeatAck, 16)
	sessionErrCh := make(chan error, 4)

	senderStarted = true
	go func() {
		defer close(senderDone)
		senderLoop(sessionCtx, stream, outbound, sessionErrCh)
	}()
	go receiverLoop(sessionCtx, stream, outbound, heartbeatAckCh, sessionErrCh, hooks)

	return true, HeartbeatLoop(
		sessionCtx,
		outbound,
		heartbeatAckCh,
		sessionErrCh,
		base.WorkerID,
		sessionID,
		base.CallTimeout,
		base.HeartbeatJitter,
		heartbeatInterval,
		hooks.ActiveSessionCount,
		hooks.ApplyJitter,
	)
}

func RecoverTerminalSessionsWithTimeout(
	ctx context.Context,
	timeout time.Duration,
	candidates []*registryv1.TerminalSessionRecoveryCandidate,
	recoverFn func(context.Context, []*registryv1.TerminalSessionRecoveryCandidate) []*registryv1.TerminalSessionRecoveryResult,
) ([]*registryv1.TerminalSessionRecoveryResult, error) {
	var (
		recoveryCtx context.Context
		cancel      context.CancelFunc
	)
	if timeout > 0 {
		recoveryCtx, cancel = context.WithTimeout(ctx, timeout)
	} else {
		recoveryCtx, cancel = context.WithCancel(ctx)
	}
	defer cancel()
	resultCh := make(chan []*registryv1.TerminalSessionRecoveryResult, 1)
	go func() {
		resultCh <- recoverFn(recoveryCtx, candidates)
	}()
	select {
	case <-recoveryCtx.Done():
		return nil, recoveryCtx.Err()
	case results := <-resultCh:
		if err := recoveryCtx.Err(); err != nil {
			return nil, err
		}
		return results, nil
	}
}

func logTerminalRecoverySummary(results []*registryv1.TerminalSessionRecoveryResult) {
	counts := map[registryv1.TerminalSessionRecoveryResult_Status]int{}
	for _, result := range results {
		if result != nil {
			counts[result.GetStatus()]++
		}
	}
	Infof(
		"terminal session recovery completed: candidates=%d recovered=%d missing=%d invalid=%d",
		len(results),
		counts[registryv1.TerminalSessionRecoveryResult_RECOVERED],
		counts[registryv1.TerminalSessionRecoveryResult_MISSING],
		counts[registryv1.TerminalSessionRecoveryResult_INVALID],
	)
}

func Dial(ctx context.Context, target string, useTLS bool) (*grpc.ClientConn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var creds grpc.DialOption
	if useTLS {
		creds = grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{}))
	} else {
		creds = grpc.WithTransportCredentials(insecure.NewCredentials())
	}
	return grpc.NewClient(target, creds)
}

func senderLoop(
	ctx context.Context,
	stream grpc.BidiStreamingClient[registryv1.ConnectRequest, registryv1.ConnectResponse],
	outbound <-chan *registryv1.ConnectRequest,
	errCh chan<- error,
) {
	for {
		select {
		case <-ctx.Done():
			return
		case req := <-outbound:
			if req == nil {
				continue
			}
			if err := stream.Send(req); err != nil {
				ReportSessionErr(errCh, fmt.Errorf("stream send failed: %w", err))
				return
			}
		}
	}
}

func receiverLoop(
	ctx context.Context,
	stream grpc.BidiStreamingClient[registryv1.ConnectRequest, registryv1.ConnectResponse],
	outbound chan<- *registryv1.ConnectRequest,
	heartbeatAckCh chan<- *registryv1.HeartbeatAck,
	errCh chan<- error,
	hooks SessionHooks,
) {
	for {
		resp, err := stream.Recv()
		if err != nil {
			ReportSessionErr(errCh, fmt.Errorf("stream receive failed: %w", err))
			return
		}
		switch {
		case resp.GetHeartbeatAck() != nil:
			select {
			case <-ctx.Done():
				return
			case heartbeatAckCh <- resp.GetHeartbeatAck():
			}
		case resp.GetCommandDispatch() != nil:
			dispatch := resp.GetCommandDispatch()
			capability := strings.ToLower(strings.TrimSpace(dispatch.GetCapability()))
			commandID := strings.TrimSpace(dispatch.GetCommandId())
			if hooks.LogDispatch != nil {
				hooks.LogDispatch(commandID, capability, dispatch.GetPayloadJson())
			} else {
				summary := TerminalCommandDispatchSummary(capability, dispatch.GetPayloadJson(), hooks.DispatchSummaryExtra)
				Infof("command dispatch received: command_id=%s capability=%s summary=%s", commandID, capability, summary)
			}
			dispatchCopy, ok := proto.Clone(dispatch).(*registryv1.CommandDispatch)
			if !ok || dispatchCopy == nil {
				ReportSessionErr(errCh, errors.New("clone command dispatch failed"))
				return
			}
			if hooks.HandleDispatch != nil {
				if !hooks.HandleDispatch(ctx, outbound, errCh, dispatchCopy) {
					return
				}
				continue
			}
			go func(d *registryv1.CommandDispatch) {
				resultReq := hooks.ExecuteCommand(ctx, d)
				if sendErr := EnqueueRequest(ctx, outbound, resultReq); sendErr != nil {
					if errors.Is(sendErr, context.Canceled) || errors.Is(sendErr, context.DeadlineExceeded) {
						return
					}
					ReportSessionErr(errCh, fmt.Errorf("enqueue command result: %w", sendErr))
				}
			}(dispatchCopy)
		default:
			ReportSessionErr(errCh, errors.New("unexpected response frame"))
			return
		}
	}
}

func HeartbeatLoop(
	ctx context.Context,
	outbound chan<- *registryv1.ConnectRequest,
	heartbeatAckCh <-chan *registryv1.HeartbeatAck,
	sessionErrCh <-chan error,
	workerID, sessionID string,
	callTimeout time.Duration,
	heartbeatJitter int,
	heartbeatInterval time.Duration,
	activeCountFn func() int32,
	applyJitter func(time.Duration, int) time.Duration,
) error {
	if applyJitter == nil {
		applyJitter = JitterDuration
	}
	interval := heartbeatInterval
	consecutiveAckTimeouts := 0

	for {
		timer := time.NewTimer(applyJitter(interval, heartbeatJitter))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case err := <-sessionErrCh:
			timer.Stop()
			return err
		case <-timer.C:
		}

		activeCount := int32(0)
		if activeCountFn != nil {
			activeCount = activeCountFn()
		}

	drainAcks:
		for {
			select {
			case <-heartbeatAckCh:
			default:
				break drainAcks
			}
		}

		heartbeatReq := &registryv1.ConnectRequest{
			Payload: &registryv1.ConnectRequest_Heartbeat{
				Heartbeat: &registryv1.HeartbeatFrame{
					NodeId:             workerID,
					SessionId:          sessionID,
					ActiveSessionCount: activeCount,
				},
			},
		}
		var (
			ackTimer   *time.Timer
			ackTimeout <-chan time.Time
		)
		if callTimeout > 0 {
			ackTimer = time.NewTimer(callTimeout)
			ackTimeout = ackTimer.C
		}
		stopAckTimer := func() {
			if ackTimer != nil {
				ackTimer.Stop()
			}
		}

		select {
		case <-ctx.Done():
			stopAckTimer()
			return fmt.Errorf("enqueue heartbeat: %w", ctx.Err())
		case err := <-sessionErrCh:
			stopAckTimer()
			return err
		case <-ackTimeout:
			consecutiveAckTimeouts++
			if consecutiveAckTimeouts >= 2 {
				return context.DeadlineExceeded
			}
			continue
		case outbound <- heartbeatReq:
		}

		select {
		case <-ctx.Done():
			stopAckTimer()
			return ctx.Err()
		case err := <-sessionErrCh:
			stopAckTimer()
			return err
		case <-ackTimeout:
			consecutiveAckTimeouts++
			if consecutiveAckTimeouts >= 2 {
				return context.DeadlineExceeded
			}
		case heartbeatAck := <-heartbeatAckCh:
			stopAckTimer()
			consecutiveAckTimeouts = 0
			interval = DurationFromServer(heartbeatAck.GetHeartbeatIntervalSec(), interval)
		}
	}
}

func EnqueueRequest(ctx context.Context, outbound chan<- *registryv1.ConnectRequest, req *registryv1.ConnectRequest) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case outbound <- req:
		return nil
	}
}

func TryEnqueueRequest(ctx context.Context, outbound chan<- *registryv1.ConnectRequest, req *registryv1.ConnectRequest) bool {
	select {
	case <-ctx.Done():
		return false
	case outbound <- req:
		return true
	default:
		return false
	}
}

func ReportSessionErr(errCh chan<- error, err error) {
	if err == nil {
		return
	}
	select {
	case errCh <- err:
	default:
	}
}

func RecvWithTimeout(
	ctx context.Context,
	timeout time.Duration,
	recv func() (*registryv1.ConnectResponse, error),
) (*registryv1.ConnectResponse, error) {
	if timeout <= 0 {
		return recv()
	}
	type recvResult struct {
		resp *registryv1.ConnectResponse
		err  error
	}
	resultCh := make(chan recvResult, 1)
	go func() {
		resp, err := recv()
		resultCh <- recvResult{resp: resp, err: err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, context.DeadlineExceeded
	case result := <-resultCh:
		return result.resp, result.err
	}
}

func DurationFromServer(seconds int32, fallback time.Duration) time.Duration {
	if seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if fallback <= 0 {
		return 5 * time.Second
	}
	return fallback
}

func JitterDuration(base time.Duration, jitterPct int) time.Duration {
	if base <= 0 {
		base = MinHeartbeatInterval
	}
	if jitterPct <= 0 {
		return base
	}
	if jitterPct > 100 {
		jitterPct = 100
	}
	maxDelta := int64(base) * int64(jitterPct) / 100
	if maxDelta <= 0 {
		return base
	}
	jittered := base + time.Duration(rand.Int64N(maxDelta*2+1)-maxDelta)
	if jittered < MinHeartbeatInterval {
		return MinHeartbeatInterval
	}
	return jittered
}

func WaitReconnectDelay(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		delay = InitialReconnectDelay
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func NextReconnectDelay(current time.Duration) time.Duration {
	if current <= 0 {
		return InitialReconnectDelay
	}
	if next := current * 2; next <= MaxReconnectDelay {
		return next
	}
	return MaxReconnectDelay
}

func TerminalCommandDispatchSummary(capability string, payload []byte, extra func(capability string, payload []byte) (string, bool)) string {
	parseFailed := fmt.Sprintf("payload_len=%d summary=parse_failed", len(payload))
	normalized := strings.ToLower(strings.TrimSpace(capability))
	if extra != nil {
		if summary, handled := extra(normalized, payload); handled {
			if summary == "" {
				return parseFailed
			}
			return summary
		}
	}
	switch normalized {
	case CapEcho:
		var decoded struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(payload, &decoded) != nil || strings.TrimSpace(decoded.Message) == "" {
			return parseFailed
		}
		return fmt.Sprintf("message_len=%d", len(decoded.Message))
	case CapPythonExec:
		var decoded PythonExecPayload
		if json.Unmarshal(payload, &decoded) != nil || strings.TrimSpace(decoded.Code) == "" {
			return parseFailed
		}
		return fmt.Sprintf("code_len=%d", len(decoded.Code))
	case CapTerminalExec:
		var decoded struct {
			Command         string `json:"command"`
			SessionID       string `json:"session_id,omitempty"`
			CreateIfMissing bool   `json:"create_if_missing,omitempty"`
			LeaseTTLSec     *int   `json:"lease_ttl_sec,omitempty"`
		}
		if json.Unmarshal(payload, &decoded) != nil || strings.TrimSpace(decoded.Command) == "" {
			return parseFailed
		}
		leaseTTLSec := "default"
		if decoded.LeaseTTLSec != nil {
			leaseTTLSec = strconv.Itoa(*decoded.LeaseTTLSec)
		}
		return fmt.Sprintf(
			"command_len=%d session_id_present=%t create_if_missing=%t lease_ttl_sec=%s",
			len(decoded.Command),
			strings.TrimSpace(decoded.SessionID) != "",
			decoded.CreateIfMissing,
			leaseTTLSec,
		)
	case CapTerminalLeaseRenew:
		var decoded TerminalLeaseRenewPayload
		if json.Unmarshal(payload, &decoded) != nil || strings.TrimSpace(decoded.SessionID) == "" || decoded.LeaseTTLSec <= 0 {
			return parseFailed
		}
		return fmt.Sprintf("session_id_present=true lease_ttl_sec=%d", decoded.LeaseTTLSec)
	case CapTerminalResource:
		var decoded TerminalResourcePayload
		if json.Unmarshal(payload, &decoded) != nil {
			return parseFailed
		}
		sessionPresent := strings.TrimSpace(decoded.SessionID) != ""
		path := strings.TrimSpace(decoded.FilePath)
		if !sessionPresent || path == "" {
			return parseFailed
		}
		actionSummary := "invalid"
		switch strings.ToLower(strings.TrimSpace(decoded.Action)) {
		case "":
			actionSummary = "default"
		case ActionValidate, ActionRead, ActionExport:
			actionSummary = strings.ToLower(strings.TrimSpace(decoded.Action))
		}
		return fmt.Sprintf(
			"action=%s session_id_present=%t file_path_len=%d signed_url_present=%t",
			actionSummary,
			sessionPresent,
			len(path),
			strings.TrimSpace(decoded.SignedURL) != "",
		)
	default:
		return fmt.Sprintf("payload_len=%d summary=unsupported_capability", len(payload))
	}
}
