import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it } from 'vitest'

import './testkit'
import AppModal from '@/components/ui/AppModal.vue'

describe('AppModal', () => {
  afterEach(() => {
    document.body.innerHTML = ''
  })

  it('emits close on native dialog close event when non-persistent', async () => {
    const wrapper = mount(AppModal, {
      props: { title: 'Test Modal', open: true, persistent: false },
      slots: { default: '<p class="modal-body">Body</p>' },
    })
    try {
      await flushPromises()
      const dialog = document.body.querySelector<HTMLDialogElement>('dialog.ui-modal')
      expect(dialog).toBeTruthy()
      expect(dialog!.open).toBe(true)

      dialog!.close()
      dialog!.dispatchEvent(new Event('close'))
      await flushPromises()

      expect(wrapper.emitted('close')).toHaveLength(1)
    } finally {
      wrapper.unmount()
    }
  })

  it('re-opens dialog on native close event when persistent', async () => {
    const wrapper = mount(AppModal, {
      props: { title: 'Persistent Modal', open: true, persistent: true },
      slots: { default: '<p class="modal-body">Secret</p>' },
    })
    try {
      await flushPromises()
      const dialog = document.body.querySelector<HTMLDialogElement>('dialog.ui-modal')
      expect(dialog).toBeTruthy()
      expect(dialog!.open).toBe(true)

      dialog!.close()
      expect(dialog!.open).toBe(false)

      dialog!.dispatchEvent(new Event('close'))
      await flushPromises()

      expect(dialog!.open).toBe(true)
      expect(wrapper.emitted('close')).toBeUndefined()
    } finally {
      wrapper.unmount()
    }
  })

  it('does not close when dragging from inside content onto backdrop, but closes on direct backdrop click', async () => {
    const wrapper = mount(AppModal, {
      props: { title: 'One-Time Secret', open: true },
      slots: { default: '<p class="modal-body">Copy me</p>' },
    })
    try {
      await flushPromises()
      const dialog = document.body.querySelector<HTMLDialogElement>('dialog.ui-modal')
      const body = document.body.querySelector<HTMLElement>('.modal-body')
      expect(dialog && body).toBeTruthy()

      // Simulate mousedown/pointerdown inside content, then mouseup/click landing on backdrop
      body!.dispatchEvent(new Event('pointerdown', { bubbles: true }))
      dialog!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await flushPromises()
      expect(wrapper.emitted('close')).toBeUndefined()

      // Direct backdrop click: pointerdown + click both target the dialog backdrop
      dialog!.dispatchEvent(new Event('pointerdown', { bubbles: true }))
      dialog!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await flushPromises()
      expect(wrapper.emitted('close')).toHaveLength(1)
    } finally {
      wrapper.unmount()
    }
  })
})
