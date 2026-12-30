import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { flushPromises } from '@vue/test-utils'

import router from '../router'
import {
  adminSessionPayload,
  confirmDestructiveAction,
  defaultAccountsPayload,
  jsonResponse,
  mountApp,
  noContentResponse,
  setInputValue,
  stubFetch,
  unauthorizedResponse,
  waitForRoute,
} from './testkit'

describe('Accounts Page', () => {
  beforeEach(() => vi.restoreAllMocks())
  afterEach(() => vi.unstubAllGlobals())

  it('loads accounts and deletes a member account', async () => {
    let accountItems = defaultAccountsPayload().items
    const fetchMock = stubFetch((url, method) => {
      if (url === '/api/v1/auth/session') return jsonResponse(adminSessionPayload)
      if (url.startsWith('/api/v1/accounts?')) {
        return jsonResponse({
          items: accountItems,
          total: accountItems.length,
          page: 1,
          page_size: 20,
        })
      }
      if (url === '/api/v1/accounts/acc-member' && method === 'DELETE') {
        accountItems = accountItems.filter((item) => item.account_id !== 'acc-member')
        return noContentResponse()
      }
    })

    const wrapper = await mountApp('/accounts')
    try {
      expect(wrapper.find('.account-panel').exists()).toBe(true)
      expect(wrapper.text()).toContain('member-test')

      const accountDeleteBtn = wrapper.find('.account-panel .account-delete-btn')
      expect(accountDeleteBtn.exists()).toBe(true)
      await accountDeleteBtn.trigger('click')
      await confirmDestructiveAction()

      const deleteCall = fetchMock.mock.calls.find(
        ([url, init]) =>
          String(url) === '/api/v1/accounts/acc-member' &&
          String((init as RequestInit | undefined)?.method).toUpperCase() === 'DELETE',
      )
      expect(deleteCall).toBeTruthy()
      expect(wrapper.text()).not.toContain('member-test')
    } finally {
      wrapper.unmount()
    }
  })

  it('shows create-account panel when registration is enabled and submits form', async () => {
    const fetchMock = stubFetch((url, method) => {
      if (url === '/api/v1/auth/session') return jsonResponse(adminSessionPayload)
      if (url.startsWith('/api/v1/accounts?')) return jsonResponse(defaultAccountsPayload())
      if (url === '/api/v1/accounts' && method === 'POST') {
        return jsonResponse({
          account: { account_id: 'acc-member-new', username: 'member-new', is_admin: false },
          created_at: '2026-02-20T00:00:00Z',
          updated_at: '2026-02-20T00:00:00Z',
        })
      }
    })

    const wrapper = await mountApp('/accounts')
    try {
      const openCreateAccountBtn = wrapper
        .findAll('button')
        .find((button) => button.text() === 'Create Account')
      expect(openCreateAccountBtn).toBeTruthy()
      await openCreateAccountBtn?.trigger('click')
      await flushPromises()

      expect(document.body.querySelector('.account-modal')).toBeTruthy()
      const nameInput = document.body.querySelector<HTMLInputElement>(
        '.account-modal input[type="text"]',
      )
      const passwordInput = document.body.querySelector<HTMLInputElement>(
        '.account-modal input[type="password"]',
      )
      const form = document.body.querySelector<HTMLFormElement>('.account-modal form.account-form')
      expect(nameInput && passwordInput && form).toBeTruthy()

      await setInputValue(nameInput!, 'member-new')
      await setInputValue(passwordInput!, 'member-pass')
      form!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
      await flushPromises()

      expect(document.body.textContent ?? '').toContain('Created account member-new')
      expect(nameInput?.value ?? '').toBe('')
      expect(passwordInput?.value ?? '').toBe('')
      expect(
        fetchMock.mock.calls.some(
          ([url, init]) =>
            String(url) === '/api/v1/accounts' &&
            String((init as RequestInit | undefined)?.method).toUpperCase() === 'POST',
        ),
      ).toBe(true)
    } finally {
      wrapper.unmount()
    }
  })

  it('hides create-account panel when registration is disabled', async () => {
    stubFetch((url) => {
      if (url === '/api/v1/auth/session') {
        return jsonResponse({ ...adminSessionPayload, registration_enabled: false })
      }
      if (url.startsWith('/api/v1/accounts?')) return jsonResponse(defaultAccountsPayload())
    })

    const wrapper = await mountApp('/accounts')
    expect(wrapper.text()).not.toContain('Create Account')
    wrapper.unmount()
  })

  it('returns to login when refresh receives 401', async () => {
    let forceUnauthorized = false
    stubFetch((url) => {
      if (url === '/api/v1/auth/session') return jsonResponse(adminSessionPayload)
      if (url.startsWith('/api/v1/accounts?')) {
        return forceUnauthorized ? unauthorizedResponse() : jsonResponse(defaultAccountsPayload())
      }
    })

    const wrapper = await mountApp('/accounts')
    try {
      forceUnauthorized = true
      const refreshBtn = wrapper.find('button[aria-label="Refresh"]')
      expect(refreshBtn.exists()).toBe(true)
      await refreshBtn.trigger('click')
      await flushPromises()
      await flushPromises()
      await waitForRoute('/login')
      expect(router.currentRoute.value.path).toBe('/login')
    } finally {
      wrapper.unmount()
    }
  })

  it('closes create-account modal and redirects to login when submit receives 401', async () => {
    stubFetch((url, method) => {
      if (url === '/api/v1/auth/session') return jsonResponse(adminSessionPayload)
      if (url.startsWith('/api/v1/accounts?')) return jsonResponse(defaultAccountsPayload())
      if (url === '/api/v1/accounts' && method === 'POST') return unauthorizedResponse()
    })

    const wrapper = await mountApp('/accounts')
    try {
      const openCreateAccountBtn = wrapper
        .findAll('button')
        .find((button) => button.text() === 'Create Account')
      expect(openCreateAccountBtn).toBeTruthy()
      await openCreateAccountBtn?.trigger('click')
      await flushPromises()

      const nameInput = document.body.querySelector<HTMLInputElement>(
        '.account-modal input[type="text"]',
      )
      const passwordInput = document.body.querySelector<HTMLInputElement>(
        '.account-modal input[type="password"]',
      )
      const form = document.body.querySelector<HTMLFormElement>('.account-modal form.account-form')
      expect(nameInput && passwordInput && form).toBeTruthy()

      await setInputValue(nameInput!, 'member-new')
      await setInputValue(passwordInput!, 'member-pass')
      form!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
      await flushPromises()
      await waitForRoute('/login')

      expect(router.currentRoute.value.path).toBe('/login')
      expect(document.body.querySelector('.account-modal')).toBeNull()
    } finally {
      wrapper.unmount()
    }
  })
})
