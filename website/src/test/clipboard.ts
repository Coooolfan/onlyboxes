import { vi } from 'vitest'

export function mockClipboard(writeText = vi.fn().mockResolvedValue(undefined)) {
  const original = Object.getOwnPropertyDescriptor(navigator, 'clipboard')
  Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: { writeText },
  })
  return {
    writeText,
    restore() {
      if (original) {
        Object.defineProperty(navigator, 'clipboard', original)
      } else {
        Reflect.deleteProperty(navigator, 'clipboard')
      }
    },
  }
}
