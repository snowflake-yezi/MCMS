import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { MailHtmlPreview } from '../MailHtmlPreview'

it('blocks remote images in the sandbox until consent', async () => {
  render(<MailHtmlPreview html={'<img src="//cdn.example/pixel">'} />)
  const frame = () => screen.getByTitle('安全沙箱邮件正文')
  expect(frame()).toHaveAttribute('sandbox', '')
  expect(frame()).toHaveAttribute('srcdoc', expect.stringContaining('img-src data: cid:;'))
  await userEvent.click(screen.getByRole('button', { name: '显示远程图片' }))
  expect(frame()).toHaveAttribute('srcdoc', expect.stringContaining('img-src data: cid: https: http:;'))
})
it.each(['<p>Hello</p>', '<a href="https://example.org"><img src="cid:logo"></a>', '<img src="data:image/png;base64,YQ==">'])('omits consent for %s', html => {
  render(<MailHtmlPreview html={html} />)
  expect(screen.queryByRole('button')).not.toBeInTheDocument()
})
