package sqlc

import "github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc/sqlitegen"

type (
	Account                                              = sqlitegen.Account
	ApiKey                                               = sqlitegen.ApiKey
	BeginPersistentVolumeDeletionParams                  = sqlitegen.BeginPersistentVolumeDeletionParams
	ClearPersistentVolumeMountAttemptsParams             = sqlitegen.ClearPersistentVolumeMountAttemptsParams
	ClearWorkerSessionByNodeAndSessionParams             = sqlitegen.ClearWorkerSessionByNodeAndSessionParams
	CompletePersistentVolumeCreationParams               = sqlitegen.CompletePersistentVolumeCreationParams
	CompletePersistentVolumeDeletionParams               = sqlitegen.CompletePersistentVolumeDeletionParams
	CreatePersistentVolumeMountAttemptParams             = sqlitegen.CreatePersistentVolumeMountAttemptParams
	CreatePersistentVolumeParams                         = sqlitegen.CreatePersistentVolumeParams
	DeleteAPIKeyByIDAndAccountParams                     = sqlitegen.DeleteAPIKeyByIDAndAccountParams
	DeleteProxyRouteByKeyAndOwnerParams                  = sqlitegen.DeleteProxyRouteByKeyAndOwnerParams
	DeleteTerminalSessionRouteBySessionAndNodeParams     = sqlitegen.DeleteTerminalSessionRouteBySessionAndNodeParams
	DeleteTrustedTokenByIDAndAccountParams               = sqlitegen.DeleteTrustedTokenByIDAndAccountParams
	GetAPIKeyByAccountAndNameKeyParams                   = sqlitegen.GetAPIKeyByAccountAndNameKeyParams
	GetPersistentVolumeParams                            = sqlitegen.GetPersistentVolumeParams
	GetTaskByOwnerAndRequestParams                       = sqlitegen.GetTaskByOwnerAndRequestParams
	GetTrustedTokenByAccountAndNameKeyParams             = sqlitegen.GetTrustedTokenByAccountAndNameKeyParams
	InsertAPIKeyIfAbsentParams                           = sqlitegen.InsertAPIKeyIfAbsentParams
	InsertAPIKeyParams                                   = sqlitegen.InsertAPIKeyParams
	InsertAccountIfAbsentParams                          = sqlitegen.InsertAccountIfAbsentParams
	InsertAccountParams                                  = sqlitegen.InsertAccountParams
	InsertProvisionedWorkerNodeIfAbsentParams            = sqlitegen.InsertProvisionedWorkerNodeIfAbsentParams
	InsertProxyRouteParams                               = sqlitegen.InsertProxyRouteParams
	InsertTaskParams                                     = sqlitegen.InsertTaskParams
	InsertTrustedTokenIfAbsentParams                     = sqlitegen.InsertTrustedTokenIfAbsentParams
	InsertTrustedTokenParams                             = sqlitegen.InsertTrustedTokenParams
	InsertWorkerCapabilityParams                         = sqlitegen.InsertWorkerCapabilityParams
	InsertWorkerCredentialIfAbsentParams                 = sqlitegen.InsertWorkerCredentialIfAbsentParams
	InsertWorkerLabelParams                              = sqlitegen.InsertWorkerLabelParams
	LatestPersistentVolumeMountDeadlineParams            = sqlitegen.LatestPersistentVolumeMountDeadlineParams
	ListAccountsPageParams                               = sqlitegen.ListAccountsPageParams
	ListAccountsPageRow                                  = sqlitegen.ListAccountsPageRow
	ListOnlineWorkerNodeIDsByCapabilityParams            = sqlitegen.ListOnlineWorkerNodeIDsByCapabilityParams
	ListOnlineWorkerNodeIDsByOwnerTypeAndCapabilityParams = sqlitegen.ListOnlineWorkerNodeIDsByOwnerTypeAndCapabilityParams
	ListPersistentVolumesParams                          = sqlitegen.ListPersistentVolumesParams
	ListWorkerCapabilitiesByNodeRow                      = sqlitegen.ListWorkerCapabilitiesByNodeRow
	ListWorkerLabelsByNodeRow                            = sqlitegen.ListWorkerLabelsByNodeRow
	ListWorkerNodeIDsByOwnerAndTypeParams                = sqlitegen.ListWorkerNodeIDsByOwnerAndTypeParams
	MarkNonTerminalTasksFailedOnStartupParams            = sqlitegen.MarkNonTerminalTasksFailedOnStartupParams
	MarkTaskDispatchedParams                             = sqlitegen.MarkTaskDispatchedParams
	MarkTaskRunningParams                                = sqlitegen.MarkTaskRunningParams
	MarkTaskTerminalParams                               = sqlitegen.MarkTaskTerminalParams
	PersistentVolume                                     = sqlitegen.PersistentVolume
	ProxyRoute                                           = sqlitegen.ProxyRoute
	SetPersistentVolumeMountParams                       = sqlitegen.SetPersistentVolumeMountParams
	Task                                                 = sqlitegen.Task
	TerminalSessionRoute                                 = sqlitegen.TerminalSessionRoute
	TrustedToken                                         = sqlitegen.TrustedToken
	UpdateAccountPasswordByIDParams                      = sqlitegen.UpdateAccountPasswordByIDParams
	UpdatePersistentVolumeOperationParams                = sqlitegen.UpdatePersistentVolumeOperationParams
	UpdateWorkerHeartbeatBySessionParams                 = sqlitegen.UpdateWorkerHeartbeatBySessionParams
	UpsertTerminalSessionRouteParams                     = sqlitegen.UpsertTerminalSessionRouteParams
	UpsertWorkerNodeParams                               = sqlitegen.UpsertWorkerNodeParams
	WorkerCapability                                     = sqlitegen.WorkerCapability
	WorkerCredential                                     = sqlitegen.WorkerCredential
	WorkerLabel                                          = sqlitegen.WorkerLabel
	WorkerNode                                           = sqlitegen.WorkerNode
)
