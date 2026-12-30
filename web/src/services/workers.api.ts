import { requestJSON, requestVoid } from '@/services/http'
import type {
  APIKeyCreateInput,
  APIKeyCreateResponse,
  APIKeyListResponse,
  TrustedTokenCreateInput,
  TrustedTokenCreateResponse,
  TrustedTokenListResponse,
  WorkerInflightResponse,
  WorkerListResponse,
  WorkerStartupCommandResponse,
  WorkerStatsResponse,
  WorkerStatus,
  WorkerType,
} from '@/types/workers'

export async function fetchWorkersAPI(
  status: WorkerStatus,
  page: number,
  pageSize: number,
  signal: AbortSignal,
): Promise<WorkerListResponse> {
  const query = new URLSearchParams({ status, page: String(page), page_size: String(pageSize) })
  const payload = await requestJSON<Partial<WorkerListResponse>>(`/api/v1/workers?${query}`, {
    signal,
  })
  return {
    items: payload.items ?? [],
    total: payload.total ?? 0,
    page: payload.page ?? page,
    page_size: payload.page_size ?? pageSize,
  }
}

export async function fetchWorkerStatsAPI(
  staleAfterSec: number,
  signal: AbortSignal,
): Promise<WorkerStatsResponse> {
  const query = new URLSearchParams({ stale_after_sec: String(staleAfterSec) })
  const payload = await requestJSON<Partial<WorkerStatsResponse>>(
    `/api/v1/workers/stats?${query}`,
    { signal },
  )
  return {
    total: payload.total ?? 0,
    online: payload.online ?? 0,
    offline: payload.offline ?? 0,
    stale: payload.stale ?? 0,
    stale_after_sec: payload.stale_after_sec ?? staleAfterSec,
    generated_at: payload.generated_at ?? '',
  }
}

export async function fetchWorkerInflightAPI(signal: AbortSignal): Promise<WorkerInflightResponse> {
  const payload = await requestJSON<Partial<WorkerInflightResponse>>('/api/v1/workers/inflight', {
    signal,
  })
  return {
    workers: (payload.workers ?? []).map((worker) => ({
      node_id: worker.node_id ?? '',
      active_session_count: worker.active_session_count ?? 0,
      capabilities: worker.capabilities ?? [],
    })),
    generated_at: payload.generated_at ?? '',
  }
}

export async function createWorkerAPI(
  workerType: WorkerType,
): Promise<WorkerStartupCommandResponse> {
  const payload = await requestJSON<Partial<WorkerStartupCommandResponse>>('/api/v1/workers', {
    method: 'POST',
    json: { type: workerType },
  })
  const nodeID = payload.node_id?.trim()
  const type = payload.type
  const workerSecret = payload.worker_secret?.trim()
  if (!nodeID || (type !== 'normal' && type !== 'worker-sys') || !workerSecret) {
    throw new Error('API returned invalid worker startup payload.')
  }
  return { node_id: nodeID, type, worker_secret: workerSecret }
}

export async function deleteWorkerAPI(nodeID: string): Promise<void> {
  await requestVoid(`/api/v1/workers/${encodeURIComponent(nodeID)}`, { method: 'DELETE' })
}

export async function fetchTrustedTokensAPI(
  signal: AbortSignal,
): Promise<TrustedTokenListResponse> {
  const payload = await requestJSON<Partial<TrustedTokenListResponse>>('/api/v1/tokens', { signal })
  return { items: payload.items ?? [], total: payload.total ?? 0 }
}

export async function createTrustedTokenAPI(
  input: TrustedTokenCreateInput,
): Promise<TrustedTokenCreateResponse> {
  const payload = await requestJSON<Partial<TrustedTokenCreateResponse>>('/api/v1/tokens', {
    method: 'POST',
    json: { name: input.name },
  })
  const token = payload.token?.trim() ?? ''
  if (!token) {
    throw new Error('API returned empty token value.')
  }
  return {
    id: payload.id ?? '',
    name: payload.name ?? '',
    token,
    token_masked: payload.token_masked ?? '',
    created_at: payload.created_at ?? '',
    updated_at: payload.updated_at ?? '',
  }
}

export async function deleteTrustedTokenAPI(tokenID: string): Promise<void> {
  await requestVoid(`/api/v1/tokens/${encodeURIComponent(tokenID)}`, { method: 'DELETE' })
}

export async function fetchAPIKeysAPI(signal: AbortSignal): Promise<APIKeyListResponse> {
  const payload = await requestJSON<Partial<APIKeyListResponse>>('/api/v1/api-keys', { signal })
  return { items: payload.items ?? [], total: payload.total ?? 0 }
}

export async function createAPIKeyAPI(input: APIKeyCreateInput): Promise<APIKeyCreateResponse> {
  const payload = await requestJSON<Partial<APIKeyCreateResponse>>('/api/v1/api-keys', {
    method: 'POST',
    json: { name: input.name },
  })
  const key = payload.key?.trim() ?? ''
  if (!key) {
    throw new Error('API returned empty api key value.')
  }
  return {
    id: payload.id ?? '',
    name: payload.name ?? '',
    key,
    key_masked: payload.key_masked ?? '',
    created_at: payload.created_at ?? '',
    updated_at: payload.updated_at ?? '',
  }
}

export async function deleteAPIKeyAPI(keyID: string): Promise<void> {
  await requestVoid(`/api/v1/api-keys/${encodeURIComponent(keyID)}`, { method: 'DELETE' })
}
