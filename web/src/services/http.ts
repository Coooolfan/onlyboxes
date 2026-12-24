export class UnauthorizedError extends Error {
  constructor() {
    super('authentication required')
    this.name = 'UnauthorizedError'
  }
}

export function isUnauthorizedError(error: unknown): error is UnauthorizedError {
  return error instanceof UnauthorizedError
}

export async function parseAPIError(response: Response): Promise<string> {
  try {
    const payload = (await response.json()) as { error?: string }
    if (typeof payload.error === 'string' && payload.error.trim() !== '') {
      return payload.error
    }
  } catch {
    // ignore parsing failures and fall back to status text
  }
  return `API ${response.status}: ${response.statusText}`
}

export interface APIRequestInit extends RequestInit {
  json?: unknown
}

export async function request(url: string, init: APIRequestInit = {}): Promise<Response> {
  const { json, headers: rawHeaders, ...rest } = init
  const headers = new Headers(rawHeaders ?? {})
  if (!headers.has('Accept')) {
    headers.set('Accept', 'application/json')
  }
  let body = rest.body
  if (json !== undefined) {
    headers.set('Content-Type', 'application/json')
    body = JSON.stringify(json)
  }

  const response = await fetch(url, { ...rest, headers, body, credentials: 'same-origin' })
  if (response.status === 401) {
    throw new UnauthorizedError()
  }
  return response
}

export async function requestJSON<T>(url: string, init?: APIRequestInit): Promise<T> {
  const response = await request(url, init)
  if (!response.ok) {
    throw new Error(await parseAPIError(response))
  }
  return (await response.json()) as T
}

export async function requestVoid(url: string, init?: APIRequestInit): Promise<void> {
  const response = await request(url, init)
  if (!response.ok) {
    throw new Error(await parseAPIError(response))
  }
}
