package workerbasetest

import (
	"fmt"
	"net"
	"testing"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type Stream = grpc.BidiStreamingServer[registryv1.ConnectRequest, registryv1.ConnectResponse]

type registryService struct {
	registryv1.UnimplementedWorkerRegistryServiceServer
	connectFn func(Stream) error
}

func (s *registryService) Connect(stream Stream) error {
	return s.connectFn(stream)
}

// StartRegistry starts a local in-process WorkerRegistryService gRPC server
// backed by connectFn and returns its listen address.
func StartRegistry(t *testing.T, connectFn func(Stream) error) string {
	t.Helper()
	srv := grpc.NewServer()
	registryv1.RegisterWorkerRegistryServiceServer(srv, &registryService{connectFn: connectFn})
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})
	go func() { _ = srv.Serve(lis) }()
	return lis.Addr().String()
}

// Handshake receives the worker hello, sends ack, and when expectRecovery is
// true receives the terminal session recovery report and replies with an ack.
func Handshake(
	stream Stream,
	ack *registryv1.ConnectAck,
	expectRecovery bool,
) (*registryv1.ConnectHello, *registryv1.TerminalSessionRecoveryReport, error) {
	first, err := stream.Recv()
	if err != nil {
		return nil, nil, err
	}
	hello := first.GetHello()
	if hello == nil {
		return nil, nil, status.Error(codes.InvalidArgument, "first frame must be hello")
	}
	if err := stream.Send(&registryv1.ConnectResponse{
		Payload: &registryv1.ConnectResponse_ConnectAck{ConnectAck: ack},
	}); err != nil {
		return nil, nil, err
	}
	if !expectRecovery {
		return hello, nil, nil
	}
	recoveryReq, err := stream.Recv()
	if err != nil {
		return nil, nil, err
	}
	report := recoveryReq.GetTerminalSessionRecoveryReport()
	if report == nil {
		return nil, nil, status.Error(codes.InvalidArgument, "terminal session recovery report required")
	}
	if err := stream.Send(&registryv1.ConnectResponse{
		Payload: &registryv1.ConnectResponse_TerminalSessionRecoveryAck{
			TerminalSessionRecoveryAck: &registryv1.TerminalSessionRecoveryAck{},
		},
	}); err != nil {
		return nil, nil, err
	}
	return hello, report, nil
}

func SendHeartbeatAck(stream Stream, intervalSec int32) error {
	return stream.Send(&registryv1.ConnectResponse{
		Payload: &registryv1.ConnectResponse_HeartbeatAck{
			HeartbeatAck: &registryv1.HeartbeatAck{HeartbeatIntervalSec: intervalSec},
		},
	})
}

func SendDispatch(stream Stream, dispatch *registryv1.CommandDispatch) error {
	return stream.Send(&registryv1.ConnectResponse{
		Payload: &registryv1.ConnectResponse_CommandDispatch{CommandDispatch: dispatch},
	})
}

func IsFailedPrecondition(err error) bool {
	return status.Code(err) == codes.FailedPrecondition
}

func ErrFailedPrecondition(format string, args ...any) error {
	return status.Error(codes.FailedPrecondition, fmt.Sprintf(format, args...))
}

func ErrInvalidArgument(format string, args ...any) error {
	return status.Error(codes.InvalidArgument, fmt.Sprintf(format, args...))
}

func ErrUnauthenticated(format string, args ...any) error {
	return status.Error(codes.Unauthenticated, fmt.Sprintf(format, args...))
}

func ErrInternal(format string, args ...any) error {
	return status.Error(codes.Internal, fmt.Sprintf(format, args...))
}
