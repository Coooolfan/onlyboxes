import { fireEvent, render } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { mockClipboard } from '../../../test/clipboard'
import { CopyButton } from '../CopyButton'

describe('CopyButton', () => {
  let restoreClipboard: (() => void) | undefined

  afterEach(() => {
    vi.restoreAllMocks()
    restoreClipboard?.()
    restoreClipboard = undefined
  })

  it('does not schedule a reset timer if unmounted while clipboard write is pending', async () => {
    let resolveWrite!: () => void
    const clipboard = mockClipboard(
      vi.fn(
        () =>
          new Promise<void>((resolve) => {
            resolveWrite = resolve
          }),
      ),
    )
    restoreClipboard = clipboard.restore

    const setTimeoutSpy = vi.spyOn(window, 'setTimeout')
    const view = render(
      <CopyButton getText={() => 'hello'} ariaLabel="Copy command" className="btn" />,
    )

    fireEvent.click(view.getByRole('button', { name: 'Copy command' }))
    expect(clipboard.writeText).toHaveBeenCalledWith('hello')

    view.unmount()
    resolveWrite()
    await Promise.resolve()
    await Promise.resolve()

    expect(setTimeoutSpy).not.toHaveBeenCalled()
  })
})
