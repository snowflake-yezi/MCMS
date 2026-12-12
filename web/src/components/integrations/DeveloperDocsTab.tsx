import type { ConnectionInfo } from '../../api/types'
import { shQuote } from './openApiCatalog'
import { useState } from 'react'
import { Download } from 'lucide-react'
import { Badge } from '../ui/Badge'
import { CopyButton } from '../ui/CopyButton'
import { CodeBlock, Pill, ReferenceList, Section } from './DocsUI'
import { EndpointExplorer } from './EndpointExplorer'
import { examples } from './openApiExamples'

const tile = 'min-w-0 space-y-2 rounded-lg border border-zinc-200/80 p-4 dark:border-white/[0.08]'
const headers = {
  'X-MCMS-Event': '事件类型，与请求体中的 event 对应',
  'X-MCMS-Delivery': '投递标识',
  'X-MCMS-Delivery-ID': '兼容请求头，与 X-MCMS-Delivery 值相同',
  'X-MCMS-Timestamp': '本次投递的 Unix 时间戳（秒）',
  'X-MCMS-Signature': 'sha256= 前缀与小写十六进制摘要',
}
const errors = {
  400: '修正输入参数或检查发件路由', 401: '检查 Bearer 密钥有效性', 403: '核对 Scope、域名和别名授权',
  404: '检查资源是否存在且可见', 409: '资源、幂等键或处理中请求冲突', 415: '使用 application/json',
  429: '检查速率、并发和发送配额，按 Retry-After 秒数退避', 500: '存储或回执持久化失败，先核对提交结果',
  502: '上游邮件服务失败，发信时核对逐收件人投递结果', 503: '依赖暂不可用，稍后重试读取',
}
const scopes = {
  'domains:read': '域名目录与 DNS', 'domains:write': '创建域名', 'mailboxes:read': '邮箱目录与用量',
  'mailboxes:write': '创建、设置、改密、别名与删除', 'messages:read': '收件检索、详情、导出与投递回执',
  'messages:send': '提交外发邮件与查询回执', 'webhooks:manage': '预留；订阅在管理端配置',
}

function WebhookGuide({ domain }: { domain: string }) {
  const mailbox = `ops@${domain}`
  const occurred_at = '2026-04-01T10:00:02Z'
  const received = { event: 'message.received', delivery_id: 'whd_123', occurred_at, data: {
    message_id: 'M1', sync_seq: 37, domain, mailbox, from: 'Alice <alice@example.net>', to: mailbox,
    subject: '工单', snippet: '请处理', has_attachments: false, received_at: '2026-04-01T10:00:00Z', attachments: [],
  } }
  const test = { event: 'mcms.test', delivery_id: 'whd_124', occurred_at, data: {
    message: 'MCMS Webhook 连通性与 HMAC-SHA256 签名测试事件', subscription_id: 'wh_001', subscription_name: '工单归档',
  } }
  return <Section title="Webhook 实时推送与验签">
    <div className="overflow-x-auto"><table className="w-full text-left">
      <thead><tr><th className="pb-2">请求头</th><th>含义</th></tr></thead><tbody>{Object.entries(headers).map(([header, detail]) => <tr key={header} className="border-t border-zinc-200/80 dark:border-white/[0.08]"><th scope="row" className="py-2 pr-3 font-mono">{header}</th><td>{detail}</td></tr>)}</tbody>
    </table></div>
    <CodeBlock label="签名输入" value={'sha256=HMAC_SHA256(secret, "{timestamp}." + rawBody)'} />
    <p>保留原始请求体字节，按 Python 或 Node.js 示例校验签名和时间戳后再解析 JSON。用已验签的 delivery_id 去重，持久化成功后返回 2xx。</p>
    <div className="grid gap-3 lg:grid-cols-2"><CodeBlock label="message.received" value={JSON.stringify(received, null, 2)} /><CodeBlock label="连通性测试 · mcms.test" value={JSON.stringify(test, null, 2)} /></div>
    <p>data.message_id 对应 MCMS 邮件 id；读取详情可取得用于 IMAP 的 messageId。收件通知最多投递 5 次，失败后依次等待 10 秒、1 分钟、5 分钟和 30 分钟。测试事件仅投递一次。可在 Webhook 页签手动重放。</p>
  </Section>
}

export default function DeveloperDocsTab({ origin, sampleDomain, connection, mxHost, loading, failed }: { origin: string; sampleDomain: string; connection?: ConnectionInfo; mxHost: string; loading: boolean; failed: boolean }) {
  const base = `${origin}/open/v1`
  const domain = sampleDomain || 'example.org'
  const imap = connection?.imap
  const snippets = examples(base, domain)
  const [language, setLanguage] = useState<keyof typeof snippets>('cURL')
  return <div className="min-w-0 space-y-5 text-xs leading-relaxed text-zinc-700 dark:text-zinc-300">
    <Section title="开放 API 开发者文档" action={<a href="/api/v1/admin/openapi.yaml?download=1" download className="inline-flex items-center gap-2 rounded-lg bg-indigo-600 px-3 py-2 font-medium text-white hover:bg-indigo-700"><Download size={14} />下载 OpenAPI 3.1 (YAML)</a>}>
      <div className="grid gap-3 lg:grid-cols-3">
        <div className={tile}><h3 className="font-semibold">Base URL</h3><div className="flex items-center gap-1"><code className="break-all">{base}</code><CopyButton iconOnly label="复制 Base URL" value={base} /></div></div>
        <div className={tile}><h3 className="font-semibold">认证方式</h3><code>Authorization: Bearer &lt;MCMS_API_KEY&gt;</code><p>按任务授予 Scope。allowedDomains 为空表示无域限制，否则仅授权完整域名，跨域别名同样受限。</p></div>
        <div className={tile}><h3 className="font-semibold">限流与幂等</h3><p>读 120/min 突发 30 · 写 30/min 突发 10。每实例按密钥分桶，X-RateLimit-Limit / X-RateLimit-Remaining 表示补充速率与剩余令牌。429 时遵循 Retry-After。</p><p>支持幂等的接口可用 Idempotency-Key 在 24h 内重放相同请求，响应带 X-Idempotency-Replayed: true。</p></div>
      </div>
      <CodeBlock label="GET /open/v1/openapi.yaml · Swagger / Postman / Apifox 导入" value={`curl -fsS -H "Authorization: Bearer $MCMS_API_KEY" ${shQuote(base + '/openapi.yaml')} -o mcms-openapi.yaml`} />
    </Section>
    <Section title="外部系统检索 + IMAP 导出联动">
      <div className="grid gap-3 lg:grid-cols-2">
        <div className={tile}><h3 className="font-semibold">模式 A · 纯 Open API（业务系统推荐）</h3><p>用 <code>GET /open/v1/messages</code> 检索，按结果的 mailboxId 与 id 调用 <code>GET /open/v1/messages/{'{mailbox}/{id}'}/raw</code> 下载 .eml。</p><p>持续导入用 <code>GET /open/v1/sync/messages</code>，批量摘要用 <code>GET /open/v1/export/messages</code>。一把密钥覆盖授权邮箱，无需逐个保存密码。</p></div>
        <div className={tile}><h3 className="font-semibold">模式 B · MCMS 检索 + 标准 IMAPS 导出</h3><p><code className="break-all">GET /open/v1/messages?q=…&amp;sender=…&amp;after=…&amp;before=…</code> 通过 PostgreSQL 中文分词与全文索引定位邮件，读取 RFC messageId。</p><p>用该邮箱密码登录并选择文件夹，执行 <code>UID SEARCH HEADER Message-ID "&lt;…&gt;"</code>，再取 RFC822 原文。HEADER 为子串匹配，需核对完整头值；无唯一匹配时使用 /raw。</p><p>从 IMAP 反查索引时，将完整头值 URL 编码后传给 <code>GET /open/v1/messages?messageId=…</code>。</p></div>
      </div>
      <div className="flex flex-wrap gap-2"><Badge variant="info">{loading ? '正在加载 IMAP 入口…' : failed ? '暂时无法读取 IMAP 入口' : imap ? `IMAP: ${imap.host}:${imap.port} (SSL/TLS)` : '未发布公网 IMAP 入口 — 如需开放请在 runtime.env 设置 MCMS_PUBLIC_IMAP_HOST 并放行 TCP 993'}</Badge><Badge>SMTP: 465 TLS / 587 STARTTLS</Badge><Badge>JMAP: connection.jmap.url</Badge></div>
      <p>服务器防火墙和安全组需放行 TCP 993 并配置匹配主机名的 TLS 证书。Python 示例从 /health 读取已发布的 IMAP 地址和端口。未发布时自动通过 /raw 下载。</p>
      <div className="flex flex-wrap gap-2">{(['cURL', 'Python', 'Node.js'] as const).map(lang => <Pill key={lang} active={language === lang} onClick={() => setLanguage(lang)}>{lang === 'Python' ? 'Python (搜索+IMAP联动)' : lang}</Pill>)}</div>
      <CodeBlock label={`${language} 接入示例`} value={snippets[language]} />
    </Section>
    <EndpointExplorer base={base} domain={domain} host={mxHost} connection={connection} />
    <WebhookGuide domain={domain} />
    <Section title="HTTP 错误与权限速查"><div className="grid gap-6 md:grid-cols-2"><div><h3 className="font-semibold">HTTP 状态码</h3><ReferenceList entries={errors} /></div><div><h3 className="font-semibold">API Key Scopes</h3><ReferenceList entries={scopes} /></div></div></Section>
  </div>
}
