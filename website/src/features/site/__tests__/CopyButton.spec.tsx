import { fireEvent, render } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { CopyButton } from '../CopyButton'

describe('CopyButton', () => {
  const originalClipboard = Object.getOwnPropertyDescriptor(navigator, 'clipboard')

  afterEach(() => {
    vi.restoreAllMocks()
    if (originalClipboard) {
      Object.defineProperty(navigator, 'clipboard', originalClipboard)
    } else {
      Reflect.deleteProperty(navigator, 'clipboard')
    }
  })

  it('does not schedule a reset timer if unmounted while clipboard write is pending', async () => {
    let resolveWrite!: () => void
    const writeText = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          resolveWrite = resolve
        }),
    )
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    })

    const setTimeoutSpy = vi.spyOn(window, 'setTimeout')
    const view = render(
      <CopyButton getText={() => 'hello'} ariaLabel="Copy command" className="btn" />,
    )

    fireEvent.click(view.getByRole('button', { name: 'Copy command' }))
    expect(writeText).toHaveBeenCalledWith('hello')

    view.unmount()
    resolveWrite()
    await Promise.resolve()
    await Promise.resolve()

    expect(setTimeoutSpy).not.toHaveBeenCalled()
  })
})
