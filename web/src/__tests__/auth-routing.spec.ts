import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { flushPromises } from '@vue/test-utils'

import router from '../router'
import { useAuthStore } from '../stores/auth'
import { redirectToLogin } from '../stores/session'
import {
  adminSessionPayload,
  defaultAccountsPayload,
  defaultTokensPayload,
  jsonResponse,
  memberSessionPayload,
  mountApp,
  noContentResponse,
  stubFetch,
  stubWorkersFetch,
  unauthorizedResponse,
  workersPayload,
} from './testkit'

function stubMemberTokensFetch() {
  return stubFetch((url) => {
    if (url === '/api/v1/auth/session') return jsonResponse(memberSessionPayload)
    if (url === '/api/v1/tokens') return jsonResponse(defaultTokensPayload())
  })
}

describe('Auth Routing', () => {
  beforeEach(() => vi.restoreAllMocks())
  afterEach(() => vi.unstubAllGlobals())

  it('bootstraps auth state from /api/v1/auth/session', async () => {
    const fetchMock = stubWorkersFetch()

    const wrapper = await mountApp('/workers')

    expect(router.currentRoute.value.path).toBe('/workers')
    expect(wrapper.text()).toContain('Execution Node Control Panel')
    expect(wrapper.text()).toContain('Console v0.1.0')
    expect(wrapper.find('.console-footer-link').attributes('href')).toBe(
      'https://github.com/Coooolfan/onlyboxes',
    )
    expect(fetchMock.mock.calls.some(([url]) => String(url) === '/api/v1/auth/session')).toBe(true)

    wrapper.unmount()
  })

  it('allows admin /accounts access', async () => {
    stubFetch((url) => {
      if (url === '/api/v1/auth/session') return jsonResponse(adminSessionPayload)
      if (url.startsWith('/api/v1/accounts?')) return jsonResponse(defaultAccountsPayload())
    })

    const wrapper = await mountApp('/accounts')

    expect(router.currentRoute.value.path).toBe('/accounts')
    expect(wrapper.text()).toContain('Account Administration')

    wrapper.unmount()
  })

  it('allows non-admin /workers access', async () => {
    stubWorkersFetch({ session: memberSessionPayload })

    const wrapper = await mountApp('/workers')

    expect(router.currentRoute.value.path).toBe('/workers')
    expect(wrapper.text()).toContain('Execution Node Control Panel')

    wrapper.unmount()
  })

  it('redirects non-admin /accounts access to /tokens', async () => {
    stubFetch((url) => {
      if (url === '/api/v1/auth/session') return jsonResponse(memberSessionPayload)
      if (url === '/api/v1/tokens') return jsonResponse(defaultTokensPayload())
      if (url.startsWith('/api/v1/accounts?')) {
        throw new Error(`accounts api should not be called for non-admin: ${url}`)
      }
    })

    const wrapper = await mountApp('/accounts')

    expect(router.currentRoute.value.path).toBe('/tokens')
    expect(wrapper.text()).toContain('Trusted Token Management')

    wrapper.unmount()
  })

  it('routes non-admin login to /tokens', async () => {
    const fetchMock = stubFetch((url) => {
      if (url === '/api/v1/auth/session') return unauthorizedResponse()
      if (url === '/api/v1/auth/login') {
        return jsonResponse({ ...memberSessionPayload, authenticated: true })
      }
      if (url === '/api/v1/tokens') return jsonResponse(defaultTokensPayload())
    })

    const wrapper = await mountApp('/login')

    await wrapper.get('#dashboard-username').setValue('member-test')
    await wrapper.get('#dashboard-password').setValue('member-pass')
    await wrapper.get('form.login-form').trigger('submit.prevent')
    await flushPromises()

    expect(router.currentRoute.value.path).toBe('/tokens')
    expect(wrapper.text()).toContain('Trusted Token Management')
    expect(wrapper.text()).not.toContain('Execution Node Control Panel')

    const loginCall = fetchMock.mock.calls.find(([url]) => String(url) === '/api/v1/auth/login')
    expect(loginCall).toBeTruthy()

    wrapper.unmount()
  })

  it('redirects authenticated /login visits to role home', async () => {
    stubMemberTokensFetch()

    const wrapper = await mountApp('/login')

    expect(router.currentRoute.value.path).toBe('/tokens')
    expect(wrapper.text()).toContain('Trusted Token Management')
    expect(wrapper.text()).not.toContain('Sign In to Control Panel')

    wrapper.unmount()
  })

  it('routes unauthenticated / to /login', async () => {
    stubFetch((url) => (url === '/api/v1/auth/session' ? unauthorizedResponse() : undefined))

    const wrapper = await mountApp('/')

    expect(router.currentRoute.value.path).toBe('/login')
    expect(wrapper.text()).toContain('Sign In to Control Panel')

    wrapper.unmount()
  })

  it('routes non-admin / to /tokens', async () => {
    stubMemberTokensFetch()

    const wrapper = await mountApp('/')

    expect(router.currentRoute.value.path).toBe('/tokens')
    expect(wrapper.text()).toContain('Trusted Token Management')

    wrapper.unmount()
  })

  it('routes admin / to /workers', async () => {
    stubWorkersFetch()

    const wrapper = await mountApp('/')

    expect(router.currentRoute.value.path).toBe('/workers')
    expect(wrapper.text()).toContain('Execution Node Control Panel')

    wrapper.unmount()
  })

  it('routes unknown paths to role home without falling back to /', async () => {
    stubFetch((url) => {
      if (url === '/api/v1/auth/session') return jsonResponse(memberSessionPayload)
      if (url === '/api/v1/tokens') return jsonResponse(defaultTokensPayload())
      if (url.startsWith('/api/v1/workers')) {
        throw new Error(`workers api should not be called for non-admin: ${url}`)
      }
    })

    const wrapper = await mountApp('/not-found')

    expect(router.currentRoute.value.path).toBe('/tokens')

    wrapper.unmount()
  })

  it('preserves worker query params in redirect on 401 without route sync clobbering', async () => {
    stubWorkersFetch({ workers: { ...workersPayload, total: 50, page: 2 } })

    const wrapper = await mountApp('/workers?status=offline&page=2')
    expect(router.currentRoute.value.fullPath).toBe('/workers?status=offline&page=2')

    await redirectToLogin()
    await flushPromises()

    expect(router.currentRoute.value.path).toBe('/login')
    expect(router.currentRoute.value.query.redirect).toBe('/workers?status=offline&page=2')

    wrapper.unmount()
  })

  it('navigates to clean /login on logout from filtered /workers route', async () => {
    stubWorkersFetch({
      extra: (url) => (url === '/api/v1/auth/logout' ? noContentResponse() : undefined),
    })

    const wrapper = await mountApp('/workers?status=offline')
    expect(router.currentRoute.value.fullPath).toBe('/workers?status=offline')

    await useAuthStore().logout()
    await router.replace('/login')
    await flushPromises()

    expect(router.currentRoute.value.path).toBe('/login')
    expect(router.currentRoute.value.query.redirect).toBeUndefined()

    wrapper.unmount()
  })
})
