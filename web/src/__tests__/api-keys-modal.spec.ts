import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import router from '../router'
import {
  clickBodyButton,
  confirmDestructiveAction,
  defaultAPIKeysPayload,
  defaultTokensPayload,
  jsonResponse,
  memberSessionPayload,
  mountApp,
  noContentResponse,
  openUserMenuItem,
  setInputValue,
  stubClipboard,
  stubFetch,
  unauthorizedResponse,
  waitForRoute,
} from './testkit'
import { useAPIKeysStore } from '@/stores/apiKeys'

describe('API Keys Modal', () => {
  beforeEach(() => vi.restoreAllMocks())
  afterEach(() => vi.unstubAllGlobals())

  it('supports api key create, copy, delete, and logout reset', async () => {
    const writeText = stubClipboard()

    let authenticated = true
    let apiKeys = defaultAPIKeysPayload().items
    stubFetch((url, method) => {
      if (url === '/api/v1/auth/logout') {
        authenticated = false
        return noContentResponse()
      }
      if (!authenticated) return unauthorizedResponse()
      if (url === '/api/v1/auth/session') return jsonResponse(memberSessionPayload)
      if (url === '/api/v1/tokens') return jsonResponse(defaultTokensPayload())
      if (url === '/api/v1/api-keys' && method === 'GET') {
        return jsonResponse({ items: apiKeys, total: apiKeys.length })
      }
      if (url === '/api/v1/api-keys' && method === 'POST') {
        apiKeys = [
          ...apiKeys,
          {
            id: 'apik-2',
            name: 'ci-staging',
            key_masked: 'obxk****new2',
            created_at: '2026-02-16T10:01:00Z',
            updated_at: '2026-02-16T10:01:00Z',
          },
        ]
        return jsonResponse({
          id: 'apik-2',
          name: 'ci-staging',
          key: 'obxk_plaintext_once',
          key_masked: 'obxk****new2',
          created_at: '2026-02-16T10:01:00Z',
          updated_at: '2026-02-16T10:01:00Z',
        })
      }
      if (url === '/api/v1/api-keys/apik-1' && method === 'DELETE') {
        apiKeys = apiKeys.filter((item) => item.id !== 'apik-1')
        return noContentResponse()
      }
    })

    const wrapper = await mountApp('/tokens')
    try {
      await waitForRoute('/tokens', 30)

      await openUserMenuItem(wrapper, 'API Keys')
      expect(document.body.textContent ?? '').toContain('ci-prod')

      await clickBodyButton('New API Key')
      const nameInput = document.body.querySelector<HTMLInputElement>('.api-keys-modal input')
      expect(nameInput).toBeTruthy()
      expect(document.activeElement).toBe(nameInput)
      await setInputValue(nameInput!, 'ci-staging')

      await clickBodyButton('Create API Key')
      expect(document.body.textContent ?? '').toContain('obxk_plaintext_once')

      await clickBodyButton('Copy Key')
      expect(writeText).toHaveBeenCalledWith('obxk_plaintext_once')

      await clickBodyButton('Close')
      await openUserMenuItem(wrapper, 'API Keys')
      expect(document.body.textContent ?? '').not.toContain('obxk_plaintext_once')
      expect(document.body.textContent ?? '').toContain('ci-staging')

      const deleteButton = document.body.querySelector('.api-key-actions button')
      expect(deleteButton).toBeTruthy()
      deleteButton?.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await confirmDestructiveAction()
      expect(document.body.textContent ?? '').not.toContain('ci-prod')

      await clickBodyButton('Close')
      await openUserMenuItem(wrapper, 'Logout')
      await waitForRoute('/login', 40)

      expect(router.currentRoute.value.path).toBe('/login')
      expect(useAPIKeysStore().items).toEqual([])
    } finally {
      wrapper.unmount()
    }
  })

  it('redirects to login when api key list returns 401', async () => {
    let forceUnauthorized = false
    stubFetch((url, method) => {
      if (url === '/api/v1/auth/session') return jsonResponse(memberSessionPayload)
      if (url === '/api/v1/tokens') return jsonResponse(defaultTokensPayload())
      if (url === '/api/v1/api-keys' && method === 'GET') {
        return forceUnauthorized ? unauthorizedResponse() : jsonResponse(defaultAPIKeysPayload())
      }
    })

    const wrapper = await mountApp('/tokens')
    try {
      await waitForRoute('/tokens', 30)

      await openUserMenuItem(wrapper, 'API Keys')
      await clickBodyButton('Close')

      forceUnauthorized = true
      await openUserMenuItem(wrapper, 'API Keys')
      await waitForRoute('/login', 40)

      expect(router.currentRoute.value.path).toBe('/login')
    } finally {
      wrapper.unmount()
    }
  })
})
