import { defaultConsoleRepoURL, defaultConsoleVersion } from '@/constants/console'
import { isUnauthorizedError, request, requestJSON, requestVoid } from '@/services/http'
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
  try {
    return parseSessionPayload(
      await requestJSON('/api/v1/auth/login', {
        method: 'POST',
        json: { username, password },
      }),
    )
  } catch (error) {
    if (isUnauthorizedError(error)) {
      throw new InvalidCredentialsError()
    }
    throw error
  }
}

export async function logoutAPI(): Promise<void> {
  await request('/api/v1/auth/logout', { method: 'POST' })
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
