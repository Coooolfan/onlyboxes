package grpcserver

import (
	"errors"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/console/internal/testutil/registrytest"
)

func TestTerminalRouteDisconnectRecoveryRoundTrip(t *testing.T) {
	svc := NewRegistryService(registrytest.NewStore(t), 5, 15)
	base := time.Unix(1_700_100_000, 0)
	lease := base.Add(10 * time.Minute).UnixMilli()
	svc.nowFn = func() time.Time { return base.Add(time.Second) }
	scopedID := scopeTerminalSessionID("owner-a", "session-a")

	svc.bindTerminalSessionRoute(scopedID, "node-a", base)
	if !svc.updateTerminalSessionRouteLease(scopedID, "node-a", lease, base) {
		t.Fatal("failed to store terminal lease")
	}

	// Without an active worker connection, the route is unavailable.
	_, _, err := svc.pickSessionForDispatch(
		taskCapabilityTerminalExec,
		"owner-a",
		scopedID,
		sessionPickOptions{terminalSessionIntent: terminalSessionIntentKnownNew},
	)
	var commandErr *CommandExecutionError
	if !errors.As(err, &commandErr) || commandErr.Code != terminalSessionUnavailableCode {
		t.Fatalf("expected session_unavailable while disconnected, got %v", err)
	}

	candidates := svc.beginTerminalSessionRecovery("node-a", base.Add(time.Second))
	if len(candidates) != 1 || candidates[0].GetSessionId() != scopedID || candidates[0].GetLeaseExpiresUnixMs() != lease {
		t.Fatalf("unexpected recovery candidates: %#v", candidates)
	}

	hello := &registryv1.ConnectHello{
		NodeId: "node-a",
		Capabilities: []*registryv1.CapabilityDeclaration{
			{Name: taskCapabilityTerminalExec, MaxInflight: 1},
		},
	}
	session := newActiveSessionAt("node-a", "worker-session-a", hello, base.Add(time.Second))
	session.setRecoveryCandidates(candidates)
	svc.swapSession(session)

	// While recovery is in progress, status is reconciling.
	route, ok := svc.terminalSessionRouteSnapshot(scopedID, base.Add(time.Second))
	if !ok || route.RecoveryState != terminalSessionRecoveryReconciling {
		t.Fatalf("expected reconciling route while recovery pending: %#v ok=%v", route, ok)
	}

	err = svc.applyTerminalSessionRecoveryReport(session, &registryv1.TerminalSessionRecoveryReport{
		Results: []*registryv1.TerminalSessionRecoveryResult{
			{SessionId: scopedID, Status: registryv1.TerminalSessionRecoveryResult_RECOVERED},
		},
	}, base.Add(2*time.Second))
	if err != nil {
		t.Fatalf("apply recovery report: %v", err)
	}
	session.markRecoveryComplete()

	route, ok = svc.terminalSessionRouteSnapshot(scopedID, base.Add(2*time.Second))
	if !ok || route.RecoveryState != terminalSessionRecoveryReady || route.LeaseExpiresUnixMs != lease {
		t.Fatalf("unexpected recovered route: %#v ok=%v", route, ok)
	}
}

func TestTerminalRecoveryMissingDeletesRoute(t *testing.T) {
	svc := NewRegistryService(registrytest.NewStore(t), 5, 15)
	base := time.Unix(1_700_200_000, 0)
	scopedID := scopeTerminalSessionID("owner-a", "session-missing")
	svc.bindTerminalSessionRoute(scopedID, "node-a", base)
	svc.updateTerminalSessionRouteLease(scopedID, "node-a", base.Add(time.Minute).UnixMilli(), base)
	candidates := svc.beginTerminalSessionRecovery("node-a", base.Add(time.Second))
	session := newActiveSessionAt("node-a", "worker-session-a", &registryv1.ConnectHello{
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec, MaxInflight: 1}},
	}, base)
	session.setRecoveryCandidates(candidates)

	err := svc.applyTerminalSessionRecoveryReport(session, &registryv1.TerminalSessionRecoveryReport{
		Results: []*registryv1.TerminalSessionRecoveryResult{
			{SessionId: scopedID, Status: registryv1.TerminalSessionRecoveryResult_MISSING},
		},
	}, base.Add(2*time.Second))
	if err != nil {
		t.Fatalf("apply missing report: %v", err)
	}
	if _, ok := svc.terminalSessionRouteSnapshot(scopedID, base.Add(2*time.Second)); ok {
		t.Fatal("missing backend resource must delete route")
	}
}

func TestTerminalRecoveryUsesFallbackRouteTTL(t *testing.T) {
	svc := NewRegistryService(registrytest.NewStore(t), 5, 15)
	svc.terminalRouteTTL = 30 * time.Minute
	base := time.Unix(1_700_300_000, 0)
	scopedID := scopeTerminalSessionID("owner-a", "legacy-session")
	svc.bindTerminalSessionRoute(scopedID, "node-a", base)

	candidates := svc.beginTerminalSessionRecovery("node-a", base.Add(time.Minute))
	wantLease := base.Add(30 * time.Minute).UnixMilli()
	if len(candidates) != 1 || candidates[0].GetLeaseExpiresUnixMs() != wantLease {
		t.Fatalf("fallback route candidate lease=%v, want %d", candidates, wantLease)
	}
}

func TestTerminalRecoveryDropsRouteWhoseLeaseExpiredOffline(t *testing.T) {
	svc := NewRegistryService(registrytest.NewStore(t), 5, 15)
	base := time.Unix(1_700_350_000, 0)
	scopedID := scopeTerminalSessionID("owner-a", "expired-session")
	svc.bindTerminalSessionRoute(scopedID, "node-a", base)
	svc.updateTerminalSessionRouteLease(scopedID, "node-a", base.Add(time.Minute).UnixMilli(), base)
	if candidates := svc.beginTerminalSessionRecovery("node-a", base.Add(2*time.Minute)); len(candidates) != 0 {
		t.Fatalf("expired route was offered for recovery: %#v", candidates)
	}
	if _, ok := svc.terminalSessionRouteSnapshot(scopedID, base.Add(2*time.Minute)); ok {
		t.Fatal("expired offline route was not deleted")
	}
}

func TestPruneUsesExactLeaseWhenLegacyTTLDisabled(t *testing.T) {
	svc := NewRegistryService(registrytest.NewStore(t), 5, 15)
	svc.terminalRouteTTL = 0
	base := time.Unix(1_700_375_000, 0)
	scopedID := scopeTerminalSessionID("owner-a", "expired-session")
	svc.bindTerminalSessionRoute(scopedID, "node-a", base)
	svc.updateTerminalSessionRouteLease(scopedID, "node-a", base.Add(time.Minute).UnixMilli(), base)
	if removed := svc.PruneExpiredTerminalSessionRoutes(base.Add(2 * time.Minute)); removed != 1 {
		t.Fatalf("removed=%d, want exact-lease route pruned", removed)
	}
}

func TestTerminalRecoveryReportMustCoverCandidates(t *testing.T) {
	svc := NewRegistryService(registrytest.NewStore(t), 5, 15)
	base := time.Unix(1_700_400_000, 0)
	scopedID := scopeTerminalSessionID("owner-a", "session-a")
	svc.bindTerminalSessionRoute(scopedID, "node-a", base)
	svc.updateTerminalSessionRouteLease(scopedID, "node-a", base.Add(time.Minute).UnixMilli(), base)
	candidates := svc.beginTerminalSessionRecovery("node-a", base)
	session := newActiveSessionAt("node-a", "worker-session-a", &registryv1.ConnectHello{
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec, MaxInflight: 1}},
	}, base)
	session.setRecoveryCandidates(candidates)

	if err := svc.applyTerminalSessionRecoveryReport(session, &registryv1.TerminalSessionRecoveryReport{}, base); err == nil {
		t.Fatal("partial recovery report unexpectedly accepted")
	}
}

func TestTerminalRecoveryReportIsIdempotentOnlyWhenUnchanged(t *testing.T) {
	svc := NewRegistryService(registrytest.NewStore(t), 5, 15)
	base := time.Unix(1_700_500_000, 0)
	scopedID := scopeTerminalSessionID("owner-a", "session-a")
	svc.bindTerminalSessionRoute(scopedID, "node-a", base)
	svc.updateTerminalSessionRouteLease(scopedID, "node-a", base.Add(time.Minute).UnixMilli(), base)
	candidates := svc.beginTerminalSessionRecovery("node-a", base)
	session := newActiveSessionAt("node-a", "worker-session-a", &registryv1.ConnectHello{
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec, MaxInflight: 1}},
	}, base)
	session.setRecoveryCandidates(candidates)
	report := &registryv1.TerminalSessionRecoveryReport{Results: []*registryv1.TerminalSessionRecoveryResult{
		{SessionId: scopedID, Status: registryv1.TerminalSessionRecoveryResult_RECOVERED},
	}}
	if err := svc.applyTerminalSessionRecoveryReport(session, report, base.Add(time.Second)); err != nil {
		t.Fatalf("apply recovery report: %v", err)
	}
	session.markRecoveryComplete()
	if !session.matchesRecoveryResults(report) {
		t.Fatal("unchanged recovery report must be accepted as an idempotent retry")
	}
	changed := &registryv1.TerminalSessionRecoveryReport{Results: []*registryv1.TerminalSessionRecoveryResult{
		{SessionId: scopedID, Status: registryv1.TerminalSessionRecoveryResult_MISSING},
	}}
	if session.matchesRecoveryResults(changed) {
		t.Fatal("changed recovery report must not be accepted as an idempotent retry")
	}
}

func TestTerminalRecoveryRejectsCandidateReassignedToAnotherWorker(t *testing.T) {
	svc := NewRegistryService(registrytest.NewStore(t), 5, 15)
	base := time.Unix(1_700_600_000, 0)
	scopedID := scopeTerminalSessionID("owner-a", "session-a")
	svc.bindTerminalSessionRoute(scopedID, "node-a", base)
	svc.updateTerminalSessionRouteLease(scopedID, "node-a", base.Add(time.Minute).UnixMilli(), base)
	candidates := svc.beginTerminalSessionRecovery("node-a", base)
	session := newActiveSessionAt("node-a", "worker-session-a", &registryv1.ConnectHello{
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec, MaxInflight: 1}},
	}, base)
	session.setRecoveryCandidates(candidates)
	svc.bindTerminalSessionRoute(scopedID, "node-b", base.Add(time.Second))
	err := svc.applyTerminalSessionRecoveryReport(session, &registryv1.TerminalSessionRecoveryReport{
		Results: []*registryv1.TerminalSessionRecoveryResult{{
			SessionId: scopedID, Status: registryv1.TerminalSessionRecoveryResult_RECOVERED,
		}},
	}, base.Add(2*time.Second))
	if err == nil {
		t.Fatal("recovery report unexpectedly changed a route reassigned to another worker")
	}
	route, ok := svc.terminalSessionRouteSnapshot(scopedID, base.Add(2*time.Second))
	if !ok || route.NodeID != "node-b" {
		t.Fatalf("reassigned route changed: %#v ok=%v", route, ok)
	}
}
