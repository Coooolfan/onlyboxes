import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { afterEach, describe, expect, it } from 'vitest'

import './testkit'
import { adminSessionPayload } from './testkit'
import UserMenu from '@/components/layout/UserMenu.vue'
import { useAuthStore } from '@/stores/auth'

describe('UserMenu', () => {
  afterEach(() => {
    document.body.innerHTML = ''
  })

  function mountUserMenu() {
    const pinia = createPinia()
    setActivePinia(pinia)
    useAuthStore().applySession(adminSessionPayload)
    return mount(UserMenu, {
      attachTo: document.body,
      global: { plugins: [pinia] },
    })
  }

  it('wires popovertarget and aria-controls to the popover id and toggles open/close on click', async () => {
    const wrapper = mountUserMenu()
    try {
      const trigger = wrapper.get('button.user-menu-trigger')
      const popover = wrapper.get('div.user-menu-popover')

      const menuId = popover.attributes('id')
      expect(menuId).toBeTruthy()
      expect(trigger.attributes('popovertarget')).toBe(menuId)
      expect(trigger.attributes('aria-controls')).toBe(menuId)
      expect(trigger.attributes('aria-expanded')).toBe('false')

      await trigger.trigger('click')
      await flushPromises()
      expect(trigger.attributes('aria-expanded')).toBe('true')

      await trigger.trigger('click')
      await flushPromises()
      expect(trigger.attributes('aria-expanded')).toBe('false')
    } finally {
      wrapper.unmount()
    }
  })

  it('dismisses the menu on outside click', async () => {
    const outside = document.createElement('button')
    document.body.appendChild(outside)

    const wrapper = mountUserMenu()
    try {
      const trigger = wrapper.get('button.user-menu-trigger')

      await trigger.trigger('click')
      await flushPromises()
      expect(trigger.attributes('aria-expanded')).toBe('true')

      outside.click()
      await flushPromises()
      expect(trigger.attributes('aria-expanded')).toBe('false')
    } finally {
      wrapper.unmount()
    }
  })

  it('closes the menu and emits event when a menu item is clicked', async () => {
    const wrapper = mountUserMenu()
    try {
      const trigger = wrapper.get('button.user-menu-trigger')
      await trigger.trigger('click')
      await flushPromises()
      expect(trigger.attributes('aria-expanded')).toBe('true')

      const apiKeysItem = wrapper
        .findAll('button[role="menuitem"]')
        .find((button) => button.text().includes('API Keys'))
      expect(apiKeysItem).toBeTruthy()

      await apiKeysItem!.trigger('click')
      await flushPromises()
      expect(trigger.attributes('aria-expanded')).toBe('false')
      expect(wrapper.emitted('apiKeys')).toHaveLength(1)
    } finally {
      wrapper.unmount()
    }
  })
})
