export function buildSandboxedHtml(rawHtml: string): string {
  return (
    '<!doctype html><html><head><meta charset="utf-8">' +
    '<meta http-equiv="Content-Security-Policy" content="default-src \'none\'; style-src \'unsafe-inline\'; base-uri \'none\'; form-action \'none\'">' +
    '<style>html,body{margin:0;padding:20px;font-family:-apple-system,BlinkMacSystemFont,"PingFang SC","Microsoft YaHei UI",sans-serif;font-size:14px;line-height:1.7;color:#18181b;background:#fff;word-break:break-word}img{max-width:100%;height:auto}a{color:#4f46e5}pre{white-space:pre-wrap}</style>' +
    '</head><body>' + rawHtml + '</body></html>'
  )
}

export function MailHtmlPreview({ html, compact = false }: { html: string; compact?: boolean }) {
  return <iframe title="安全沙箱邮件正文" sandbox="" referrerPolicy="no-referrer"
    srcDoc={buildSandboxedHtml(html)} className={`block w-full border-0 bg-white ${compact ? 'h-56' : 'h-[540px]'}`} />
}
