import { fireEvent, render, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { WebsiteApp } from '../../../app/WebsiteApp'

function renderRoutes(initialEntry: string) {
  return render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <WebsiteApp />
    </MemoryRouter>,
  )
}

function mockClipboard(writeText: ReturnType<typeof vi.fn>) {
  const originalClipboard = Object.getOwnPropertyDescriptor(navigator, 'clipboard')
  Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: { writeText },
  })

  return () => {
    if (originalClipboard) {
      Object.defineProperty(navigator, 'clipboard', originalClipboard)
    } else {
      Reflect.deleteProperty(navigator, 'clipboard')
    }
  }
}

describe('community menu', () => {
  it('opens community actions on the homepage and copies the QQ group number', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    const restoreClipboard = mockClipboard(writeText)

    try {
      const view = renderRoutes('/')

      fireEvent.click(await view.findByRole('button', { name: 'Community' }))

      expect(view.getByRole('link', { name: /Discord/ })).toHaveAttribute('href', 'https://discord.gg/9SHVn5WkAw')
      expect(view.getByRole('link', { name: 'Join the QQ group' })).toHaveAttribute('href', 'https://qm.qq.com/q/CdFn5zRvgY')
      expect(view.getByRole('img', { name: 'QQ group QR code' })).toHaveAttribute('src', '/community/qq-group-qr.jpg')
      expect(view.getByText('1141980470')).toBeInTheDocument()

      fireEvent.click(view.getByRole('button', { name: 'Copy QQ group number' }))

      await waitFor(() => expect(writeText).toHaveBeenCalledWith('1141980470'))
      expect(await view.findByText('Copied')).toBeInTheDocument()

      fireEvent.keyDown(document, { key: 'Escape' })
      expect(view.queryByRole('link', { name: /Discord/ })).not.toBeInTheDocument()
    } finally {
      restoreClipboard()
    }
  })

  it('uses localized community labels in the zh-CN docs header', async () => {
    const view = renderRoutes('/zh-CN/docs/quick-start')

    fireEvent.click(await view.findByRole('button', { name: '社区' }))

    expect(view.getByText('加入 Discord 服务器')).toBeInTheDocument()
    expect(view.getByRole('link', { name: '加入 QQ 群' })).toHaveAttribute('href', 'https://qm.qq.com/q/CdFn5zRvgY')
    expect(view.getByRole('button', { name: '复制 QQ 群号' })).toBeInTheDocument()
    expect(view.getByRole('img', { name: 'QQ 群二维码' })).toBeInTheDocument()
    expect(view.getByText('使用 QQ 扫码加入')).toBeInTheDocument()
    expect(view.getByText('1141980470')).toBeInTheDocument()
  })
})
