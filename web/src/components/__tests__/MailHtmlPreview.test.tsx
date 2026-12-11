import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { MailHtmlPreview } from '../MailHtmlPreview'

it('blocks remote images in the sandbox until consent', async () => {
  render(<MailHtmlPreview html={'<img src="//cdn.example/pixel">'} />)
  const frame = () => screen.getByTitle('安全沙箱邮件正文')
  expect(frame()).toHaveAttribute('sandbox', 'allow-popups allow-popups-to-escape-sandbox')
  expect(frame()).toHaveAttribute('srcdoc', expect.stringContaining('img-src data: cid:;'))
  await userEvent.click(screen.getByRole('button', { name: '显示外部图片' }))
  expect(frame()).toHaveAttribute('srcdoc', expect.stringContaining('img-src data: cid: https: http:;'))
})
it.each(['<p>Hello</p>', '<a href="https://example.org"><img src="cid:logo"></a>', '<img src="data:image/png;base64,YQ==">'])('omits consent for %s', html => {
  render(<MailHtmlPreview html={html} />)
  expect(screen.queryByRole('button', { name: '显示外部图片' })).not.toBeInTheDocument()
})
it('retains sanitized styles, links and embedded images and expands the reading area', async () => {
  const html = '<style>.mail{color:blue}</style><a href="https://example.org" target="_blank" rel="noopener noreferrer"><img class="mail" src="data:image/png;base64,YQ=="></a>'
  render(<MailHtmlPreview html={html} />)
  const frame = screen.getByTitle('安全沙箱邮件正文')
  expect(frame.getAttribute('srcdoc')).toContain(html)
  expect(frame.getAttribute('srcdoc')).toContain("script-src 'none'")
  expect(frame.getAttribute('srcdoc')).toContain("font-src data:;")
  await userEvent.click(screen.getByRole('button', { name: '展开阅读区' }))
  expect(frame).toHaveClass('h-[92vh]')
})
