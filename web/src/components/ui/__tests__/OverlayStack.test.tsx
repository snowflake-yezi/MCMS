import { useState } from 'react'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { Drawer } from '../Drawer'
import { ConfirmDialog } from '../Modal'

it.each([false, true])('portals out of transformed ancestors and closes only the top dialog per Escape (initial confirm=%s)', async initialConfirm => {
  function Editor() {
    const [open, setOpen] = useState(true)
    const [confirm, setConfirm] = useState(initialConfirm)
    return <div style={{ transform: 'translateY(1px)' }}>
      <Drawer open={open} title="编辑" onClose={() => setOpen(false)}>
        <button onClick={() => setConfirm(true)}>删除</button>
        <ConfirmDialog open={confirm} onClose={() => setConfirm(false)} title="确认删除" description="删除？" onConfirm={() => {}} />
      </Drawer>
    </div>
  }
  const { container } = render(<Editor />)
  if (!initialConfirm) await userEvent.click(screen.getByText('删除'))
  expect(screen.getAllByRole('dialog')).toHaveLength(2)
  expect(container.querySelector('[role=dialog]')).toBeNull()
  for (const dialog of screen.getAllByRole('dialog')) expect(dialog.parentElement?.parentElement).toBe(document.body)
  const layer = (name: string) => Number(screen.getByRole('dialog', { name }).parentElement?.style.zIndex)
  expect(layer('确认删除')).toBeGreaterThan(layer('编辑'))
  await userEvent.keyboard('{Escape}')
  expect(screen.getByRole('dialog')).toHaveAccessibleName('编辑')
  await userEvent.keyboard('{Escape}')
  expect(screen.queryByRole('dialog')).toBeNull()
})
