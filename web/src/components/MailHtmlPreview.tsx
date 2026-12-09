import { useState } from 'react'
import { hasRemoteImages } from '../lib/mailDraft'

export function buildSandboxedHtml(rawHtml: string, remote = false): string {
  return (
    '<!doctype html><html><head><meta charset="utf-8">' +
    `<meta http-equiv="Content-Security-Policy" content="default-src \'none\'; script-src 'none'; img-src data: cid:${remote ? ' https: http:' : ''}; style-src 'unsafe-inline'; base-uri \'none\'; form-action \'none\'">` +
    '<style>html,body{margin:0;padding:20px;font-family:-apple-system,BlinkMacSystemFont,"PingFang SC","Microsoft YaHei UI",sans-serif;font-size:14px;line-height:1.7;color:#18181b;background:#fff;word-break:break-word}img{max-width:100%;height:auto}a{color:#4f46e5}pre{white-space:pre-wrap}</style>' +
    '</head><body>' + rawHtml + '</body></html>'
  )
}

export function MailHtmlPreview({ html, compact = false }: { html: string; compact?: boolean }) {
  const [allowedHtml, setAllowedHtml] = useState<string | null>(null)
  const remote = allowedHtml === html
  return <>{!remote && (hasRemoteImages(html) || /<(?:img|picture|source)\b|url\(/i.test(html)) && <div className="flex items-center justify-between bg-zinc-100 px-4 py-2 text-xs text-zinc-700">
    为保护隐私已拦截外部图片<button type="button" className="font-semibold text-indigo-700" onClick={() => setAllowedHtml(html)}>显示外部图片</button>
  </div>}<iframe title="安全沙箱邮件正文" sandbox="" referrerPolicy="no-referrer"
    srcDoc={buildSandboxedHtml(html, remote)} className={`block w-full border-0 bg-white ${compact ? 'h-56' : 'h-[540px]'}`} /></>
}
