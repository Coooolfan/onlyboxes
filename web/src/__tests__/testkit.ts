import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { vi } from 'vitest'

import App from '../App.vue'
import router from '../router'

if (typeof HTMLDialogElement !== 'undefined') {
  if (!HTMLDialogElement.prototype.showModal) {
    HTMLDialogElement.prototype.showModal = function showModal() {
      this.setAttribute('open', '')
    }
  }
  if (!HTMLDialogElement.prototype.close) {
    HTMLDialogElement.prototype.close = function close() {
      this.removeAttribute('open')
    }
  }
}

if (typeof HTMLElement !== 'undefined' && !HTMLElement.prototype.showPopover) {
  const openPopovers = new Set<HTMLElement>()
  const dispatchToggle = (
    el: HTMLElement,
    oldState: 'open' | 'closed',
    newState: 'open' | 'closed',
  ) => {
    const event = new Event('toggle')
    Object.assign(event, { oldState, newState })
    el.dispatchEvent(event)
  }
  const findTargetPopover = (invoker: HTMLElement): HTMLElement | null => {
    if (invoker instanceof HTMLButtonElement && invoker.disabled) {
      return null
    }
    const targetId = invoker.getAttribute('popovertarget')
    if (!targetId) {
      return null
    }
    const root = invoker.getRootNode()
    if (root instanceof Document || root instanceof ShadowRoot) {
      return root.getElementById(targetId)
    }
    if (root instanceof Element) {
      return (
        Array.from(root.querySelectorAll<HTMLElement>('[id]')).find((el) => el.id === targetId) ??
        null
      )
    }
    return null
  }
  const lightDismissPopovers = (target: Node, invokerPopover: HTMLElement | null) => {
    const targetRoot = target.getRootNode()
    for (const popover of Array.from(openPopovers)) {
      if (popover.getRootNode() !== targetRoot) {
        continue
      }
      const attr = popover.getAttribute('popover')
      const isAuto = attr === '' || attr?.toLowerCase() === 'auto'
      if (!isAuto || popover === invokerPopover || popover.contains(target)) {
        continue
      }
      popover.hidePopover()
    }
  }
  HTMLElement.prototype.showPopover = function showPopover() {
    if (openPopovers.has(this)) {
      return
    }
    openPopovers.add(this)
    dispatchToggle(this, 'closed', 'open')
  }
  HTMLElement.prototype.hidePopover = function hidePopover() {
    if (!openPopovers.has(this)) {
      return
    }
    openPopovers.delete(this)
    dispatchToggle(this, 'open', 'closed')
  }
  HTMLElement.prototype.togglePopover = function togglePopover(force?: boolean) {
    const shouldOpen = force ?? !openPopovers.has(this)
    if (shouldOpen) {
      this.showPopover()
    } else {
      this.hidePopover()
    }
    return openPopovers.has(this)
  }

  const lightDismissed = new WeakSet<Event>()
  const invokerHandled = new WeakSet<Event>()

  const resolveClickContext = (target: EventTarget | null) => {
    if (!(target instanceof Node)) {
      return { targetNode: null, invoker: null, invokerPopover: null }
    }
    const element = target instanceof Element ? target : target.parentElement
    const invoker = element?.closest<HTMLElement>('[popovertarget]') ?? null
    const invokerPopover = invoker ? findTargetPopover(invoker) : null
    return { targetNode: target, invoker, invokerPopover }
  }

  const runLightDismiss = (event: Event, target: EventTarget | null) => {
    if (lightDismissed.has(event)) {
      return
    }
    lightDismissed.add(event)
    const { targetNode, invokerPopover } = resolveClickContext(target)
    if (targetNode) {
      lightDismissPopovers(targetNode, invokerPopover)
    }
  }

  const runInvokerAction = (event: Event, target: EventTarget | null) => {
    if (invokerHandled.has(event) || event.defaultPrevented) {
      return
    }
    invokerHandled.add(event)
    const { invoker, invokerPopover } = resolveClickContext(target)
    if (!invoker || !invokerPopover) {
      return
    }
    const action = (invoker.getAttribute('popovertargetaction') ?? 'toggle').toLowerCase()
    if (action === 'show') {
      invokerPopover.showPopover()
    } else if (action === 'hide') {
      invokerPopover.hidePopover()
    } else {
      invokerPopover.togglePopover()
    }
  }

  if (typeof document !== 'undefined') {
    document.addEventListener('click', (event) => runLightDismiss(event, event.target), true)
    document.addEventListener('click', (event) => runInvokerAction(event, event.target), false)
  }

  const origDispatchEvent = EventTarget.prototype.dispatchEvent
  EventTarget.prototype.dispatchEvent = function dispatchEventWithPopover(event: Event): boolean {
    if (event.type !== 'click' || !(this instanceof Node)) {
      return origDispatchEvent.call(this, event)
    }
    runLightDismiss(event, this)
    const result = origDispatchEvent.call(this, event)
    runInvokerAction(event, this)
    return result
  }
}

export const adminSessionPayload = {
  authenticated: true,
  account: {
    account_id: 'acc-admin',
    username: 'admin-test',
    is_admin: true,
  },
  registration_enabled: true,
  console_version: 'v0.1.0',
  console_repo_url: 'https://github.com/Coooolfan/onlyboxes',
}

export const memberSessionPayload = {
  authenticated: true,
  account: {
    account_id: 'acc-member',
    username: 'member-test',
    is_admin: false,
  },
  registration_enabled: false,
  console_version: 'v0.1.0',
  console_repo_url: 'https://github.com/Coooolfan/onlyboxes',
}

export const statsPayload = {
  total: 150,
  online: 120,
  offline: 30,
  stale: 10,
  stale_after_sec: 45,
  generated_at: '2026-02-16T10:00:10Z',
}

export const workersPayload = {
  items: [
    {
      node_id: 'node-1',
      node_name: 'worker-1',
      executor_kind: 'docker',
      capabilities: [{ name: 'echo' }],
      labels: { zone: 'a' },
      version: 'v0.1.0',
      status: 'online',
      registered_at: '2026-02-16T10:00:00Z',
      last_seen_at: '2026-02-16T10:00:05Z',
    },
  ],
  total: 1,
  page: 1,
  page_size: 25,
}

export const inflightPayload = {
  workers: [
    {
      node_id: 'node-1',
      active_session_count: 3,
      capabilities: [{ name: 'echo', inflight: 1, max_inflight: 4 }],
    },
  ],
  generated_at: '2026-02-16T10:00:10Z',
}

export function defaultTokensPayload() {
  return {
    items: [
      {
        id: 'tok-1',
        name: 'ci-prod',
        token_masked: 'obx_****9fa1',
        created_at: '2026-02-16T10:00:00Z',
        updated_at: '2026-02-16T10:00:00Z',
      },
    ],
    total: 1,
  }
}

export function defaultAPIKeysPayload() {
  return {
    items: [
      {
        id: 'apik-1',
        name: 'ci-prod',
        key_masked: 'obxk****9fa1',
        created_at: '2026-02-16T10:00:00Z',
        updated_at: '2026-02-16T10:00:00Z',
      },
    ],
    total: 1,
  }
}

export function defaultAccountsPayload() {
  return {
    items: [
      {
        account_id: 'acc-admin',
        username: 'admin-test',
        is_admin: true,
        created_at: '2026-02-16T10:00:00Z',
        updated_at: '2026-02-16T10:00:00Z',
      },
      {
        account_id: 'acc-member',
        username: 'member-test',
        is_admin: false,
        created_at: '2026-02-16T11:00:00Z',
        updated_at: '2026-02-16T11:00:00Z',
      },
    ],
    total: 2,
    page: 1,
    page_size: 20,
  }
}

export function jsonResponse(payload: unknown) {
  return { ok: true, status: 200, statusText: 'OK', json: async () => payload }
}

export function noContentResponse() {
  return { ok: true, status: 204, statusText: 'No Content', json: async () => ({}) }
}

export function unauthorizedResponse() {
  return {
    ok: false,
    status: 401,
    statusText: 'Unauthorized',
    json: async () => ({ error: 'authentication required' }),
  }
}

export type FetchRouteHandler = (
  url: string,
  method: string,
  init?: RequestInit,
) => unknown | undefined

export function stubFetch(handler: FetchRouteHandler) {
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    const method = String(init?.method ?? 'GET').toUpperCase()
    const result = handler(url, method, init)
    if (result !== undefined) {
      return result
    }
    throw new Error(`unexpected url: ${url} method=${method}`)
  })
  vi.stubGlobal('fetch', fetchMock as unknown as typeof fetch)
  return fetchMock
}

export function stubWorkersFetch(overrides?: {
  session?: unknown
  workers?: unknown
  inflight?: unknown
  extra?: FetchRouteHandler
}) {
  return stubFetch((url, method, init) => {
    const extraResult = overrides?.extra?.(url, method, init)
    if (extraResult !== undefined) return extraResult
    if (url === '/api/v1/auth/session') {
      return jsonResponse(overrides?.session ?? adminSessionPayload)
    }
    if (url.startsWith('/api/v1/workers/stats')) return jsonResponse(statsPayload)
    if (url.startsWith('/api/v1/workers/inflight')) {
      return jsonResponse(overrides?.inflight ?? inflightPayload)
    }
    if (url.startsWith('/api/v1/workers?')) {
      return jsonResponse(overrides?.workers ?? workersPayload)
    }
  })
}

export function stubClipboard() {
  const writeText = vi.fn(async (_text: string) => {})
  Object.defineProperty(window.navigator, 'clipboard', {
    value: { writeText },
    configurable: true,
  })
  return writeText
}

export function findBodyButton(match: string | ((text: string) => boolean)): HTMLButtonElement {
  const predicate = typeof match === 'string' ? (text: string) => text === match : match
  const button = Array.from(document.body.querySelectorAll('button')).find((b) =>
    predicate((b.textContent ?? '').trim()),
  )
  if (!button) {
    throw new Error(`button not found in document.body: ${String(match)}`)
  }
  return button
}

export async function clickBodyButton(
  match: string | ((text: string) => boolean),
): Promise<HTMLButtonElement> {
  const button = findBodyButton(match)
  button.dispatchEvent(new MouseEvent('click', { bubbles: true }))
  await flushPromises()
  await flushPromises()
  return button
}

export async function setInputValue(input: HTMLInputElement, value: string): Promise<void> {
  input.value = value
  input.dispatchEvent(new window.Event('input', { bubbles: true }))
  input.dispatchEvent(new window.Event('change', { bubbles: true }))
  await flushPromises()
}

export async function openUserMenuItem(wrapper: VueWrapper, label: string): Promise<void> {
  await wrapper.get('header.h-16 .relative > button').trigger('click')
  await flushPromises()
  const button = wrapper.findAll('button').find((item) => item.text() === label)
  if (!button) {
    throw new Error(`user menu item not found: ${label}`)
  }
  await button.trigger('click')
  await flushPromises()
  await flushPromises()
}

export async function mountApp(path: string, options: { skipLoginBounce?: boolean } = {}) {
  const pinia = createPinia()
  setActivePinia(pinia)
  const wrapper = mount(App, { global: { plugins: [pinia, router] } })

  if (!options.skipLoginBounce) {
    await router.push('/login')
    await settleUI()
  }
  await router.push(path)
  await settleUI()

  return wrapper
}

export async function confirmDestructiveAction() {
  for (let i = 0; i < 10; i += 1) {
    const acceptBtn = document.body.querySelector<HTMLButtonElement>(
      '[data-testid="confirm-dialog-accept"]',
    )
    if (acceptBtn) {
      acceptBtn.click()
      await settleUI()
      return
    }
    await settleUI(1)
  }
  throw new Error('confirm dialog did not appear')
}

export async function waitForRoute(path: string, timeoutMs = 2000) {
  const deadline = Date.now() + timeoutMs
  while (Date.now() < deadline) {
    if (router.currentRoute.value.path === path) {
      return
    }
    await flushPromises()
    await new Promise<void>((resolve) => setTimeout(resolve, 5))
  }
}

export async function settleUI(rounds = 4) {
  for (let i = 0; i < rounds; i += 1) {
    await flushPromises()
    await new Promise<void>((resolve) => setTimeout(resolve, 0))
  }
}
