import { transferableAbortController } from 'node:util'
import type { ReactNode } from 'react'
import { screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Link } from 'react-router-dom'
import { expect, it, vi } from 'vitest'
import { App } from './App'
import { mockApi, renderConsole } from './test/renderConsole'

vi.mock('./pages/DashboardPage', () => { throw new Error('Chunk failed to load') })
vi.mock('./pages/MailWorkspacePage', () => ({ MailWorkspacePage: () => <h1>收件箱</h1> }))
vi.mock('./layouts/ConsoleLayout', () => ({
  ConsoleLayout: ({ children }: { children: ReactNode }) => <><Link to="/mail">打开邮件</Link>{children}</>,
}))

it('keeps navigation available after a chunk failure and recovers on pathname change', async () => {
  const log = vi.spyOn(console, 'error').mockImplementation(() => {})
  try {
    // The data router passes its signal to Node's native Request during navigation.
    vi.stubGlobal('AbortController', transferableAbortController().constructor)
    mockApi(() => ({ configured: true, user: { name: 'owner', admin: true, principalKey: 'owner', sessionKey: '' } }))
    renderConsole(<App />, '/overview')
    expect(await screen.findByRole('alert')).toHaveTextContent('页面加载失败')
    expect(screen.getByRole('button', { name: '重新加载' })).toBeEnabled()
    await userEvent.click(screen.getByRole('link', { name: '打开邮件' }))
    expect(await screen.findByRole('heading', { name: '收件箱' })).toBeVisible()
    expect(screen.queryByRole('alert')).toBeNull()
  } finally { log.mockRestore() }
})
