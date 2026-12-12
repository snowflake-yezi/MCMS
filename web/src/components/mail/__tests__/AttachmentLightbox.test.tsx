import { fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { StrictMode } from 'react'
import { expect, it, vi } from 'vitest'
import { AttachmentList } from '../AttachmentLightbox'
import { ConsoleLayout } from '../../../layouts/ConsoleLayout'
import { ThemeProvider } from '../../../lib/theme'
import { mockApi, renderConsole } from '../../../test/renderConsole'

const files = [
  { id: 'a/b', name: 'photo.png', type: 'image/png', size: 100 },
  { id: 'svg', name: 'drawing.svg', type: 'image/svg+xml', size: 200 },
  { id: 'pdf', name: 'report.pdf', type: 'application/pdf', size: 300 },
  { id: 'html', name: 'mail.html', type: 'text/html', size: 400 },
  { id: 'zip', name: 'file.zip', type: 'application/zip', size: 500 },
  { id: 'b', name: 'second.WEBP', type: 'application/octet-stream', size: 600 },
]
function setup(status = 200) {
  let id = 0
  const request = vi.fn((_path: string, _options: RequestInit) => Promise.resolve(new Response('image', { status })))
  vi.stubGlobal('fetch', request)
  vi.stubGlobal('URL', class extends URL {
    static createObjectURL = vi.fn(() => `blob:test-${++id}`)
    static revokeObjectURL = vi.fn()
  })
  const view = render(<StrictMode><AttachmentList files={files} base="/messages/one" query="?mailboxUid=uid" /></StrictMode>)
  const buttons = screen.getAllByRole('button', { name: '预览' })
  expect(buttons).toHaveLength(2)
  expect(screen.getAllByRole('link', { name: '下载' })).toHaveLength(files.length)
  expect(request).not.toHaveBeenCalled()
  return { request, buttons, view }
}

it('only previews on click, cycles raster files, and releases URLs on Escape', async () => {
  const { request, buttons } = setup()
  await userEvent.click(buttons[0])
  expect(screen.getByRole('dialog')).toHaveAttribute('aria-modal', 'true')
  expect(await screen.findByRole('img', { name: 'photo.png' })).toHaveAttribute('src', 'blob:test-1')
  expect(request).toHaveBeenCalledTimes(1)
  expect(request.mock.calls[0][0]).toBe('/messages/one/attachments/a%2Fb/preview?mailboxUid=uid')
  await userEvent.click(screen.getByRole('button', { name: '100%' }))
  expect(screen.getByRole('button', { name: '适应窗口' })).toBeVisible()
  await userEvent.keyboard('{ArrowLeft}')
  expect(await screen.findByAltText('second.WEBP')).toHaveAttribute('src', 'blob:test-2')
  expect(request.mock.calls[0][1].signal?.aborted).toBe(true)
  expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:test-1')
  await userEvent.keyboard('{ArrowRight}')
  expect(await screen.findByAltText('photo.png')).toHaveAttribute('src', 'blob:test-3')
  await userEvent.keyboard('{Escape}')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(buttons[0]).toHaveFocus()
  expect(URL.revokeObjectURL).toHaveBeenCalledTimes(3)
})

it('keeps the console palette behind a modal closed and handles Escape once', async () => {
  mockApi(url => url.pathname.endsWith('/preview') ? new Response(null, { status: 415 }) : { mailboxes: [] })
  renderConsole(<ThemeProvider>
    <ConsoleLayout user={{ name: 'owner', principalKey: 'owner', sessionKey: '', admin: false }} onLogout={vi.fn()}>
      <AttachmentList files={files} base="/messages/one" query="" />
    </ConsoleLayout>
  </ThemeProvider>)
  const preview = screen.getAllByRole('button', { name: '预览' })[0]
  await userEvent.click(preview)
  await userEvent.keyboard('{Control>}k{/Control}{Meta>}k{/Meta}')
  expect(screen.getByRole('dialog', { name: '附件预览' })).toBeVisible()
  expect(screen.queryByRole('dialog', { name: '快捷命令面板' })).toBeNull()
  await userEvent.keyboard('{Escape}')
  expect(screen.queryByRole('dialog')).toBeNull()
  await userEvent.keyboard('{Control>}k{/Control}')
  const palette = screen.getByRole('dialog', { name: '快捷命令面板' })
  // Simulate a second dialog being opened programmatically over the palette.
  fireEvent.click(preview)
  await userEvent.keyboard('{Escape}')
  expect(screen.getByRole('dialog')).toBe(palette)
  await userEvent.keyboard('{Escape}')
  expect(screen.queryByRole('dialog')).toBeNull()
})

it('releases the preview on reader unmount', async () => {
  const { buttons, view } = setup()
  await userEvent.click(buttons[1])
  await screen.findByAltText('second.WEBP')
  view.unmount()
  expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:test-1')
})

it.each([413, 415, 502])('offers the original download on HTTP %i', async status => {
  const { buttons } = setup(status)
  await userEvent.click(buttons[0])
  expect(await screen.findByRole('alert')).toBeVisible()
  expect(screen.getByRole('link', { name: '直接下载原文件' })).toHaveAttribute('href', '/messages/one/attachments/a%2Fb?mailboxUid=uid')
  expect(URL.createObjectURL).not.toHaveBeenCalled()
})
