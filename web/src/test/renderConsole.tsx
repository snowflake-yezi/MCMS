import { transferableAbortController } from 'node:util'
import type { ReactElement } from 'react'
import { render } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { onTestFinished, vi } from 'vitest'
import { ToastProvider } from '../components/ui/Toast'

export function renderConsole(element: ReactElement, path = '/mail') {
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: Infinity } } })
  // The data router uses Node's Request, which rejects jsdom's AbortSignal.
  vi.stubGlobal('AbortController', transferableAbortController().constructor)
  const router = createMemoryRouter([{ path: '/*', element }], { initialEntries: [path] })
  const view = render(<QueryClientProvider client={cache}><ToastProvider><RouterProvider router={router} /></ToastProvider></QueryClientProvider>)
  onTestFinished(() => { view.unmount(); router.dispose(); cache.clear() })
  return { ...view, router }
}

export function mockApi(handler: (url: URL, method: string, body: Record<string, unknown>) => unknown) {
  const request = vi.fn(handler)
  vi.stubGlobal('fetch', async (path: string, options: RequestInit) => {
    const result = await request(new URL(path, 'http://localhost'), options.method ?? 'GET', JSON.parse(String(options.body ?? '{}')))
    return result instanceof Response ? result : Response.json(result)
  })
  return request
}
