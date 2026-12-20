package sqlc

import (
	"context"
	"database/sql"

	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc/pggen"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc/sqlitegen"
)

type DBTX interface {
	ExecContext(context.Context, string, ...interface{}) (sql.Result, error)
	PrepareContext(context.Context, string) (*sql.Stmt, error)
	QueryContext(context.Context, string, ...interface{}) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...interface{}) *sql.Row
}

type backend interface {
	withTx(tx *sql.Tx) backend

	BeginPersistentVolumeDeletion(ctx context.Context, arg BeginPersistentVolumeDeletionParams) error
	ClearAllWorkerSessions(ctx context.Context) (int64, error)
	ClearPersistentVolumeMountAttempts(ctx context.Context, arg ClearPersistentVolumeMountAttemptsParams) error
	ClearWorkerSessionByNode(ctx context.Context, nodeID string) (int64, error)
	ClearWorkerSessionByNodeAndSession(ctx context.Context, arg ClearWorkerSessionByNodeAndSessionParams) (int64, error)
	CompletePersistentVolumeCreation(ctx context.Context, arg CompletePersistentVolumeCreationParams) error
	CompletePersistentVolumeDeletion(ctx context.Context, arg CompletePersistentVolumeDeletionParams) error
	CompletePersistentVolumeMountAttempt(ctx context.Context, commandID string) error
	CountAccounts(ctx context.Context) (int64, error)
	CountAdminAccounts(ctx context.Context) (int64, error)
	CountPersistentVolumes(ctx context.Context, ownerID string) (int64, error)
	CreatePersistentVolume(ctx context.Context, arg CreatePersistentVolumeParams) error
	CreatePersistentVolumeMountAttempt(ctx context.Context, arg CreatePersistentVolumeMountAttemptParams) error
	DeleteAPIKeyByIDAndAccount(ctx context.Context, arg DeleteAPIKeyByIDAndAccountParams) (int64, error)
	DeleteAccountByID(ctx context.Context, accountID string) (int64, error)
	DeleteExpiredProxyRoutes(ctx context.Context, expiresAtUnixMs int64) (int64, error)
	DeleteExpiredTerminalSessionRoutes(ctx context.Context, leaseExpiresUnixMs int64) (int64, error)
	DeleteExpiredTerminalTasks(ctx context.Context, expiresAtUnixMs int64) (int64, error)
	DeleteNonAdminAccountByID(ctx context.Context, accountID string) (int64, error)
	DeleteOfflineRuntimeWorkers(ctx context.Context, lastSeenAtUnixMs int64) (int64, error)
	DeleteProxyRouteByKeyAndOwner(ctx context.Context, arg DeleteProxyRouteByKeyAndOwnerParams) (int64, error)
	DeleteTerminalSessionRouteBySessionAndNode(ctx context.Context, arg DeleteTerminalSessionRouteBySessionAndNodeParams) (int64, error)
	DeleteTerminalSessionRoutesByNode(ctx context.Context, nodeID string) (int64, error)
	DeleteTrustedTokenByIDAndAccount(ctx context.Context, arg DeleteTrustedTokenByIDAndAccountParams) (int64, error)
	DeleteWorkerCapabilitiesByNode(ctx context.Context, nodeID string) error
	DeleteWorkerCredentialByNode(ctx context.Context, nodeID string) (int64, error)
	DeleteWorkerLabelsByNode(ctx context.Context, nodeID string) error
	DeleteWorkerNodeByID(ctx context.Context, nodeID string) (int64, error)
	GetAPIKeyByAccountAndNameKey(ctx context.Context, arg GetAPIKeyByAccountAndNameKeyParams) (ApiKey, error)
	GetAPIKeyByHash(ctx context.Context, keyHash string) (ApiKey, error)
	GetAPIKeyByID(ctx context.Context, apiKeyID string) (ApiKey, error)
	GetAccountByID(ctx context.Context, accountID string) (Account, error)
	GetAccountByUsernameKey(ctx context.Context, usernameKey string) (Account, error)
	GetFirstAdminAccount(ctx context.Context) (Account, error)
	GetPersistentVolume(ctx context.Context, arg GetPersistentVolumeParams) (PersistentVolume, error)
	GetTaskByID(ctx context.Context, taskID string) (Task, error)
	GetTaskByOwnerAndRequest(ctx context.Context, arg GetTaskByOwnerAndRequestParams) (Task, error)
	GetTerminalSessionRouteBySession(ctx context.Context, scopedSessionID string) (TerminalSessionRoute, error)
	GetTrustedTokenByAccountAndNameKey(ctx context.Context, arg GetTrustedTokenByAccountAndNameKeyParams) (TrustedToken, error)
	GetTrustedTokenByHash(ctx context.Context, tokenHash string) (TrustedToken, error)
	GetTrustedTokenByID(ctx context.Context, tokenID string) (TrustedToken, error)
	GetWorkerCredentialByNode(ctx context.Context, nodeID string) (WorkerCredential, error)
	GetWorkerNodeByID(ctx context.Context, nodeID string) (WorkerNode, error)
	InsertAPIKey(ctx context.Context, arg InsertAPIKeyParams) error
	InsertAPIKeyIfAbsent(ctx context.Context, arg InsertAPIKeyIfAbsentParams) (int64, error)
	InsertAccount(ctx context.Context, arg InsertAccountParams) error
	InsertAccountIfAbsent(ctx context.Context, arg InsertAccountIfAbsentParams) (int64, error)
	InsertProvisionedWorkerNodeIfAbsent(ctx context.Context, arg InsertProvisionedWorkerNodeIfAbsentParams) (int64, error)
	InsertProxyRoute(ctx context.Context, arg InsertProxyRouteParams) (int64, error)
	InsertTask(ctx context.Context, arg InsertTaskParams) error
	InsertTrustedToken(ctx context.Context, arg InsertTrustedTokenParams) error
	InsertTrustedTokenIfAbsent(ctx context.Context, arg InsertTrustedTokenIfAbsentParams) (int64, error)
	InsertWorkerCapability(ctx context.Context, arg InsertWorkerCapabilityParams) error
	InsertWorkerCredentialIfAbsent(ctx context.Context, arg InsertWorkerCredentialIfAbsentParams) (int64, error)
	InsertWorkerLabel(ctx context.Context, arg InsertWorkerLabelParams) error
	LatestPersistentVolumeMountDeadline(ctx context.Context, arg LatestPersistentVolumeMountDeadlineParams) (int64, error)
	ListAPIKeysByAccount(ctx context.Context, accountID string) ([]ApiKey, error)
	ListAccountsPage(ctx context.Context, arg ListAccountsPageParams) ([]ListAccountsPageRow, error)
	ListActiveProxyRoutes(ctx context.Context, expiresAtUnixMs int64) ([]ProxyRoute, error)
	ListActiveTerminalSessionRoutes(ctx context.Context, leaseExpiresUnixMs int64) ([]TerminalSessionRoute, error)
	ListOnlineWorkerNodeIDsByCapability(ctx context.Context, arg ListOnlineWorkerNodeIDsByCapabilityParams) ([]string, error)
	ListOnlineWorkerNodeIDsByOwnerTypeAndCapability(ctx context.Context, arg ListOnlineWorkerNodeIDsByOwnerTypeAndCapabilityParams) ([]string, error)
	ListPendingVolumeOperations(ctx context.Context, operationUntilUnixMs int64) ([]PersistentVolume, error)
	ListPersistentVolumes(ctx context.Context, arg ListPersistentVolumesParams) ([]PersistentVolume, error)
	ListTrustedTokensByAccount(ctx context.Context, accountID string) ([]TrustedToken, error)
	ListWorkerCapabilitiesAll(ctx context.Context) ([]WorkerCapability, error)
	ListWorkerCapabilitiesByNode(ctx context.Context, nodeID string) ([]ListWorkerCapabilitiesByNodeRow, error)
	ListWorkerCredentials(ctx context.Context) ([]WorkerCredential, error)
	ListWorkerLabelsAll(ctx context.Context) ([]WorkerLabel, error)
	ListWorkerLabelsByNode(ctx context.Context, nodeID string) ([]ListWorkerLabelsByNodeRow, error)
	ListWorkerNodeIDsByOwnerAndType(ctx context.Context, arg ListWorkerNodeIDsByOwnerAndTypeParams) ([]string, error)
	ListWorkerNodesOrdered(ctx context.Context) ([]WorkerNode, error)
	MarkNonTerminalTasksFailedOnStartup(ctx context.Context, arg MarkNonTerminalTasksFailedOnStartupParams) (int64, error)
	MarkTaskDispatched(ctx context.Context, arg MarkTaskDispatchedParams) (int64, error)
	MarkTaskRunning(ctx context.Context, arg MarkTaskRunningParams) (int64, error)
	MarkTaskTerminal(ctx context.Context, arg MarkTaskTerminalParams) (int64, error)
	SetPersistentVolumeMount(ctx context.Context, arg SetPersistentVolumeMountParams) error
	UpdateAccountPasswordByID(ctx context.Context, arg UpdateAccountPasswordByIDParams) (int64, error)
	UpdatePersistentVolumeOperation(ctx context.Context, arg UpdatePersistentVolumeOperationParams) error
	UpdateWorkerHeartbeatBySession(ctx context.Context, arg UpdateWorkerHeartbeatBySessionParams) (int64, error)
	UpsertTerminalSessionRoute(ctx context.Context, arg UpsertTerminalSessionRouteParams) (int64, error)
	UpsertWorkerNode(ctx context.Context, arg UpsertWorkerNodeParams) error
}

type Queries struct {
	backend
}

func NewSQLite(db DBTX) *Queries {
	return &Queries{backend: sqliteAdapter{Queries: sqlitegen.New(db)}}
}

func NewPostgres(db DBTX) *Queries {
	return &Queries{backend: postgresAdapter{Queries: pggen.New(db)}}
}

func (q *Queries) WithTx(tx *sql.Tx) *Queries {
	return &Queries{backend: q.backend.withTx(tx)}
}

type sqliteAdapter struct {
	*sqlitegen.Queries
}

func (a sqliteAdapter) withTx(tx *sql.Tx) backend {
	return sqliteAdapter{Queries: a.Queries.WithTx(tx)}
}
