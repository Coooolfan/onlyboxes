package registry

import (
	"errors"
	"sync"
	"time"

	"github.com/onlyboxes/onlyboxes/console/internal/persistence"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
)

var ErrNodeNotFound = errors.New("worker node not found")
var ErrWorkerCredentialMissing = errors.New("worker credential missing")
var ErrPersistenceDBRequired = errors.New("registry store requires non-nil persistence db")

const DefaultCapabilityMaxInflight int32 = 4

type WorkerStatus string

type WorkerConnectionConflictPolicy string

const (
	StatusAll     WorkerStatus = "all"
	StatusOnline  WorkerStatus = "online"
	StatusOffline WorkerStatus = "offline"

	WorkerConnectionConflictPolicyReplace WorkerConnectionConflictPolicy = "REPLACE"
	WorkerConnectionConflictPolicyReject  WorkerConnectionConflictPolicy = "REJECT"
)

type CapabilityDeclaration struct {
	Name        string `json:"name"`
	MaxInflight int32  `json:"max_inflight"`
}

type Worker struct {
	NodeID       string
	Provisioned  bool
	OwnerID      string
	WorkerType   string
	NodeName     string
	ExecutorKind string
	Capabilities []CapabilityDeclaration
	Labels       map[string]string
	Version      string
	RegisteredAt time.Time
	LastSeenAt   time.Time
}

type WorkerView struct {
	Worker
	Status WorkerStatus
}

type WorkerStats struct {
	Total   int `json:"total"`
	Online  int `json:"online"`
	Offline int `json:"offline"`
	Stale   int `json:"stale"`
}

type ProvisionedWorker struct {
	NodeID     string
	OwnerID    string
	WorkerType string
}

type Store struct {
	db            *persistence.DB
	queries       *sqlc.Queries
	proxyInsertMu sync.Mutex
	onlineMu      sync.RWMutex
	onlineNodesFn func(time.Time) map[string]struct{}
}

func NewStoreWithPersistence(db *persistence.DB) (*Store, error) {
	if db == nil {
		return nil, ErrPersistenceDBRequired
	}
	return &Store{db: db, queries: db.Queries}, nil
}

func (s *Store) SetOnlineNodesProvider(fn func(time.Time) map[string]struct{}) {
	if s == nil {
		return
	}
	s.onlineMu.Lock()
	defer s.onlineMu.Unlock()
	s.onlineNodesFn = fn
}

func (s *Store) onlineNodesSnapshot(now time.Time) (map[string]struct{}, bool) {
	if s == nil {
		return nil, false
	}
	s.onlineMu.RLock()
	fn := s.onlineNodesFn
	s.onlineMu.RUnlock()
	if fn == nil {
		return nil, false
	}
	return fn(now), true
}

func (s *Store) Persistence() *persistence.DB {
	if s == nil {
		return nil
	}
	return s.db
}
