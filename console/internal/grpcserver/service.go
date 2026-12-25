package grpcserver

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/uuidv4"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
)

const (
	maxNodeIDLength                   = 128
	echoCapabilityName                = "echo"
	defaultEchoTimeout                = 5 * time.Second
	defaultCloseMessage               = "session closed"
	defaultCapabilityMaxInflight      = int(registry.DefaultCapabilityMaxInflight)
	maxProvisioningCreateAttempts     = 8
	heartbeatAckEnqueueTimeout        = 500 * time.Millisecond
	controlOutboundBufferSize         = 32
	commandOutboundBufferSize         = 128
	defaultTaskRetentionWindow        = 10 * time.Minute
	defaultCommandDispatchTimeout     = 60 * time.Second
	defaultTerminalRouteTTL           = 30 * time.Minute
	defaultComputerUseSessionIDPrefix = "CU:"
	terminalRoutePruneMinInterval     = 1 * time.Minute
	terminalRouteStoreTimeout         = 5 * time.Second
	computerUseCapabilityName         = "computeruse"
	computerUseCapabilityDeclared     = "computerUse"
	readImageCapabilityName           = "readimage"
	readImageCapabilityDeclared       = "readImage"
)

// workerSysAllowedCapabilities is the complete capability surface that a
// provisioned worker-sys may advertise. Values are the canonical wire names.
var workerSysAllowedCapabilities = map[string]string{
	computerUseCapabilityName: computerUseCapabilityDeclared,
	readImageCapabilityName:   readImageCapabilityDeclared,
}

var ErrNoEchoWorker = errors.New("no online worker supports echo")
var ErrEchoTimeout = errors.New("echo command timed out")
var ErrNoCapabilityWorker = errors.New("no online worker supports capability")
var ErrNoWorkerCapacity = errors.New("no online worker capacity for capability")
var ErrTargetWorkerOffline = errors.New("target worker-sys is offline")
var ErrTargetWorkerCapabilityUnavailable = errors.New("target worker-sys does not support capability")
var ErrTaskRequestInProgress = errors.New("task request already in progress")

type RegistryService struct {
	registryv1.UnimplementedWorkerRegistryServiceServer

	store                      *registry.Store
	hasherMu                   sync.RWMutex
	hasher                     *persistence.Hasher
	heartbeatIntervalSec       int32
	offlineTTLSec              int32
	workerConnectionPolicy     registry.WorkerConnectionConflictPolicy
	nowFn                      func() time.Time
	newSessionIDFn             func() (string, error)
	newCommandIDFn             func() (string, error)
	newTaskIDFn                func() (string, error)
	newTerminalSessionIDFn     func() (string, error)
	taskRetention              time.Duration
	computerUseSessionIDPrefix string
	proxyEnabled               bool
	proxyAllowedWorkerCIDRs    []netip.Prefix
	proxyAllowedWorkerPorts    []uint16
	proxyAllowedDirectDomains  []string

	sessionsMu sync.RWMutex
	sessions   map[string]*activeSession
	roundRobin uint64

	// Confirmed terminal session routes live exclusively in SQLite via
	// terminalRouteStore. terminalRouteReservations tracks only in-flight
	// provisional first-dispatch reservations before confirmation.
	terminalRoutesMu             sync.RWMutex
	terminalRouteReservations    map[string]terminalRouteReservation
	terminalRouteReservationSeq  uint64
	terminalRouteTTL             time.Duration
	terminalRouteStore           terminalSessionRouteStore
	lastTerminalRoutePruneUnixMs atomic.Int64

	volumeLocks  [64]sync.Mutex
	volumeConfig *registryv1.PersistentVolumeConfig

	tasksMu sync.RWMutex
	// Active task runtime index:
	// - tasks stores in-flight task runtime records by task_id.
	// - taskRequestReservations tracks (owner_id, request_id) currently being validated/created.
	tasks                        map[string]*taskRecord
	taskRequestReservations      map[string]struct{}
	criticalPersistenceFailureFn func(error)
	lastInlineTaskPruneUnixMs    atomic.Int64
}

func NewRegistryService(
	store *registry.Store,
	heartbeatIntervalSec int32,
	offlineTTLSec int32,
) *RegistryService {
	var hasher *persistence.Hasher
	if store != nil && store.Persistence() != nil {
		hasher = store.Persistence().Hasher
	}
	svc := &RegistryService{
		store:                        store,
		hasher:                       hasher,
		heartbeatIntervalSec:         heartbeatIntervalSec,
		offlineTTLSec:                offlineTTLSec,
		workerConnectionPolicy:       registry.WorkerConnectionConflictPolicyReplace,
		nowFn:                        time.Now,
		newSessionIDFn:               uuidv4.New,
		newCommandIDFn:               uuidv4.New,
		newTaskIDFn:                  uuidv4.New,
		newTerminalSessionIDFn:       uuidv4.New,
		taskRetention:                defaultTaskRetentionWindow,
		computerUseSessionIDPrefix:   defaultComputerUseSessionIDPrefix,
		sessions:                     make(map[string]*activeSession),
		terminalRouteReservations:    make(map[string]terminalRouteReservation),
		terminalRouteTTL:             defaultTerminalRouteTTL,
		terminalRouteStore:           store,
		tasks:                        make(map[string]*taskRecord),
		taskRequestReservations:      make(map[string]struct{}),
		criticalPersistenceFailureFn: func(error) {},
	}
	if store != nil {
		store.SetOnlineNodesProvider(svc.OnlineNodeIDs)
	}
	return svc
}

func (s *RegistryService) OnlineNodeIDs(now time.Time) map[string]struct{} {
	if s == nil {
		return map[string]struct{}{}
	}
	if now.IsZero() {
		now = s.nowFn()
	}
	offlineTTL := time.Duration(s.offlineTTLSec) * time.Second

	s.sessionsMu.RLock()
	defer s.sessionsMu.RUnlock()

	online := make(map[string]struct{}, len(s.sessions))
	for nodeID, session := range s.sessions {
		if session == nil {
			continue
		}
		select {
		case <-session.done:
			continue
		default:
		}
		if offlineTTL > 0 {
			lastHeartbeat := time.UnixMilli(session.lastHeartbeatUnixMs.Load())
			if now.Sub(lastHeartbeat) > offlineTTL {
				continue
			}
		}
		online[nodeID] = struct{}{}
	}
	return online
}

func (s *RegistryService) SetComputerUseSessionIDPrefix(prefix string) {
	if s == nil {
		return
	}
	trimmed := strings.TrimSpace(prefix)
	if trimmed == "" {
		trimmed = defaultComputerUseSessionIDPrefix
	}
	s.computerUseSessionIDPrefix = trimmed
}

func (s *RegistryService) SetWorkerConnectionConflictPolicy(policy registry.WorkerConnectionConflictPolicy) {
	if s == nil {
		return
	}
	if policy == registry.WorkerConnectionConflictPolicyReject {
		s.workerConnectionPolicy = policy
		return
	}
	s.workerConnectionPolicy = registry.WorkerConnectionConflictPolicyReplace
}

func (s *RegistryService) SetTaskRetention(retention time.Duration) {
	if s == nil || retention <= 0 {
		return
	}
	s.tasksMu.Lock()
	defer s.tasksMu.Unlock()
	s.taskRetention = retention
}

func (s *RegistryService) PruneExpiredTasks(now time.Time) int {
	if s == nil || s.store == nil || s.store.Persistence() == nil {
		return 0
	}
	removed, err := s.store.Persistence().Queries.DeleteExpiredTerminalTasks(context.Background(), now.UnixMilli())
	if err != nil {
		return 0
	}
	return int(removed)
}
