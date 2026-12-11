import { useMemo, useState } from 'react'
import { hasRemoteImages } from '../lib/mailDraft'

export function buildSandboxedHtml(rawHtml: string, remote = false): string {
  const network = remote ? ' https: http:' : ''
  const policy = `default-src 'none'; script-src 'none'; img-src data: cid:${network}; style-src 'unsafe-inline'; font-src data:${network}; base-uri 'none'; form-action 'none'`
  return '<!doctype html><html><head><meta charset="utf-8"><meta name="referrer" content="no-referrer">' +
    `<meta http-equiv="Content-Security-Policy" content="${policy}">` +
    '<style>body{margin:0;padding:16px;background:white;font:14px/1.6 -apple-system,BlinkMacSystemFont,"PingFang SC","Microsoft YaHei UI",sans-serif;color:#1f2937}body:has(>[data-mcms-body]){padding:0}body>[data-mcms-body]{box-sizing:border-box;min-height:100vh}img{max-width:100%;height:auto}table{max-width:100%}pre{white-space:pre-wrap;word-break:break-word}</style>' +
    '</head><body>' + rawHtml + '</body></html>'
}

export function MailHtmlPreview({ html, compact = false, sanitized = true }: { html: string; compact?: boolean; sanitized?: boolean }) {
  const [allowedHtml, setAllowedHtml] = useState<string | null>(null)
  const [expanded, setExpanded] = useState(false)
  const remote = allowedHtml === html
  const externalImages = useMemo(() => hasRemoteImages(html), [html])
  return <>
    <div className="flex flex-wrap items-center justify-end gap-3 bg-zinc-50 px-4 py-2 text-xs text-zinc-600 dark:bg-zinc-900 dark:text-zinc-300">
      {!remote && externalImages && <><span>为保护隐私已拦截外部图片</span><button type="button" className="mr-auto font-semibold text-indigo-700 dark:text-indigo-300" onClick={() => setAllowedHtml(html)}>显示外部图片</button></>}
      <button type="button" aria-pressed={expanded} onClick={() => setExpanded(!expanded)}>{expanded ? '收起阅读区' : '展开阅读区'}</button>
    </div>
    <iframe title="安全沙箱邮件正文" sandbox={sanitized ? 'allow-popups allow-popups-to-escape-sandbox' : ''} referrerPolicy="no-referrer"
      srcDoc={buildSandboxedHtml(html, remote)} className={`block w-full border-0 bg-white ${expanded ? 'min-h-[800px] h-[92vh]' : compact ? 'h-64' : 'min-h-[600px] h-[68vh]'}`} />
  </>
}
