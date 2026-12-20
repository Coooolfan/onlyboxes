package sqlc

import (
	"context"
	"database/sql"

	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc/pggen"
)

type postgresAdapter struct {
	*pggen.Queries
}

func (a postgresAdapter) withTx(tx *sql.Tx) backend {
	return postgresAdapter{Queries: a.Queries.WithTx(tx)}
}

func convertSlice[To, From any](in []From, fn func(From) To) []To {
	if in == nil {
		return nil
	}
	out := make([]To, len(in))
	for i, item := range in {
		out[i] = fn(item)
	}
	return out
}

func (a postgresAdapter) BeginPersistentVolumeDeletion(ctx context.Context, arg BeginPersistentVolumeDeletionParams) error {
	return a.Queries.BeginPersistentVolumeDeletion(ctx, pggen.BeginPersistentVolumeDeletionParams(arg))
}

func (a postgresAdapter) ClearPersistentVolumeMountAttempts(ctx context.Context, arg ClearPersistentVolumeMountAttemptsParams) error {
	return a.Queries.ClearPersistentVolumeMountAttempts(ctx, pggen.ClearPersistentVolumeMountAttemptsParams(arg))
}

func (a postgresAdapter) ClearWorkerSessionByNodeAndSession(ctx context.Context, arg ClearWorkerSessionByNodeAndSessionParams) (int64, error) {
	return a.Queries.ClearWorkerSessionByNodeAndSession(ctx, pggen.ClearWorkerSessionByNodeAndSessionParams(arg))
}

func (a postgresAdapter) CompletePersistentVolumeCreation(ctx context.Context, arg CompletePersistentVolumeCreationParams) error {
	return a.Queries.CompletePersistentVolumeCreation(ctx, pggen.CompletePersistentVolumeCreationParams(arg))
}

func (a postgresAdapter) CompletePersistentVolumeDeletion(ctx context.Context, arg CompletePersistentVolumeDeletionParams) error {
	return a.Queries.CompletePersistentVolumeDeletion(ctx, pggen.CompletePersistentVolumeDeletionParams(arg))
}

func (a postgresAdapter) CreatePersistentVolume(ctx context.Context, arg CreatePersistentVolumeParams) error {
	return a.Queries.CreatePersistentVolume(ctx, pggen.CreatePersistentVolumeParams(arg))
}

func (a postgresAdapter) CreatePersistentVolumeMountAttempt(ctx context.Context, arg CreatePersistentVolumeMountAttemptParams) error {
	return a.Queries.CreatePersistentVolumeMountAttempt(ctx, pggen.CreatePersistentVolumeMountAttemptParams(arg))
}

func (a postgresAdapter) DeleteAPIKeyByIDAndAccount(ctx context.Context, arg DeleteAPIKeyByIDAndAccountParams) (int64, error) {
	return a.Queries.DeleteAPIKeyByIDAndAccount(ctx, pggen.DeleteAPIKeyByIDAndAccountParams(arg))
}

func (a postgresAdapter) DeleteProxyRouteByKeyAndOwner(ctx context.Context, arg DeleteProxyRouteByKeyAndOwnerParams) (int64, error) {
	return a.Queries.DeleteProxyRouteByKeyAndOwner(ctx, pggen.DeleteProxyRouteByKeyAndOwnerParams(arg))
}

func (a postgresAdapter) DeleteTerminalSessionRouteBySessionAndNode(ctx context.Context, arg DeleteTerminalSessionRouteBySessionAndNodeParams) (int64, error) {
	return a.Queries.DeleteTerminalSessionRouteBySessionAndNode(ctx, pggen.DeleteTerminalSessionRouteBySessionAndNodeParams(arg))
}

func (a postgresAdapter) DeleteTrustedTokenByIDAndAccount(ctx context.Context, arg DeleteTrustedTokenByIDAndAccountParams) (int64, error) {
	return a.Queries.DeleteTrustedTokenByIDAndAccount(ctx, pggen.DeleteTrustedTokenByIDAndAccountParams(arg))
}

func (a postgresAdapter) GetAPIKeyByAccountAndNameKey(ctx context.Context, arg GetAPIKeyByAccountAndNameKeyParams) (ApiKey, error) {
	row, err := a.Queries.GetAPIKeyByAccountAndNameKey(ctx, pggen.GetAPIKeyByAccountAndNameKeyParams(arg))
	return ApiKey(row), err
}

func (a postgresAdapter) GetAPIKeyByHash(ctx context.Context, keyHash string) (ApiKey, error) {
	row, err := a.Queries.GetAPIKeyByHash(ctx, keyHash)
	return ApiKey(row), err
}

func (a postgresAdapter) GetAPIKeyByID(ctx context.Context, apiKeyID string) (ApiKey, error) {
	row, err := a.Queries.GetAPIKeyByID(ctx, apiKeyID)
	return ApiKey(row), err
}

func (a postgresAdapter) GetAccountByID(ctx context.Context, accountID string) (Account, error) {
	row, err := a.Queries.GetAccountByID(ctx, accountID)
	return Account(row), err
}

func (a postgresAdapter) GetAccountByUsernameKey(ctx context.Context, usernameKey string) (Account, error) {
	row, err := a.Queries.GetAccountByUsernameKey(ctx, usernameKey)
	return Account(row), err
}

func (a postgresAdapter) GetFirstAdminAccount(ctx context.Context) (Account, error) {
	row, err := a.Queries.GetFirstAdminAccount(ctx)
	return Account(row), err
}

func (a postgresAdapter) GetPersistentVolume(ctx context.Context, arg GetPersistentVolumeParams) (PersistentVolume, error) {
	row, err := a.Queries.GetPersistentVolume(ctx, pggen.GetPersistentVolumeParams(arg))
	return PersistentVolume(row), err
}

func (a postgresAdapter) GetTaskByID(ctx context.Context, taskID string) (Task, error) {
	row, err := a.Queries.GetTaskByID(ctx, taskID)
	return Task(row), err
}

func (a postgresAdapter) GetTaskByOwnerAndRequest(ctx context.Context, arg GetTaskByOwnerAndRequestParams) (Task, error) {
	row, err := a.Queries.GetTaskByOwnerAndRequest(ctx, pggen.GetTaskByOwnerAndRequestParams(arg))
	return Task(row), err
}

func (a postgresAdapter) GetTerminalSessionRouteBySession(ctx context.Context, scopedSessionID string) (TerminalSessionRoute, error) {
	row, err := a.Queries.GetTerminalSessionRouteBySession(ctx, scopedSessionID)
	return TerminalSessionRoute(row), err
}

func (a postgresAdapter) GetTrustedTokenByAccountAndNameKey(ctx context.Context, arg GetTrustedTokenByAccountAndNameKeyParams) (TrustedToken, error) {
	row, err := a.Queries.GetTrustedTokenByAccountAndNameKey(ctx, pggen.GetTrustedTokenByAccountAndNameKeyParams(arg))
	return TrustedToken(row), err
}

func (a postgresAdapter) GetTrustedTokenByHash(ctx context.Context, tokenHash string) (TrustedToken, error) {
	row, err := a.Queries.GetTrustedTokenByHash(ctx, tokenHash)
	return TrustedToken(row), err
}

func (a postgresAdapter) GetTrustedTokenByID(ctx context.Context, tokenID string) (TrustedToken, error) {
	row, err := a.Queries.GetTrustedTokenByID(ctx, tokenID)
	return TrustedToken(row), err
}

func (a postgresAdapter) GetWorkerCredentialByNode(ctx context.Context, nodeID string) (WorkerCredential, error) {
	row, err := a.Queries.GetWorkerCredentialByNode(ctx, nodeID)
	return WorkerCredential(row), err
}

func (a postgresAdapter) GetWorkerNodeByID(ctx context.Context, nodeID string) (WorkerNode, error) {
	row, err := a.Queries.GetWorkerNodeByID(ctx, nodeID)
	return WorkerNode(row), err
}

func (a postgresAdapter) InsertAPIKey(ctx context.Context, arg InsertAPIKeyParams) error {
	return a.Queries.InsertAPIKey(ctx, pggen.InsertAPIKeyParams(arg))
}

func (a postgresAdapter) InsertAPIKeyIfAbsent(ctx context.Context, arg InsertAPIKeyIfAbsentParams) (int64, error) {
	return a.Queries.InsertAPIKeyIfAbsent(ctx, pggen.InsertAPIKeyIfAbsentParams(arg))
}

func (a postgresAdapter) InsertAccount(ctx context.Context, arg InsertAccountParams) error {
	return a.Queries.InsertAccount(ctx, pggen.InsertAccountParams(arg))
}

func (a postgresAdapter) InsertAccountIfAbsent(ctx context.Context, arg InsertAccountIfAbsentParams) (int64, error) {
	return a.Queries.InsertAccountIfAbsent(ctx, pggen.InsertAccountIfAbsentParams(arg))
}

func (a postgresAdapter) InsertProvisionedWorkerNodeIfAbsent(ctx context.Context, arg InsertProvisionedWorkerNodeIfAbsentParams) (int64, error) {
	return a.Queries.InsertProvisionedWorkerNodeIfAbsent(ctx, pggen.InsertProvisionedWorkerNodeIfAbsentParams(arg))
}

func (a postgresAdapter) InsertProxyRoute(ctx context.Context, arg InsertProxyRouteParams) (int64, error) {
	return a.Queries.InsertProxyRoute(ctx, pggen.InsertProxyRouteParams(arg))
}

func (a postgresAdapter) InsertTask(ctx context.Context, arg InsertTaskParams) error {
	return a.Queries.InsertTask(ctx, pggen.InsertTaskParams(arg))
}

func (a postgresAdapter) InsertTrustedToken(ctx context.Context, arg InsertTrustedTokenParams) error {
	return a.Queries.InsertTrustedToken(ctx, pggen.InsertTrustedTokenParams(arg))
}

func (a postgresAdapter) InsertTrustedTokenIfAbsent(ctx context.Context, arg InsertTrustedTokenIfAbsentParams) (int64, error) {
	return a.Queries.InsertTrustedTokenIfAbsent(ctx, pggen.InsertTrustedTokenIfAbsentParams(arg))
}

func (a postgresAdapter) InsertWorkerCapability(ctx context.Context, arg InsertWorkerCapabilityParams) error {
	return a.Queries.InsertWorkerCapability(ctx, pggen.InsertWorkerCapabilityParams(arg))
}

func (a postgresAdapter) InsertWorkerCredentialIfAbsent(ctx context.Context, arg InsertWorkerCredentialIfAbsentParams) (int64, error) {
	return a.Queries.InsertWorkerCredentialIfAbsent(ctx, pggen.InsertWorkerCredentialIfAbsentParams(arg))
}

func (a postgresAdapter) InsertWorkerLabel(ctx context.Context, arg InsertWorkerLabelParams) error {
	return a.Queries.InsertWorkerLabel(ctx, pggen.InsertWorkerLabelParams(arg))
}

func (a postgresAdapter) LatestPersistentVolumeMountDeadline(ctx context.Context, arg LatestPersistentVolumeMountDeadlineParams) (int64, error) {
	return a.Queries.LatestPersistentVolumeMountDeadline(ctx, pggen.LatestPersistentVolumeMountDeadlineParams(arg))
}

func (a postgresAdapter) ListAPIKeysByAccount(ctx context.Context, accountID string) ([]ApiKey, error) {
	rows, err := a.Queries.ListAPIKeysByAccount(ctx, accountID)
	return convertSlice(rows, func(r pggen.ApiKey) ApiKey { return ApiKey(r) }), err
}

func (a postgresAdapter) ListAccountsPage(ctx context.Context, arg ListAccountsPageParams) ([]ListAccountsPageRow, error) {
	rows, err := a.Queries.ListAccountsPage(ctx, pggen.ListAccountsPageParams{
		Limit:  arg.Limit,
		Offset: arg.Offset,
	})
	return convertSlice(rows, func(r pggen.ListAccountsPageRow) ListAccountsPageRow { return ListAccountsPageRow(r) }), err
}

func (a postgresAdapter) ListActiveProxyRoutes(ctx context.Context, expiresAtUnixMs int64) ([]ProxyRoute, error) {
	rows, err := a.Queries.ListActiveProxyRoutes(ctx, expiresAtUnixMs)
	return convertSlice(rows, func(r pggen.ProxyRoute) ProxyRoute { return ProxyRoute(r) }), err
}

func (a postgresAdapter) ListActiveTerminalSessionRoutes(ctx context.Context, leaseExpiresUnixMs int64) ([]TerminalSessionRoute, error) {
	rows, err := a.Queries.ListActiveTerminalSessionRoutes(ctx, leaseExpiresUnixMs)
	return convertSlice(rows, func(r pggen.TerminalSessionRoute) TerminalSessionRoute { return TerminalSessionRoute(r) }), err
}

func (a postgresAdapter) ListOnlineWorkerNodeIDsByCapability(ctx context.Context, arg ListOnlineWorkerNodeIDsByCapabilityParams) ([]string, error) {
	return a.Queries.ListOnlineWorkerNodeIDsByCapability(ctx, pggen.ListOnlineWorkerNodeIDsByCapabilityParams(arg))
}

func (a postgresAdapter) ListOnlineWorkerNodeIDsByOwnerTypeAndCapability(ctx context.Context, arg ListOnlineWorkerNodeIDsByOwnerTypeAndCapabilityParams) ([]string, error) {
	return a.Queries.ListOnlineWorkerNodeIDsByOwnerTypeAndCapability(ctx, pggen.ListOnlineWorkerNodeIDsByOwnerTypeAndCapabilityParams(arg))
}

func (a postgresAdapter) ListPendingVolumeOperations(ctx context.Context, operationUntilUnixMs int64) ([]PersistentVolume, error) {
	rows, err := a.Queries.ListPendingVolumeOperations(ctx, operationUntilUnixMs)
	return convertSlice(rows, func(r pggen.PersistentVolume) PersistentVolume { return PersistentVolume(r) }), err
}

func (a postgresAdapter) ListPersistentVolumes(ctx context.Context, arg ListPersistentVolumesParams) ([]PersistentVolume, error) {
	rows, err := a.Queries.ListPersistentVolumes(ctx, pggen.ListPersistentVolumesParams{
		OwnerID: arg.OwnerID,
		Limit:   arg.Limit,
		Offset:  arg.Offset,
	})
	return convertSlice(rows, func(r pggen.PersistentVolume) PersistentVolume { return PersistentVolume(r) }), err
}

func (a postgresAdapter) ListTrustedTokensByAccount(ctx context.Context, accountID string) ([]TrustedToken, error) {
	rows, err := a.Queries.ListTrustedTokensByAccount(ctx, accountID)
	return convertSlice(rows, func(r pggen.TrustedToken) TrustedToken { return TrustedToken(r) }), err
}

func (a postgresAdapter) ListWorkerCapabilitiesAll(ctx context.Context) ([]WorkerCapability, error) {
	rows, err := a.Queries.ListWorkerCapabilitiesAll(ctx)
	return convertSlice(rows, func(r pggen.WorkerCapability) WorkerCapability { return WorkerCapability(r) }), err
}

func (a postgresAdapter) ListWorkerCapabilitiesByNode(ctx context.Context, nodeID string) ([]ListWorkerCapabilitiesByNodeRow, error) {
	rows, err := a.Queries.ListWorkerCapabilitiesByNode(ctx, nodeID)
	return convertSlice(rows, func(r pggen.ListWorkerCapabilitiesByNodeRow) ListWorkerCapabilitiesByNodeRow {
		return ListWorkerCapabilitiesByNodeRow(r)
	}), err
}

func (a postgresAdapter) ListWorkerCredentials(ctx context.Context) ([]WorkerCredential, error) {
	rows, err := a.Queries.ListWorkerCredentials(ctx)
	return convertSlice(rows, func(r pggen.WorkerCredential) WorkerCredential { return WorkerCredential(r) }), err
}

func (a postgresAdapter) ListWorkerLabelsAll(ctx context.Context) ([]WorkerLabel, error) {
	rows, err := a.Queries.ListWorkerLabelsAll(ctx)
	return convertSlice(rows, func(r pggen.WorkerLabel) WorkerLabel { return WorkerLabel(r) }), err
}

func (a postgresAdapter) ListWorkerLabelsByNode(ctx context.Context, nodeID string) ([]ListWorkerLabelsByNodeRow, error) {
	rows, err := a.Queries.ListWorkerLabelsByNode(ctx, nodeID)
	return convertSlice(rows, func(r pggen.ListWorkerLabelsByNodeRow) ListWorkerLabelsByNodeRow {
		return ListWorkerLabelsByNodeRow(r)
	}), err
}

func (a postgresAdapter) ListWorkerNodeIDsByOwnerAndType(ctx context.Context, arg ListWorkerNodeIDsByOwnerAndTypeParams) ([]string, error) {
	return a.Queries.ListWorkerNodeIDsByOwnerAndType(ctx, pggen.ListWorkerNodeIDsByOwnerAndTypeParams(arg))
}

func (a postgresAdapter) ListWorkerNodesOrdered(ctx context.Context) ([]WorkerNode, error) {
	rows, err := a.Queries.ListWorkerNodesOrdered(ctx)
	return convertSlice(rows, func(r pggen.WorkerNode) WorkerNode { return WorkerNode(r) }), err
}

func (a postgresAdapter) MarkNonTerminalTasksFailedOnStartup(ctx context.Context, arg MarkNonTerminalTasksFailedOnStartupParams) (int64, error) {
	return a.Queries.MarkNonTerminalTasksFailedOnStartup(ctx, pggen.MarkNonTerminalTasksFailedOnStartupParams(arg))
}

func (a postgresAdapter) MarkTaskDispatched(ctx context.Context, arg MarkTaskDispatchedParams) (int64, error) {
	return a.Queries.MarkTaskDispatched(ctx, pggen.MarkTaskDispatchedParams(arg))
}

func (a postgresAdapter) MarkTaskRunning(ctx context.Context, arg MarkTaskRunningParams) (int64, error) {
	return a.Queries.MarkTaskRunning(ctx, pggen.MarkTaskRunningParams(arg))
}

func (a postgresAdapter) MarkTaskTerminal(ctx context.Context, arg MarkTaskTerminalParams) (int64, error) {
	return a.Queries.MarkTaskTerminal(ctx, pggen.MarkTaskTerminalParams(arg))
}

func (a postgresAdapter) SetPersistentVolumeMount(ctx context.Context, arg SetPersistentVolumeMountParams) error {
	return a.Queries.SetPersistentVolumeMount(ctx, pggen.SetPersistentVolumeMountParams(arg))
}

func (a postgresAdapter) UpdateAccountPasswordByID(ctx context.Context, arg UpdateAccountPasswordByIDParams) (int64, error) {
	return a.Queries.UpdateAccountPasswordByID(ctx, pggen.UpdateAccountPasswordByIDParams(arg))
}

func (a postgresAdapter) UpdatePersistentVolumeOperation(ctx context.Context, arg UpdatePersistentVolumeOperationParams) error {
	return a.Queries.UpdatePersistentVolumeOperation(ctx, pggen.UpdatePersistentVolumeOperationParams(arg))
}

func (a postgresAdapter) UpdateWorkerHeartbeatBySession(ctx context.Context, arg UpdateWorkerHeartbeatBySessionParams) (int64, error) {
	return a.Queries.UpdateWorkerHeartbeatBySession(ctx, pggen.UpdateWorkerHeartbeatBySessionParams(arg))
}

func (a postgresAdapter) UpsertTerminalSessionRoute(ctx context.Context, arg UpsertTerminalSessionRouteParams) (int64, error) {
	return a.Queries.UpsertTerminalSessionRoute(ctx, pggen.UpsertTerminalSessionRouteParams(arg))
}

func (a postgresAdapter) UpsertWorkerNode(ctx context.Context, arg UpsertWorkerNodeParams) error {
	return a.Queries.UpsertWorkerNode(ctx, pggen.UpsertWorkerNodeParams(arg))
}
