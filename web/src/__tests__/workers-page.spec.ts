import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { flushPromises } from '@vue/test-utils'

import router from '../router'
import {
  adminSessionPayload,
  confirmDestructiveAction,
  inflightPayload,
  jsonResponse,
  memberSessionPayload,
  mountApp,
  noContentResponse,
  statsPayload,
  stubFetch,
  unauthorizedResponse,
  waitForRoute,
  workersPayload,
} from './testkit'

function stubWorkersFetch(overrides?: {
  session?: unknown
  workers?: unknown
  inflight?: unknown
  extra?: (url: string, method: string, init?: RequestInit) => unknown | undefined
}) {
  return stubFetch((url, method, init) => {
    const extraResult = overrides?.extra?.(url, method, init)
    if (extraResult !== undefined) return extraResult
    if (url === '/api/v1/auth/session')
      return jsonResponse(overrides?.session ?? adminSessionPayload)
    if (url.startsWith('/api/v1/workers/stats')) return jsonResponse(statsPayload)
    if (url.startsWith('/api/v1/workers/inflight'))
      return jsonResponse(overrides?.inflight ?? inflightPayload)
    if (url.startsWith('/api/v1/workers?'))
      return jsonResponse(overrides?.workers ?? workersPayload)
  })
}

describe('Workers Page', () => {
  beforeEach(() => vi.restoreAllMocks())
  afterEach(() => vi.unstubAllGlobals())

  it('shows worker health and active sessions in the stats grid', async () => {
    stubWorkersFetch()
    const wrapper = await mountApp('/workers')

    expect(wrapper.text()).toContain('Online Workers')
    expect(wrapper.text()).toContain('120/150')
    expect(wrapper.text()).toContain('Active Sessions')
    expect(wrapper.text()).toContain('3')
    expect(wrapper.text()).not.toContain('active sessions:')
    expect(wrapper.text()).not.toContain('Total Workers')
    wrapper.unmount()
  })

  it('logs out and returns to login panel', async () => {
    let authenticated = true
    const fetchMock = stubFetch((url) => {
      if (url === '/api/v1/auth/logout') {
        authenticated = false
        return noContentResponse()
      }
      if (!authenticated) return unauthorizedResponse()
      if (url === '/api/v1/auth/session') return jsonResponse(adminSessionPayload)
      if (url.startsWith('/api/v1/workers/stats')) return jsonResponse(statsPayload)
      if (url.startsWith('/api/v1/workers/inflight')) return jsonResponse(inflightPayload)
      if (url.startsWith('/api/v1/workers?')) return jsonResponse(workersPayload)
    })

    const wrapper = await mountApp('/workers')
    expect(wrapper.text()).toContain('version: v0.1.0')

    await wrapper.get('header.h-16 .relative > button').trigger('click')
    await flushPromises()
    const logoutBtn = wrapper.findAll('button').find((button) => button.text() === 'Logout')
    expect(logoutBtn).toBeTruthy()
    await logoutBtn?.trigger('click')
    await flushPromises()
    await flushPromises()
    await waitForRoute('/login')

    expect(router.currentRoute.value.path).toBe('/login')
    expect(fetchMock.mock.calls.some(([url]) => String(url) === '/api/v1/auth/logout')).toBe(true)
    wrapper.unmount()
  })

  it('returns to login when refresh receives 401', async () => {
    let forceUnauthorized = false
    stubWorkersFetch({
      extra: (url) =>
        forceUnauthorized && url.startsWith('/api/v1/workers') ? unauthorizedResponse() : undefined,
    })

    const wrapper = await mountApp('/workers')
    await flushPromises()
    await flushPromises()

    forceUnauthorized = true
    const refreshBtn = wrapper.find('button[aria-label="Refresh"]')
    expect(refreshBtn.exists()).toBe(true)
    await refreshBtn.trigger('click')
    await flushPromises()
    await flushPromises()
    await waitForRoute('/login')

    expect(router.currentRoute.value.path).toBe('/login')
    wrapper.unmount()
  })

  it('adds worker and shows modal before manual copy', async () => {
    const writeText = vi.fn(async () => {})
    Object.defineProperty(window.navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    })

    const fetchMock = stubWorkersFetch({
      extra: (url, method, init) => {
        if (url === '/api/v1/workers' && method === 'POST') {
          expect(JSON.parse(String(init?.body ?? '{}'))).toEqual({ type: 'normal' })
          return jsonResponse({ node_id: 'node-2', type: 'normal', worker_secret: 'secret-2' })
        }
      },
    })

    const wrapper = await mountApp('/workers')
    const addBtn = wrapper.find('[data-testid="create-worker-button"]')
    expect(addBtn.exists()).toBe(true)
    await addBtn.trigger('click')
    await flushPromises()
    expect(document.body.querySelector('.worker-type-modal')).toBeTruthy()
    document.body
      .querySelector<HTMLButtonElement>('[data-testid="worker-type-option-normal"]')!
      .click()
    await flushPromises()
    await flushPromises()

    expect(fetchMock.mock.calls.some(([url]) => String(url) === '/api/v1/workers')).toBe(true)
    expect(writeText).not.toHaveBeenCalled()
    expect(document.body.querySelector('.worker-modal')).toBeTruthy()
    expect(document.body.textContent ?? '').toContain('Worker Created')
    wrapper.unmount()
  })

  it('navigates to startup tool with prefill when clicking Open in Startup Tool', async () => {
    stubWorkersFetch({
      extra: (url, method) => {
        if (url === '/api/v1/workers' && method === 'POST') {
          return jsonResponse({ node_id: 'node-2', type: 'normal', worker_secret: 'secret-2' })
        }
      },
    })

    const wrapper = await mountApp('/workers')
    try {
      await wrapper.find('[data-testid="create-worker-button"]').trigger('click')
      await flushPromises()
      document.body
        .querySelector<HTMLButtonElement>('[data-testid="worker-type-option-normal"]')!
        .click()
      await flushPromises()
      await flushPromises()

      const startupToolBtn = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="open-in-startup-tool"]',
      )
      expect(startupToolBtn?.textContent?.trim()).toContain('Open in Startup Tool')

      startupToolBtn!.click()
      await router.push('/tools/worker-startup')
      await flushPromises()
      await flushPromises()
      await waitForRoute('/tools/worker-startup')

      expect(router.currentRoute.value.path).toBe('/tools/worker-startup')
      expect(wrapper.get('[data-testid="prefilled-credentials-notice"]').text()).toContain(
        'WORKER_ID and WORKER_SECRET are already filled in',
      )
      expect(wrapper.get('[data-testid="worker-id-prefilled-hint"]').text()).toContain(
        'Already Filled',
      )
      expect(wrapper.get('[data-testid="worker-secret-prefilled-hint"]').text()).toContain(
        'Already Filled',
      )
      expect(wrapper.text()).toContain('node-2')
    } finally {
      wrapper.unmount()
    }
  })

  it('deletes worker and refreshes list', async () => {
    let deleted = false
    const fetchMock = stubWorkersFetch({
      extra: (url, method) => {
        if (url.startsWith('/api/v1/workers?')) {
          return deleted
            ? jsonResponse({ items: [], total: 0, page: 1, page_size: 25 })
            : jsonResponse(workersPayload)
        }
        if (url === '/api/v1/workers/node-1' && method === 'DELETE') {
          deleted = true
          return noContentResponse()
        }
      },
    })

    const wrapper = await mountApp('/workers')
    const deleteBtn = wrapper
      .find('tbody tr')
      .findAll('button')
      .find((b) => b.text() === 'Delete')
    expect(deleteBtn).toBeTruthy()
    await deleteBtn?.trigger('click')
    await confirmDestructiveAction()

    expect(wrapper.text()).toContain('No workers found in current filter.')
    expect(
      fetchMock.mock.calls.some(
        ([url, init]) =>
          String(url) === '/api/v1/workers/node-1' &&
          String((init as RequestInit | undefined)?.method).toUpperCase() === 'DELETE',
      ),
    ).toBe(true)
    wrapper.unmount()
  })

  it('matches capability inflight status with case-insensitive names', async () => {
    stubWorkersFetch({
      workers: {
        ...workersPayload,
        items: [
          {
            ...workersPayload.items[0],
            capabilities: [
              { name: 'echo' },
              { name: 'pythonExec' },
              { name: 'terminalExec' },
              { name: 'terminalResource' },
            ],
          },
        ],
      },
      inflight: {
        ...inflightPayload,
        workers: [
          {
            node_id: 'node-1',
            capabilities: [
              { name: 'echo', inflight: 1, max_inflight: 4 },
              { name: 'pythonexec', inflight: 0, max_inflight: 4 },
              { name: 'terminalexec', inflight: 2, max_inflight: 4 },
              { name: 'terminalresource', inflight: 3, max_inflight: 6 },
            ],
          },
        ],
      },
    })

    const wrapper = await mountApp('/workers')
    try {
      const badgeTexts = wrapper.findAll('.capability-badge').map((item) => item.text())
      expect(badgeTexts.some((t) => t.includes('echo') && t.includes('1/4'))).toBeTruthy()
      expect(badgeTexts.some((t) => t.includes('pythonExec') && t.includes('0/4'))).toBeTruthy()
      expect(badgeTexts.some((t) => t.includes('terminalExec') && t.includes('2/4'))).toBeTruthy()
      expect(
        badgeTexts.some((t) => t.includes('terminalResource') && t.includes('3/6')),
      ).toBeTruthy()
    } finally {
      wrapper.unmount()
    }
  })

  it('renders labels as per-line badges with vertical scroll', async () => {
    stubWorkersFetch({
      workers: {
        ...workersPayload,
        items: [
          {
            ...workersPayload.items[0],
            labels: {
              zone: 'a',
              region: 'us-west',
              env: 'prod',
              team: 'core',
              tier: 'backend',
              runtime: 'docker',
            },
          },
        ],
      },
    })

    const wrapper = await mountApp('/workers')
    try {
      await wrapper.get('input[type="checkbox"]').setValue(true)
      await flushPromises()

      expect(wrapper.text()).toContain('node-1')
      const labelList = wrapper.find('.worker-label-list')
      expect(labelList.classes()).toContain('max-h-24')
      expect(labelList.classes()).toContain('overflow-y-auto')

      const labelTexts = wrapper.findAll('.worker-label-badge').map((item) => item.text())
      expect(labelTexts).toHaveLength(6)
      for (const expected of [
        'zone=a',
        'region=us-west',
        'env=prod',
        'team=core',
        'tier=backend',
        'runtime=docker',
      ]) {
        expect(labelTexts).toContain(expected)
      }
    } finally {
      wrapper.unmount()
    }
  })

  it('keeps labels column hidden by default', async () => {
    stubWorkersFetch({
      workers: {
        ...workersPayload,
        items: [{ ...workersPayload.items[0], labels: { zone: 'a', env: 'prod' } }],
      },
    })

    const wrapper = await mountApp('/workers')
    try {
      expect(wrapper.findAll('th').map((item) => item.text())).not.toContain('Labels')
      expect(wrapper.text()).not.toContain('node-1')
      expect(wrapper.text()).not.toContain('zone=a')
      expect(wrapper.find('.worker-label-list').exists()).toBe(false)
    } finally {
      wrapper.unmount()
    }
  })

  it('syncs status/page from query and back to URL', async () => {
    const fetchMock = stubWorkersFetch({
      extra: (url) =>
        url.startsWith('/api/v1/workers?status=online&page=2')
          ? jsonResponse({ ...workersPayload, total: 100, page: 2 })
          : undefined,
    })

    const wrapper = await mountApp('/workers?status=online&page=2')
    expect(
      fetchMock.mock.calls.some(([url]) =>
        String(url).startsWith('/api/v1/workers?status=online&page=2'),
      ),
    ).toBe(true)

    const allTab = wrapper.findAll('button').find((button) => button.text() === 'All')
    await allTab?.trigger('click')
    await flushPromises()

    expect(router.currentRoute.value.path).toBe('/workers')
    expect(router.currentRoute.value.query.status).toBeUndefined()
    expect(router.currentRoute.value.query.page).toBeUndefined()
    wrapper.unmount()
  })

  it('changes password from workers page modal', async () => {
    const fetchMock = stubWorkersFetch({
      extra: (url, method) =>
        url === '/api/v1/auth/password' && method === 'POST' ? noContentResponse() : undefined,
    })

    const wrapper = await mountApp('/workers')
    try {
      await wrapper.get('header.h-16 .relative > button').trigger('click')
      await flushPromises()
      const changePasswordBtn = wrapper
        .findAll('button')
        .find((b) => b.text() === 'Change Password')
      await changePasswordBtn?.trigger('click')
      await flushPromises()

      expect(document.body.querySelector('.password-modal')).toBeTruthy()
      const currentInput = document.body.querySelector<HTMLInputElement>('#current-password')!
      const newInput = document.body.querySelector<HTMLInputElement>('#new-password')!
      const form = document.body.querySelector<HTMLFormElement>('form.password-form')!
      currentInput.value = 'password-test'
      currentInput.dispatchEvent(new Event('input', { bubbles: true }))
      newInput.value = 'password-next'
      newInput.dispatchEvent(new Event('input', { bubbles: true }))
      form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
      await flushPromises()

      expect(document.body.textContent ?? '').toContain('Password updated successfully.')
      const passwordCall = fetchMock.mock.calls.find(
        ([url, init]) =>
          String(url) === '/api/v1/auth/password' &&
          String((init as RequestInit | undefined)?.method).toUpperCase() === 'POST',
      )
      expect(JSON.parse(String((passwordCall?.[1] as RequestInit | undefined)?.body))).toEqual({
        current_password: 'password-test',
        new_password: 'password-next',
      })
    } finally {
      wrapper.unmount()
    }
  })

  it('allows non-admin workers page and creates worker-sys only', async () => {
    stubWorkersFetch({
      session: memberSessionPayload,
      extra: (url, method, init) => {
        if (url === '/api/v1/workers' && method === 'POST') {
          expect(JSON.parse(String(init?.body ?? '{}'))).toEqual({ type: 'worker-sys' })
          return jsonResponse({
            node_id: 'node-sys-1',
            type: 'worker-sys',
            worker_secret: 'secret-sys-1',
          })
        }
      },
    })

    const wrapper = await mountApp('/workers')
    try {
      expect(router.currentRoute.value.path).toBe('/workers')
      expect(wrapper.text()).toContain('Create Worker-Sys')
      await wrapper.get('[data-testid="create-worker-button"]').trigger('click')
      await flushPromises()
      await flushPromises()
      expect(document.body.textContent ?? '').toContain('worker-sys')
    } finally {
      wrapper.unmount()
    }
  })
})
