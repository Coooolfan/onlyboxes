package grpcserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/proxytoken"
	"github.com/onlyboxes/onlyboxes/console/internal/testutil/registrytest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestDirectProxyAuthorizationResolvesE2BOriginThroughWorker(t *testing.T) {
	now := time.UnixMilli(1_730_000_000_000)
	service := NewRegistryService(registrytest.NewStore(t), 5, 15)
	service.nowFn = func() time.Time { return now }
	service.ConfigureProxy(true, nil, nil, []string{"e2b.app"})
	hello := &registryv1.ConnectHello{
		NodeId:       "worker-e2b",
		Labels:       map[string]string{proxytoken.ProxyDirectLabel: proxytoken.ProxyDirectE2B},
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec}, {Name: taskCapabilityTerminalProxy, MaxInflight: 4}},
	}
	session := newActiveSessionAt("worker-e2b", "connection-e2b", hello, now)
	session.markRecoveryComplete()
	if err := service.configureSessionProxy(session, hello, "worker-secret"); err != nil {
		t.Fatalf("configure direct proxy: %v", err)
	}
	service.swapSession(session)
	scopedSessionID := scopeTerminalSessionID("owner-a", "session-a")
	service.bindTerminalSessionRoute(scopedSessionID, "worker-e2b", now)

	resultCh := make(chan struct {
		authorization ProxyAuthorization
		err           error
	}, 1)
	go func() {
		authorization, err := service.AuthorizeProxyRoute(context.Background(), "worker-e2b", scopedSessionID, 8080, now.Add(time.Hour), now)
		resultCh <- struct {
			authorization ProxyAuthorization
			err           error
		}{authorization, err}
	}()
	dispatch := (<-session.commandOutbound).GetCommandDispatch()
	var request directProxyResolvePayload
	if err := json.Unmarshal(dispatch.GetPayloadJson(), &request); err != nil {
		t.Fatalf("decode direct resolve payload: %v", err)
	}
	if request.SessionID != scopedSessionID || request.Port != 8080 || normalizeCapability(dispatch.GetCapability()) != taskCapabilityTerminalProxy {
		t.Fatalf("unexpected direct resolve dispatch: %#v capability=%q", request, dispatch.GetCapability())
	}
	payload, _ := json.Marshal(directProxyResolveResult{URL: "https://8080-sandbox.e2b.app", TrafficToken: "traffic-secret"})
	session.resolvePending(&registryv1.CommandResult{CommandId: dispatch.GetCommandId(), PayloadJson: payload})
	result := <-resultCh
	if result.err != nil {
		t.Fatalf("authorize direct proxy: %v", result.err)
	}
	if result.authorization.Upstream != "https://8080-sandbox.e2b.app" || result.authorization.UpstreamHost != "8080-sandbox.e2b.app" || result.authorization.TrafficToken != "traffic-secret" || result.authorization.Token != "" {
		t.Fatalf("unexpected direct authorization: %#v", result.authorization)
	}
}

func TestDirectProxyCapabilityCannotBeSubmittedAsUserTask(t *testing.T) {
	service := NewRegistryService(nil, 5, 15)
	_, err := service.SubmitTask(context.Background(), SubmitTaskRequest{
		OwnerID: "owner-a", Capability: "terminalProxy", InputJSON: []byte(`{"session_id":"other-owner-session","port":8080}`),
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected internal capability rejection, got %v", err)
	}
}

func TestRejectedProxyReconnectDoesNotChangeTerminalRouteRecoveryState(t *testing.T) {
	now := time.UnixMilli(1_730_000_000_000)
	service := newTestRegistryServiceWithCredentials(t, registrytest.NewStore(t), map[string]string{"worker-1": "worker-secret"}, 5, 15)
	service.nowFn = func() time.Time { return now }
	service.ConfigureProxy(true, []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, []uint16{8091}, []string{"e2b.app"})
	scopedSessionID := scopeTerminalSessionID("owner-a", "session-a")
	service.bindTerminalSessionRoute(scopedSessionID, "worker-1", now)
	existingSession := newActiveSessionAt("worker-1", "worker-existing", &registryv1.ConnectHello{
		NodeId:       "worker-1",
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec}},
	}, now)
	existingSession.markRecoveryComplete()
	service.swapSession(existingSession)

	client, cleanup := newBufClient(t, service)
	defer cleanup()
	stream, err := client.Connect(context.Background())
	if err != nil {
		t.Fatalf("connect failed: %v", err)
	}
	hello := &registryv1.ConnectHello{
		NodeId:       "worker-1",
		WorkerSecret: "worker-secret",
		Labels: map[string]string{
			proxytoken.ProxyEndpointLabel: "192.168.1.10:8091",
		},
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec}},
	}
	if err := stream.Send(&registryv1.ConnectRequest{
		Payload: &registryv1.ConnectRequest_Hello{Hello: hello},
	}); err != nil {
		t.Fatalf("send hello: %v", err)
	}
	if _, err := stream.Recv(); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument, got %v", err)
	}

	route, ok := service.terminalSessionRouteSnapshot(scopedSessionID, now)
	if !ok || route.RecoveryState != terminalSessionRecoveryReady {
		t.Fatalf("rejected reconnect changed route state: %#v, exists=%v", route, ok)
	}
}

func TestProxySessionResolveAndAuthorize(t *testing.T) {
	now := time.UnixMilli(1_730_000_000_000)
	service := NewRegistryService(registrytest.NewStore(t), 5, 15)
	service.nowFn = func() time.Time { return now }
	service.ConfigureProxy(true, []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, []uint16{8091}, []string{"e2b.app"})

	hello := &registryv1.ConnectHello{
		NodeId: "worker-1",
		Labels: map[string]string{
			proxytoken.ProxyEndpointLabel: "10.0.2.15:8091",
		},
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec}},
	}
	session := newActiveSessionAt("worker-1", "worker-connection", hello, now)
	session.markRecoveryComplete()
	if err := service.configureSessionProxy(session, hello, "worker-secret"); err != nil {
		t.Fatalf("configure session proxy: %v", err)
	}
	service.swapSession(session)
	scopedSessionID := scopeTerminalSessionID("owner-a", "session-a")
	service.bindTerminalSessionRoute(scopedSessionID, "worker-1", now)

	target, err := service.ResolveProxySession("owner-a", "session-a", now)
	if err != nil {
		t.Fatalf("resolve proxy session: %v", err)
	}
	if target.WorkerID != "worker-1" || target.ScopedSessionID != scopedSessionID {
		t.Fatalf("unexpected proxy target %#v", target)
	}

	routeExpiresAt := now.Add(time.Hour)
	authorizeAt := now.Add(10 * time.Second)
	authorization, err := service.AuthorizeProxyRoute(context.Background(), "worker-1", scopedSessionID, 8080, routeExpiresAt, authorizeAt)
	if err != nil {
		t.Fatalf("authorize proxy route: %v", err)
	}
	if authorization.Upstream != "http://10.0.2.15:8091" {
		t.Fatalf("unexpected upstream %q", authorization.Upstream)
	}
	key, err := proxytoken.DeriveKey("worker-secret")
	if err != nil {
		t.Fatalf("derive route key: %v", err)
	}
	claims, err := proxytoken.Verify(key, authorization.Token, authorizeAt)
	if err != nil {
		t.Fatalf("verify route token: %v", err)
	}
	if claims.WorkerID != "worker-1" || claims.SessionID != scopedSessionID || claims.Port != 8080 {
		t.Fatalf("unexpected route token claims %#v", claims)
	}
	if claims.ExpiresAtUnixMs != authorizeAt.Add(proxyRouteTokenTTL).UnixMilli() {
		t.Fatalf("unexpected token expiry %d", claims.ExpiresAtUnixMs)
	}

	route, ok := service.terminalSessionRouteSnapshot(scopedSessionID, now)
	if !ok || route.LastUsedUnixMs != now.UnixMilli() {
		t.Fatalf("proxy authorization must not renew terminal route: %#v ok=%v", route, ok)
	}
}

func TestProxyAuthorizationIsBoundedByRouteExpiry(t *testing.T) {
	now := time.UnixMilli(1_730_000_000_000)
	service, scopedSessionID := newProxyRegistryServiceForTest(t, now)
	routeExpiresAt := now.Add(3 * time.Second)
	authorization, err := service.AuthorizeProxyRoute(context.Background(), "worker-1", scopedSessionID, 3000, routeExpiresAt, now)
	if err != nil {
		t.Fatalf("authorize proxy route: %v", err)
	}
	key, _ := proxytoken.DeriveKey("worker-secret")
	claims, err := proxytoken.Verify(key, authorization.Token, now)
	if err != nil {
		t.Fatalf("verify route token: %v", err)
	}
	if claims.ExpiresAtUnixMs != routeExpiresAt.UnixMilli() {
		t.Fatalf("token exceeded route expiry: claims=%d route=%d", claims.ExpiresAtUnixMs, routeExpiresAt.UnixMilli())
	}
}

func TestProxySessionUsesExactLeaseBeyondLegacyRouteTTL(t *testing.T) {
	createdAt := time.UnixMilli(1_730_000_000_000)
	service, scopedSessionID := newProxyRegistryServiceForTest(t, createdAt)
	leaseExpiresAt := createdAt.Add(2 * service.terminalRouteTTL)
	if !service.updateTerminalSessionRouteLease(scopedSessionID, "worker-1", leaseExpiresAt.UnixMilli(), createdAt) {
		t.Fatal("update terminal session route lease")
	}

	resolveAt := createdAt.Add(service.terminalRouteTTL + time.Minute)
	target, err := service.ResolveProxySession("owner-a", "session-a", resolveAt)
	if err != nil {
		t.Fatalf("resolve proxy session with active exact lease: %v", err)
	}
	if target.WorkerID != "worker-1" || target.ScopedSessionID != scopedSessionID {
		t.Fatalf("unexpected proxy target %#v", target)
	}
}

func TestProxySessionRejectsExpiredExactLeaseWithinPruneInterval(t *testing.T) {
	for _, action := range []string{"resolve", "authorize"} {
		t.Run(action, func(t *testing.T) {
			createdAt := time.UnixMilli(1_730_000_000_000)
			service, scopedSessionID := newProxyRegistryServiceForTest(t, createdAt)
			leaseExpiresAt := createdAt.Add(30 * time.Second)
			if !service.updateTerminalSessionRouteLease(scopedSessionID, "worker-1", leaseExpiresAt.UnixMilli(), createdAt) {
				t.Fatal("update terminal session route lease")
			}
			if _, err := service.ResolveProxySession("owner-a", "session-a", createdAt); err != nil {
				t.Fatalf("prime terminal route pruning: %v", err)
			}

			expiredAt := leaseExpiresAt.Add(time.Second)
			var err error
			switch action {
			case "resolve":
				_, err = service.ResolveProxySession("owner-a", "session-a", expiredAt)
			case "authorize":
				_, err = service.AuthorizeProxyRoute(context.Background(), "worker-1", scopedSessionID, 8080, expiredAt.Add(time.Hour), expiredAt)
			}
			if !errors.Is(err, ErrProxySessionNotFound) {
				t.Fatalf("expired exact lease expected session not found, got %v", err)
			}

			if _, exists := service.terminalSessionRouteSnapshot(scopedSessionID, expiredAt); exists {
				t.Fatal("expired exact lease remained active")
			}
		})
	}
}

func TestProxySessionRejectsOwnerMismatchAndUnavailableWorker(t *testing.T) {
	now := time.UnixMilli(1_730_000_000_000)
	service, scopedSessionID := newProxyRegistryServiceForTest(t, now)

	if _, err := service.ResolveProxySession("owner-b", "session-a", now); !errors.Is(err, ErrProxySessionNotFound) {
		t.Fatalf("expected owner mismatch rejection, got %v", err)
	}
	if _, err := service.AuthorizeProxyRoute(context.Background(), "worker-2", scopedSessionID, 8080, now.Add(time.Minute), now); !errors.Is(err, ErrProxySessionNotFound) {
		t.Fatalf("expected worker mismatch rejection, got %v", err)
	}

	service.removeSession(service.getSession("worker-1"))
	if _, err := service.AuthorizeProxyRoute(context.Background(), "worker-1", scopedSessionID, 8080, now.Add(time.Minute), now); !errors.Is(err, ErrProxyWorkerUnavailable) && !errors.Is(err, ErrProxySessionNotFound) {
		t.Fatalf("expected offline worker rejection, got %v", err)
	}
}

func TestProxySessionRejectsTerminalRoutePendingRecovery(t *testing.T) {
	now := time.UnixMilli(1_730_000_000_000)
	service, scopedSessionID := newProxyRegistryServiceForTest(t, now)

	// Replace with an active session that has not completed recovery yet.
	recovering := newActiveSessionAt("worker-1", "worker-recovering", &registryv1.ConnectHello{
		NodeId:       "worker-1",
		Labels:       map[string]string{proxytoken.ProxyEndpointLabel: "10.0.2.15:8091"},
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec}},
	}, now)
	service.swapSession(recovering)

	if _, err := service.ResolveProxySession("owner-a", "session-a", now); !errors.Is(err, ErrProxySessionNotFound) {
		t.Fatalf("expected recovering session to be unavailable for route creation, got %v", err)
	}
	if _, err := service.AuthorizeProxyRoute(context.Background(), "worker-1", scopedSessionID, 8080, now.Add(time.Minute), now); !errors.Is(err, ErrProxySessionNotFound) {
		t.Fatalf("expected recovering session to reject proxy authorization, got %v", err)
	}
}

func TestNormalizeAllowedProxyEndpoint(t *testing.T) {
	allowed := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("2001:db8::/32"),
	}
	tests := []struct {
		input string
		want  string
		ok    bool
	}{
		{input: "10.2.3.4:8091", want: "10.2.3.4:8091", ok: true},
		{input: "[2001:db8::1]:8091", want: "[2001:db8::1]:8091", ok: true},
		{input: "192.168.1.2:8091"},
		{input: "10.2.3.4:8080"},
		{input: "worker.internal:8091"},
		{input: "10.2.3.4:0"},
	}
	for _, test := range tests {
		got, err := normalizeAllowedProxyEndpoint(test.input, allowed, []uint16{8091})
		if test.ok {
			if err != nil || got != test.want {
				t.Fatalf("normalize %q: want=%q got=%q err=%v", test.input, test.want, got, err)
			}
			continue
		}
		if err == nil {
			t.Fatalf("expected endpoint %q to be rejected, got %q", test.input, got)
		}
	}
	for _, input := range []string{"0.0.0.0:8091", "127.0.0.1:8091", "[::ffff:127.0.0.1]:8091", "224.0.0.1:8091"} {
		if got, err := normalizeAllowedProxyEndpoint(input, []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}, []uint16{8091}); err == nil {
			t.Fatalf("expected non-unicast endpoint %q to be rejected, got %q", input, got)
		}
	}
}

func TestValidateDirectProxyURLRestrictsDomain(t *testing.T) {
	parsed, err := validateDirectProxyURL("https://8080-sandbox.e2b.app", []string{"e2b.app"})
	if err != nil || parsed.Hostname() != "8080-sandbox.e2b.app" {
		t.Fatalf("expected E2B origin to pass: parsed=%v err=%v", parsed, err)
	}
	for _, raw := range []string{
		"http://8080-sandbox.e2b.app",
		"https://e2b.app.attacker.test",
		"https://8080-sandbox.e2b.app/path",
		"https://user@8080-sandbox.e2b.app",
	} {
		if _, err := validateDirectProxyURL(raw, []string{"e2b.app"}); err == nil {
			t.Fatalf("expected direct origin %q to be rejected", raw)
		}
	}
}

func newProxyRegistryServiceForTest(t *testing.T, now time.Time) (*RegistryService, string) {
	t.Helper()
	service := NewRegistryService(registrytest.NewStore(t), 5, 15)
	service.nowFn = func() time.Time { return now }
	service.ConfigureProxy(true, []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, []uint16{8091}, []string{"e2b.app"})
	hello := &registryv1.ConnectHello{
		NodeId:       "worker-1",
		Labels:       map[string]string{proxytoken.ProxyEndpointLabel: "10.0.2.15:8091"},
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec}},
	}
	session := newActiveSessionAt("worker-1", "worker-connection", hello, now)
	session.markRecoveryComplete()
	if err := service.configureSessionProxy(session, hello, "worker-secret"); err != nil {
		t.Fatalf("configure session proxy: %v", err)
	}
	service.swapSession(session)
	scopedSessionID := scopeTerminalSessionID("owner-a", "session-a")
	service.bindTerminalSessionRoute(scopedSessionID, "worker-1", now)
	return service, scopedSessionID
}
