import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { flushPromises } from '@vue/test-utils'

import router from '../router'
import {
  clickBodyButton,
  confirmDestructiveAction,
  defaultTokensPayload,
  findBodyButton,
  jsonResponse,
  memberSessionPayload,
  mountApp,
  noContentResponse,
  setInputValue,
  stubClipboard,
  stubFetch,
  unauthorizedResponse,
  waitForRoute,
} from './testkit'

describe('Tokens Page', () => {
  beforeEach(() => vi.restoreAllMocks())
  afterEach(() => vi.unstubAllGlobals())

  it('supports token CRUD on /tokens page', async () => {
    const writeText = stubClipboard()

    let tokens = defaultTokensPayload().items
    stubFetch((url, method) => {
      if (url === '/api/v1/auth/session') return jsonResponse(memberSessionPayload)
      if (url === '/api/v1/tokens' && method === 'GET') {
        return jsonResponse({ items: tokens, total: tokens.length })
      }
      if (url === '/api/v1/tokens' && method === 'POST') {
        tokens = [
          ...tokens,
          {
            id: 'tok-2',
            name: 'ci-staging',
            token_masked: 'obx_****new2',
            created_at: '2026-02-16T10:01:00Z',
            updated_at: '2026-02-16T10:01:00Z',
          },
        ]
        return jsonResponse({
          id: 'tok-2',
          name: 'ci-staging',
          token: 'obx_plaintext_once',
          token_masked: 'obx_****new2',
          created_at: '2026-02-16T10:01:00Z',
          updated_at: '2026-02-16T10:01:00Z',
        })
      }
      if (url === '/api/v1/tokens/tok-1' && method === 'DELETE') {
        tokens = tokens.filter((item) => item.id !== 'tok-1')
        return noContentResponse()
      }
    })

    const wrapper = await mountApp('/tokens')
    try {
      await waitForRoute('/tokens', 30)
      const newTokenBtn = wrapper.findAll('button').find((button) => button.text() === 'New Token')
      expect(newTokenBtn).toBeTruthy()
      await newTokenBtn?.trigger('click')
      await flushPromises()

      const nameInput = document.body.querySelector<HTMLInputElement>('.token-modal input')
      expect(nameInput).toBeTruthy()
      await setInputValue(nameInput!, 'ci-staging')

      expect(findBodyButton('Create Token').disabled).toBe(false)
      await clickBodyButton('Create Token')

      expect(document.body.textContent ?? '').toContain('obx_plaintext_once')
      expect(document.body.textContent ?? '').toContain('claude code')
      expect(document.body.textContent ?? '').toContain('http header')
      expect(document.body.textContent ?? '').toContain('mcp json')

      await clickBodyButton((t) => t.includes('http header'))
      const httpHeaderValue = document.body.querySelector('.token-usage-value')?.textContent ?? ''
      expect(httpHeaderValue).toContain('Authorization: Bearer obx_plaintext_once')
      expect(httpHeaderValue).not.toContain('X-Onlyboxes-Token')

      await clickBodyButton((t) => t.includes('mcp json'))
      const mcpJSONValue = document.body.querySelector('.token-usage-value')?.textContent ?? ''
      expect(mcpJSONValue).toContain('"Authorization": "Bearer obx_plaintext_once"')
      expect(mcpJSONValue).not.toContain('X-Onlyboxes-Token')

      await clickBodyButton((t) => t.includes('claude code'))
      await clickBodyButton('Copy')
      expect(writeText).toHaveBeenCalledTimes(1)
      const copiedClaudeCommand = String(writeText.mock.calls[0]?.[0] ?? '')
      expect(copiedClaudeCommand).toContain('claude mcp add --transport http onlyboxes')
      expect(copiedClaudeCommand).toContain('Authorization: Bearer obx_plaintext_once')
      expect(copiedClaudeCommand).not.toContain('X-Onlyboxes-Token')

      await clickBodyButton('Done')

      expect(wrapper.text()).toContain('ci-staging')
      expect(wrapper.text()).toContain('ci-prod')

      const deleteBtn = wrapper.find('.token-panel .token-actions button')
      expect(deleteBtn.exists()).toBe(true)
      await deleteBtn.trigger('click')
      await confirmDestructiveAction()

      expect(wrapper.text()).not.toContain('ci-prod')
      expect(wrapper.text()).toContain('ci-staging')
    } finally {
      wrapper.unmount()
    }
  })

  it('returns to login when tokens refresh receives 401', async () => {
    let forceUnauthorized = false
    stubFetch((url) => {
      if (url === '/api/v1/auth/session') return jsonResponse(memberSessionPayload)
      if (url === '/api/v1/tokens') {
        return forceUnauthorized ? unauthorizedResponse() : jsonResponse(defaultTokensPayload())
      }
    })

    const wrapper = await mountApp('/tokens')
    try {
      await waitForRoute('/tokens', 30)
      forceUnauthorized = true
      const refreshBtn = wrapper.find('button[aria-label="Refresh"]')
      expect(refreshBtn.exists()).toBe(true)
      await refreshBtn.trigger('click')
      await flushPromises()
      await flushPromises()
      await waitForRoute('/login', 40)
      expect(router.currentRoute.value.path).toBe('/login')
    } finally {
      wrapper.unmount()
    }
  })
})
