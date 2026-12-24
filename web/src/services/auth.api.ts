import { defaultConsoleRepoURL, defaultConsoleVersion } from '@/constants/console'
import { parseAPIError, requestJSON, requestVoid } from '@/services/http'
import type {
  AccountListItem,
  AccountListResponse,
  AccountProfile,
  ConsoleSessionPayload,
  RegisterAccountPayload,
} from '@/types/auth'

export class InvalidCredentialsError extends Error {
  constructor() {
    super('invalid credentials')
    this.name = 'InvalidCredentialsError'
  }
}

export function isInvalidCredentialsError(error: unknown): error is InvalidCredentialsError {
  return error instanceof InvalidCredentialsError
}

function parseAccountProfile(payload: unknown): AccountProfile {
  const value = payload as Partial<AccountProfile> | null
  const accountID = value?.account_id?.trim() ?? ''
  const username = value?.username?.trim() ?? ''
  if (!accountID || !username) {
    throw new Error('API returned invalid account profile.')
  }
  return { account_id: accountID, username, is_admin: value?.is_admin === true }
}

function parseSessionPayload(payload: unknown): ConsoleSessionPayload {
  const value = payload as Partial<ConsoleSessionPayload> | null
  const consoleVersion =
    typeof value?.console_version === 'string' ? value.console_version.trim() : ''
  const consoleRepoURL =
    typeof value?.console_repo_url === 'string' ? value.console_repo_url.trim() : ''
  return {
    authenticated: value?.authenticated === true,
    account: parseAccountProfile(value?.account),
    registration_enabled: value?.registration_enabled === true,
    console_version: consoleVersion || defaultConsoleVersion,
    console_repo_url: consoleRepoURL || defaultConsoleRepoURL,
  }
}

function parseAccountListItem(payload: unknown): AccountListItem {
  const value = payload as Partial<AccountListItem> | null
  return {
    ...parseAccountProfile(value),
    created_at: typeof value?.created_at === 'string' ? value.created_at : '',
    updated_at: typeof value?.updated_at === 'string' ? value.updated_at : '',
  }
}

export async function loginAPI(username: string, password: string): Promise<ConsoleSessionPayload> {
  const response = await fetch('/api/v1/auth/login', {
    method: 'POST',
    headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
    credentials: 'same-origin',
    body: JSON.stringify({ username, password }),
  })
  if (response.status === 401) {
    throw new InvalidCredentialsError()
  }
  if (!response.ok) {
    throw new Error(await parseAPIError(response))
  }
  return parseSessionPayload(await response.json())
}

export async function logoutAPI(): Promise<void> {
  await fetch('/api/v1/auth/logout', {
    method: 'POST',
    headers: { Accept: 'application/json' },
    credentials: 'same-origin',
  })
}

export async function probeSessionAPI(): Promise<ConsoleSessionPayload> {
  return parseSessionPayload(await requestJSON('/api/v1/auth/session'))
}

export async function createAccountAPI(
  username: string,
  password: string,
): Promise<RegisterAccountPayload> {
  const payload = await requestJSON<Partial<RegisterAccountPayload> | null>('/api/v1/accounts', {
    method: 'POST',
    json: { username, password },
  })
  return {
    account: parseAccountProfile(payload?.account),
    created_at: typeof payload?.created_at === 'string' ? payload.created_at : '',
    updated_at: typeof payload?.updated_at === 'string' ? payload.updated_at : '',
  }
}

export async function changePasswordAPI(
  currentPassword: string,
  newPassword: string,
): Promise<void> {
  await requestVoid('/api/v1/auth/password', {
    method: 'POST',
    json: { current_password: currentPassword, new_password: newPassword },
  })
}

export async function fetchAccountsAPI(
  page: number,
  pageSize: number,
  signal: AbortSignal,
): Promise<AccountListResponse> {
  const query = new URLSearchParams({ page: String(page), page_size: String(pageSize) })
  const payload = await requestJSON<Partial<AccountListResponse> | null>(
    `/api/v1/accounts?${query}`,
    { signal },
  )
  const items = Array.isArray(payload?.items) ? payload.items.map(parseAccountListItem) : []
  return {
    items,
    total: typeof payload?.total === 'number' ? payload.total : items.length,
    page: typeof payload?.page === 'number' ? payload.page : page,
    page_size: typeof payload?.page_size === 'number' ? payload.page_size : pageSize,
  }
}

export async function deleteAccountAPI(accountID: string): Promise<void> {
  await requestVoid(`/api/v1/accounts/${encodeURIComponent(accountID)}`, { method: 'DELETE' })
}
