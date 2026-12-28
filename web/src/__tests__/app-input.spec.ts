import { mount } from '@vue/test-utils'
import { afterEach, describe, expect, it } from 'vitest'

import AppInput from '@/components/ui/AppInput.vue'

describe('AppInput', () => {
  afterEach(() => {
    document.body.innerHTML = ''
  })

  it('binds empty string instead of NaN or Infinity for number inputs', async () => {
    const wrapper = mount(AppInput, {
      props: {
        modelValue: Number.NaN,
        type: 'number',
      },
    })
    try {
      const input = wrapper.get('input').element as HTMLInputElement
      expect(input.value).toBe('')

      await wrapper.setProps({ modelValue: Number.POSITIVE_INFINITY })
      expect(input.value).toBe('')

      await wrapper.setProps({ modelValue: 42 })
      expect(input.value).toBe('42')
    } finally {
      wrapper.unmount()
    }
  })

  it('exposes focus() to focus the underlying input element', () => {
    const wrapper = mount(AppInput, {
      attachTo: document.body,
      props: {
        modelValue: '',
      },
    })
    try {
      const input = wrapper.get('input').element as HTMLInputElement
      expect(document.activeElement).not.toBe(input)

      ;(wrapper.vm as unknown as { focus: () => void }).focus()
      expect(document.activeElement).toBe(input)
    } finally {
      wrapper.unmount()
    }
  })
})
