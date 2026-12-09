import { useState, type FormEvent } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  BookOpen,
  CheckCircle2,
  KeyRound,
  Plus,
  RefreshCw,
  RotateCcw,
  Send,
  ShieldCheck,
  Terminal,
  Trash2,
  Webhook,
} from 'lucide-react'
import { api } from '../api/client'
import { useAPIKeys, useDomains, useWebhookDeliveries, useWebhooks } from '../api/queries'
import type { APIKeyItem, CreatedAPIKey, WebhookDelivery, WebhookSubscription } from '../api/types'
import { Badge } from '../components/ui/Badge'
import { Button } from '../components/ui/Button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '../components/ui/Card'
import { CopyButton } from '../components/ui/CopyButton'
import { Drawer } from '../components/ui/Drawer'
import { EmptyState, Skeleton } from '../components/ui/EmptyState'
import { ConfirmDialog, Modal } from '../components/ui/Modal'
import { PageHeader } from '../components/ui/PageHeader'
import { useToast } from '../components/ui/Toast'
import { cn } from '../lib/cn'
import { formatFullDateTime, formatRelativeTime } from '../lib/format'

type IntegrationTab = 'keys' | 'webhooks' | 'docs'

const scopeMeta: Record<string, { label: string; desc: string }> = {
  'mailboxes:write': { label: '远程建号 / 管别名', desc: '创建邮箱、改密、管别名与删除邮箱' },
  'mailboxes:read': { label: '读取邮箱目录', desc: '查询邮箱列表、用量与别名信息' },
  'messages:send': { label: '发送邮件', desc: '使用授权邮箱或启用的别名发信并查询投递状态' },
  'messages:read': { label: '检索与导入邮件', desc: '跨邮箱搜信、读详情、增量游标同步与 JSONL 导出' },
  'domains:read': { label: '读取域名与 DNS', desc: '列出托管域名及 DNS 体检结果' },
  'domains:write': { label: '接入新域名', desc: '远程新增托管域名并生成 DKIM' },
  'webhooks:manage': { label: '管理 Webhook', desc: '预留用于外部自动化管理订阅' },
}

const deliveryBadge: Record<string, { label: string; variant: 'success' | 'warning' | 'danger' | 'neutral' | 'info' }> = {
  succeeded: { label: '投递成功', variant: 'success' },
  delivering: { label: '投递中', variant: 'info' },
  retrying: { label: '退避重试中', variant: 'warning' },
  pending: { label: '等待推送', variant: 'neutral' },
  failed: { label: '投递失败', variant: 'danger' },
}

function CreateAPIKeyModal({
  open,
  onClose,
  username,
  domains,
  onCreated,
}: {
  open: boolean
  onClose: () => void
  username: string
  domains: string[]
  onCreated: (created: CreatedAPIKey) => void
}) {
  const client = useQueryClient()
  const toast = useToast()
  const [name, setName] = useState('')
  const [scopes, setScopes] = useState<string[]>([
    'mailboxes:read',
    'mailboxes:write',
    'messages:read',
  ])
  const [allowedDomains, setAllowedDomains] = useState<string[]>([])
  const [error, setError] = useState('')

  const create = useMutation({
    mutationFn: () =>
      api<{ key: CreatedAPIKey }>('/api/v1/admin/api-keys', 'POST', {
        name: name.trim(),
        scopes,
        allowedDomains,
      }),
    onSuccess: async (res) => {
      await client.invalidateQueries({ queryKey: ['integrations', username, 'api-keys'] })
      onCreated(res.key)
      onClose()
      toast.success('API 密钥已签发', '请妥善保存一次性完整明文密钥')
    },
    onError: (err) => setError(err instanceof Error ? err.message : '创建失败'),
  })

  function toggleScope(sc: string) {
    setScopes((prev) => (prev.includes(sc) ? prev.filter((x) => x !== sc) : [...prev, sc]))
  }

  function toggleDomain(dom: string) {
    setAllowedDomains((prev) =>
      prev.includes(dom) ? prev.filter((x) => x !== dom) : [...prev, dom],
    )
  }

  function submit(e: FormEvent) {
    e.preventDefault()
    if (!name.trim() || scopes.length === 0) return
    setError('')
    create.mutate()
  }

  return (
    <Modal
      open={open}
      onClose={onClose}
      title="签发第三方 API 密钥"
      description="用于外部业务系统远程调用 /open/v1/* 创建账号、检索或批量导入邮件。"
      size="md"
      footer={
        <>
          <Button variant="outline" size="sm" onClick={onClose} disabled={create.isPending}>
            取消
          </Button>
          <Button
            type="submit"
            form="create-apikey-form"
            size="sm"
            loading={create.isPending}
            disabled={!name.trim() || scopes.length === 0}
          >
            签发密钥
          </Button>
        </>
      }
    >
      <form id="create-apikey-form" onSubmit={submit} className="space-y-4">
        <div>
          <label className="mb-1.5 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
            密钥名称（用途标识）
          </label>
          <input
            type="text"
            required
            autoFocus
            maxLength={80}
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="例如：CRM 同步服务 / 自动化建号脚本"
            className="h-9 w-full rounded-lg border border-zinc-200 bg-white px-3 text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
          />
        </div>

        <div>
          <label className="mb-2 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
            权限范围（Scopes）
          </label>
          <div className="grid gap-2 sm:grid-cols-2">
            {Object.entries(scopeMeta).map(([id, meta]) => {
              const checked = scopes.includes(id)
              return (
                <label
                  key={id}
                  className={cn(
                    'flex cursor-pointer items-start gap-2.5 rounded-lg border p-2.5 text-xs transition-colors',
                    checked
                      ? 'border-indigo-500/60 bg-indigo-50/50 dark:border-indigo-500/40 dark:bg-indigo-500/10'
                      : 'border-zinc-200 hover:bg-zinc-50 dark:border-white/[0.08] dark:hover:bg-white/[0.035]',
                  )}
                >
                  <input
                    type="checkbox"
                    checked={checked}
                    onChange={() => toggleScope(id)}
                    className="mt-0.5 rounded border-zinc-300 text-indigo-600 focus:ring-indigo-500"
                  />
                  <div className="min-w-0">
                    <p className="font-semibold text-zinc-900 dark:text-zinc-100">{meta.label}</p>
                    <p className="font-mono text-[10px] text-indigo-600 dark:text-indigo-400">{id}</p>
                    <p className="mt-0.5 text-[11px] text-zinc-500 dark:text-zinc-400">{meta.desc}</p>
                  </div>
                </label>
              )
            })}
          </div>
        </div>

        {domains.length > 0 && (
          <div>
            <label className="mb-1.5 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
              限制可访问域名（不选则默认允许全部域名）
            </label>
            <div className="flex flex-wrap gap-1.5">
              {domains.map((dom) => {
                const active = allowedDomains.includes(dom)
                return (
                  <button
                    key={dom}
                    type="button"
                    onClick={() => toggleDomain(dom)}
                    className={cn(
                      'h-7 rounded-md border px-2.5 font-mono text-[11px] transition-colors cursor-pointer',
                      active
                        ? 'border-indigo-500 bg-indigo-600 text-white'
                        : 'border-zinc-200 bg-white text-zinc-600 hover:bg-zinc-50 dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-300 dark:hover:bg-white/[0.06]',
                    )}
                  >
                    {dom}
                  </button>
                )
              })}
            </div>
          </div>
        )}

        {error && (
          <div className="rounded-lg border border-rose-200 bg-rose-50 px-3 py-2 text-xs text-rose-700 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-300">
            {error}
          </div>
        )}
      </form>
    </Modal>
  )
}

function WebhookDrawer({
  open,
  editing,
  domains,
  username,
  onClose,
  onSecretRevealed,
}: {
  open: boolean
  editing: WebhookSubscription | null
  domains: string[]
  username: string
  onClose: () => void
  onSecretRevealed: (sub: WebhookSubscription) => void
}) {
  const client = useQueryClient()
  const toast = useToast()
  const [name, setName] = useState(editing?.name || '')
  const [targetUrl, setTargetUrl] = useState(editing?.targetUrl || '')
  const [secret, setSecret] = useState('')
  const [filterDomains, setFilterDomains] = useState(editing?.filterDomains.join(', ') || '')
  const [filterMailboxes, setFilterMailboxes] = useState(editing?.filterMailboxes.join(', ') || '')
  const [filterSender, setFilterSender] = useState(editing?.filterSender || '')
  const [filterSubject, setFilterSubject] = useState(editing?.filterSubject || '')
  const [includeBody, setIncludeBody] = useState(editing ? editing.includeBody : true)
  const [allowPrivate, setAllowPrivate] = useState(editing ? !!editing.allowPrivate : false)
  const [error, setError] = useState('')

  const save = useMutation({
    mutationFn: () => {
      const payload = {
        name: name.trim(),
        targetUrl: targetUrl.trim(),
        secret: secret.trim(),
        events: ['message.received'],
        filterDomains: filterDomains
          .split(/[,\s]+/)
          .map((s) => s.trim())
          .filter(Boolean),
        filterMailboxes: filterMailboxes
          .split(/[,\s]+/)
          .map((s) => s.trim())
          .filter(Boolean),
        filterSender: filterSender.trim(),
        filterSubject: filterSubject.trim(),
        includeBody,
        allowPrivate,
      }
      if (editing) {
        return api<{ webhook: WebhookSubscription }>(
          `/api/v1/admin/webhooks/${encodeURIComponent(editing.id)}`,
          'PATCH',
          payload,
        )
      }
      return api<{ webhook: WebhookSubscription }>('/api/v1/admin/webhooks', 'POST', payload)
    },
    onSuccess: async (res) => {
      await client.invalidateQueries({ queryKey: ['integrations', username, 'webhooks'] })
      toast.success(editing ? 'Webhook 订阅已更新' : 'Webhook 订阅已创建')
      if (res.webhook.secret) {
        onSecretRevealed(res.webhook)
      }
      onClose()
    },
    onError: (err) => setError(err instanceof Error ? err.message : '保存失败'),
  })

  return (
    <Drawer
      open={open}
      onClose={onClose}
      width="lg"
      title={editing ? '编辑 Webhook 订阅' : '新建 Webhook 实时推送'}
      description="每当匹配规则的新邮件到达时，MCMS 会自动向目标地址推送带 HMAC-SHA256 签名的结构化 JSON，失败支持指数退避重试。"
      footer={
        <>
          <Button variant="outline" size="sm" onClick={onClose} disabled={save.isPending}>
            取消
          </Button>
          <Button
            type="submit"
            form="webhook-form"
            size="sm"
            loading={save.isPending}
            disabled={!name.trim() || !targetUrl.trim()}
          >
            {editing ? '保存更改' : '创建订阅'}
          </Button>
        </>
      }
    >
      <form
        id="webhook-form"
        onSubmit={(e) => {
          e.preventDefault()
          setError('')
          save.mutate()
        }}
        className="space-y-4"
      >
        <div>
          <label className="mb-1.5 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
            订阅名称
          </label>
          <input
            type="text"
            required
            autoFocus
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="例如：工单系统实时导入 / 验证码机器人"
            className="h-9 w-full rounded-lg border border-zinc-200 bg-white px-3 text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
          />
        </div>

        <div>
          <label className="mb-1.5 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
            第三方接收地址（Target URL）
          </label>
          <input
            type="url"
            required
            value={targetUrl}
            onChange={(e) => setTargetUrl(e.target.value)}
            placeholder="https://your-service.example.com/hooks/mcms-mail"
            className="h-9 w-full rounded-lg border border-zinc-200 bg-white px-3 font-mono text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
          />
        </div>

        <div>
          <label className="mb-1.5 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
            {editing
              ? '更新签名密钥（留空保持当前加密密钥不变）'
              : '签名密钥（HMAC-SHA256 Secret，留空自动生成）'}
          </label>
          <input
            type="text"
            value={secret}
            onChange={(e) => setSecret(e.target.value)}
            placeholder={
              editing
                ? `当前密钥：${editing.secretPreview || '已加密保存'}（留空不修改）`
                : '留空则自动生成 whsec_...'
            }
            className="h-9 w-full rounded-lg border border-zinc-200 bg-white px-3 font-mono text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
          />
        </div>

        <div className="space-y-3 rounded-xl border border-zinc-200/80 bg-zinc-50/70 p-4 dark:border-white/[0.08] dark:bg-white/[0.025]">
          <p className="text-xs font-semibold text-zinc-800 dark:text-zinc-200">
            推送过滤条件（全部留空则推送全站新邮件）
          </p>
          <div className="grid gap-3 sm:grid-cols-2">
            <div>
              <label className="mb-1 block text-[11px] font-medium text-zinc-600 dark:text-zinc-400">
                限定域名（逗号分隔）
              </label>
              <input
                type="text"
                value={filterDomains}
                onChange={(e) => setFilterDomains(e.target.value)}
                placeholder={domains[0] || 'example.org'}
                className="h-8 w-full rounded-lg border border-zinc-200 bg-white px-2.5 font-mono text-xs dark:border-white/[0.1] dark:bg-[#101219]"
              />
            </div>
            <div>
              <label className="mb-1 block text-[11px] font-medium text-zinc-600 dark:text-zinc-400">
                限定邮箱（逗号分隔）
              </label>
              <input
                type="text"
                value={filterMailboxes}
                onChange={(e) => setFilterMailboxes(e.target.value)}
                placeholder="support@example.org"
                className="h-8 w-full rounded-lg border border-zinc-200 bg-white px-2.5 font-mono text-xs dark:border-white/[0.1] dark:bg-[#101219]"
              />
            </div>
            <div>
              <label className="mb-1 block text-[11px] font-medium text-zinc-600 dark:text-zinc-400">
                发件人包含关键词
              </label>
              <input
                type="text"
                value={filterSender}
                onChange={(e) => setFilterSender(e.target.value)}
                placeholder="例如 github.com"
                className="h-8 w-full rounded-lg border border-zinc-200 bg-white px-2.5 text-xs dark:border-white/[0.1] dark:bg-[#101219]"
              />
            </div>
            <div>
              <label className="mb-1 block text-[11px] font-medium text-zinc-600 dark:text-zinc-400">
                主题包含关键词
              </label>
              <input
                type="text"
                value={filterSubject}
                onChange={(e) => setFilterSubject(e.target.value)}
                placeholder="例如 验证码 / 发票"
                className="h-8 w-full rounded-lg border border-zinc-200 bg-white px-2.5 text-xs dark:border-white/[0.1] dark:bg-[#101219]"
              />
            </div>
          </div>

          <label className="flex cursor-pointer items-center gap-2 pt-1 text-xs text-zinc-700 dark:text-zinc-300">
            <input
              type="checkbox"
              checked={includeBody}
              onChange={(e) => setIncludeBody(e.target.checked)}
              className="rounded border-zinc-300 text-indigo-600"
            />
            <span>载荷中包含纯文本正文（<code className="font-mono">data.text_body</code>，最大 64 KB）</span>
          </label>

          <label className="flex cursor-pointer items-start gap-2 pt-1 text-xs text-zinc-700 dark:text-zinc-300">
            <input
              type="checkbox"
              checked={allowPrivate}
              onChange={(e) => setAllowPrivate(e.target.checked)}
              className="mt-0.5 rounded border-zinc-300 text-indigo-600"
            />
            <span>
              允许推送至内网/本地地址（默认拒绝私有网络、回环及云元数据 IP 以防 SSRF，仅受信任内网启用）
            </span>
          </label>
        </div>

        {error && (
          <div className="rounded-lg border border-rose-200 bg-rose-50 px-3 py-2 text-xs text-rose-700 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-300">
            {error}
          </div>
        )}
      </form>
    </Drawer>
  )
}

function DeveloperDocsTab({ origin, sampleDomain }: { origin: string; sampleDomain: string }) {
  const [lang, setLang] = useState<'curl' | 'python' | 'node'>('curl')
  const dom = sampleDomain || 'example.org'

  const snippets = {
    curl: `# 1. 远程创建邮箱账号（支持 Idempotency-Key 幂等与自动生成强密码）
curl -X POST "${origin}/open/v1/mailboxes" \\
  -H "Authorization: Bearer $MCMS_API_KEY" \\
  -H "Idempotency-Key: create-alice-20261129-001" \\
  -H "Content-Type: application/json" \\
  -d '{
    "domain": "${dom}",
    "localPart": "alice",
    "autoGeneratePassword": true,
    "aliases": [{ "localPart": "hi", "description": "对外联系别名" }]
  }'

# 2. 全局跨邮箱按主题/正文检索邮件
curl "${origin}/open/v1/messages?q=验证码&domain=${dom}&limit=20" \\
  -H "Authorization: Bearer $MCMS_API_KEY"

# 3. 游标增量导入第三方系统（断点续传，不漏信）
curl "${origin}/open/v1/sync/messages?cursor=0&limit=100" \\
  -H "Authorization: Bearer $MCMS_API_KEY"

# 4. 流式导出 JSONL 批量导入数据仓库
curl -o messages.jsonl "${origin}/open/v1/export/messages?domain=${dom}&limit=1000" \\
  -H "Authorization: Bearer $MCMS_API_KEY"

# 5. 使用授权邮箱发信；重试时保持相同的幂等键和请求正文
curl -X POST "${origin}/open/v1/messages/send" \\
  -H "Authorization: Bearer $MCMS_API_KEY" \\
  -H "Idempotency-Key: send-alice-001" \\
  -H "Content-Type: application/json" \\
  -d '{"fromMailbox":"alice@${dom}","to":["recipient@example.net"],"subject":"Hello","text":"Hello from MCMS"}'`,

    python: `import hashlib, hmac, os, requests

BASE = "${origin}"
HEADERS = {"Authorization": "Bearer " + os.environ["MCMS_API_KEY"]}

# 1. 远程创建邮箱账号
resp = requests.post(
    f"{BASE}/open/v1/mailboxes",
    headers={**HEADERS, "Idempotency-Key": "reg-alice-001"},
    json={"domain": "${dom}", "localPart": "alice", "autoGeneratePassword": True},
    timeout=15,
)
print(resp.json())  # 返回 mailbox.address, password, connection(IMAP/SMTP/JMAP)

# 2. 增量拉取邮件导入第三方数据库
cursor = 0
while True:
    page = requests.get(f"{BASE}/open/v1/sync/messages", headers=HEADERS, params={"cursor": cursor, "limit": 100}).json()
    for msg in page["items"]:
        print(msg["syncSeq"], msg["address"], msg["subject"])
    cursor = page["nextCursor"]
    if not page["hasMore"]:
        break

# 3. 验证 MCMS Webhook HMAC-SHA256 签名
def verify_webhook(secret: str, timestamp: str, raw_body: bytes, signature: str) -> bool:
    expected = "sha256=" + hmac.new(secret.encode(), f"{timestamp}.".encode() + raw_body, hashlib.sha256).hexdigest()
    return hmac.compare_digest(expected, signature)`,

    node: `import crypto from "node:crypto";

const BASE = "${origin}";
const headers = { Authorization: "Bearer " + process.env.MCMS_API_KEY, "Content-Type": "application/json" };

// 1. 远程创建邮箱账号
const created = await fetch(\`\${BASE}/open/v1/mailboxes\`, {
  method: "POST",
  headers: { ...headers, "Idempotency-Key": "reg-alice-001" },
  body: JSON.stringify({ domain: "${dom}", localPart: "alice", autoGeneratePassword: true }),
}).then((r) => r.json());
console.log(created);

// 2. 游标增量同步邮件导入第三方
const page = await fetch(\`\${BASE}/open/v1/sync/messages?cursor=0&limit=100\`, { headers }).then((r) => r.json());
console.log("同步条数:", page.items.length, "下次游标:", page.nextCursor);

// 3. 校验 Webhook HMAC-SHA256 签名
export function verifySignature(secret, timestamp, rawBody, signature) {
  const expected = "sha256=" + crypto.createHmac("sha256", secret).update(\`\${timestamp}.\`).update(rawBody).digest("hex");
  return crypto.timingSafeEqual(Buffer.from(expected), Buffer.from(signature));
}`,
  }

  const endpoints = [
    ['GET', '/open/v1/health', '任意有效密钥', '查看连接与授权信息'],
    ['GET', '/open/v1/domains', 'domains:read', '列出授权域名'],
    ['POST', '/open/v1/domains', 'domains:write', '创建域名'],
    ['GET', '/open/v1/domains/{id}/dns', 'domains:read', '查看 DNS 记录'],
    ['GET', '/open/v1/mailboxes', 'mailboxes:read', '列出授权邮箱'],
    ['PATCH', '/open/v1/mailboxes/{address}/settings', 'mailboxes:write', '更新配额与备注'],
    ['GET', '/open/v1/messages/{mailbox}/{id}/attachments/{part}', 'messages:read', '下载附件'],
    ['POST', '/open/v1/messages/send', 'messages:send', '使用域名路由或默认中继发信'],
    ['GET', '/open/v1/sent', 'messages:send / messages:read', '列出授权邮箱的投递记录'],
    ['GET', '/open/v1/sent/{id}', 'messages:send / messages:read', '按记录 ID 查询投递状态'],
    ['POST', '/open/v1/mailboxes', 'mailboxes:write', '远程创建邮箱账号（支持幂等键、自动生成密码、附带别名）'],
    ['PATCH', '/open/v1/mailboxes/{address}/password', 'mailboxes:write', '远程重置指定邮箱密码'],
    ['PUT', '/open/v1/mailboxes/{address}/aliases', 'mailboxes:write', '远程配置或启停邮箱别名 / 掩码地址'],
    ['DELETE', '/open/v1/mailboxes/{address}', 'mailboxes:write', '远程删除邮箱账号'],
    ['GET', '/open/v1/messages', 'messages:read', '跨邮箱按正文/主题/发件人/域名全局检索'],
    ['GET', '/open/v1/messages/{mailbox}/{id}', 'messages:read', '读取邮件完整结构化详情（文本/HTML/附件元信息）'],
    ['GET', '/open/v1/messages/{mailbox}/{id}/raw', 'messages:read', '下载原始 .eml 邮件源码'],
    ['GET', '/open/v1/sync/messages?cursor=0', 'messages:read', '单调递增游标增量同步，供第三方定时导入'],
    ['GET', '/open/v1/export/messages', 'messages:read', '流式 JSONL 批量导出邮件数据'],
  ]

  return (
    <div className="space-y-5">
      <Card>
        <CardHeader>
          <div>
            <CardTitle>快速接入代码示例</CardTitle>
            <CardDescription>
              调用 <code className="font-mono">/open/v1/*</code> 前，把 API Key 设置在运行示例的环境变量{' '}
              <code className="font-mono">MCMS_API_KEY</code> 中。POST 可带 Idempotency-Key。24 小时内相同请求可重放，自动生成的密码只返回一次。
              请求路径或正文字节不同会返回 409；正在处理时返回 409 和 Retry-After: 2。
              X-RateLimit-Limit 表示每分钟的补充速率，X-RateLimit-Remaining 表示当前剩余令牌。
              读写额度独立，超过额度时按 429 响应的 Retry-After 秒数等待。
            </CardDescription>
          </div>
          <div className="inline-flex rounded-lg border border-zinc-200 bg-zinc-100 p-0.5 text-xs dark:border-white/[0.1] dark:bg-white/[0.06]">
            {(['curl', 'python', 'node'] as const).map((item) => (
              <button
                key={item}
                type="button"
                onClick={() => setLang(item)}
                className={cn(
                  'rounded-md px-2.5 py-1 font-mono text-[11px] font-medium transition-colors cursor-pointer',
                  lang === item
                    ? 'bg-white text-zinc-900 shadow-2xs dark:bg-zinc-700 dark:text-white'
                    : 'text-zinc-500 dark:text-zinc-400',
                )}
              >
                {item === 'curl' ? 'cURL' : item === 'python' ? 'Python' : 'Node.js'}
              </button>
            ))}
          </div>
        </CardHeader>
        <CardContent className="relative">
          <div className="absolute top-7 right-7">
            <CopyButton
              value={snippets[lang]}
              toastLabel="示例代码"
              className="bg-zinc-800 text-zinc-200 hover:bg-zinc-700 hover:text-white border-zinc-700"
            />
          </div>
          <pre className="overflow-x-auto rounded-xl bg-[#0a0c12] border border-white/[0.08] p-4 font-mono text-xs leading-relaxed text-zinc-200">
            <code>{snippets[lang]}</code>
          </pre>
        </CardContent>
      </Card>

      <Card className="overflow-hidden">
        <CardHeader>
          <div>
            <CardTitle>开放接口端点清单（Open API v1）</CardTitle>
            <CardDescription>覆盖远程建号、域名查询、全文搜信与第三方邮件数据导入</CardDescription>
          </div>
        </CardHeader>
        <div className="overflow-x-auto">
          <table className="w-full text-left text-xs">
            <thead className="border-b border-zinc-200 bg-zinc-50/70 text-[11px] font-semibold text-zinc-500 dark:border-white/[0.08] dark:bg-white/[0.02] dark:text-zinc-400">
              <tr>
                <th className="w-20 px-4 py-2.5">方法</th>
                <th className="px-4 py-2.5">路径</th>
                <th className="px-4 py-2.5">所需 Scope</th>
                <th className="px-4 py-2.5">说明</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-zinc-100 dark:divide-white/[0.06]">
              {endpoints.map(([method, path, scope, desc]) => (
                <tr key={`${method}:${path}`} className="hover:bg-zinc-50/60 dark:hover:bg-white/[0.06]/30">
                  <td className="px-4 py-2.5">
                    <Badge
                      variant={
                        method === 'GET'
                          ? 'info'
                          : method === 'POST'
                            ? 'success'
                            : method === 'DELETE'
                              ? 'danger'
                              : 'warning'
                      }
                      className="font-mono text-[10px]"
                    >
                      {method}
                    </Badge>
                  </td>
                  <td className="px-4 py-2.5 font-mono text-[11px] font-medium text-zinc-900 dark:text-zinc-100">
                    {path}
                  </td>
                  <td className="px-4 py-2.5 font-mono text-[11px] text-indigo-600 dark:text-indigo-400">
                    {scope}
                  </td>
                  <td className="px-4 py-2.5 text-zinc-600 dark:text-zinc-300">{desc}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </Card>
    </div>
  )
}

export function IntegrationsPage({ username }: { username: string }) {
  const client = useQueryClient()
  const toast = useToast()
  const [tab, setTab] = useState<IntegrationTab>('keys')
  const [createKeyOpen, setCreateKeyOpen] = useState(false)
  const [revealedKey, setRevealedKey] = useState<CreatedAPIKey | null>(null)
  const [deleteKeyTarget, setDeleteKeyTarget] = useState<APIKeyItem | null>(null)

  const [webhookDrawerOpen, setWebhookDrawerOpen] = useState(false)
  const [editingWebhook, setEditingWebhook] = useState<WebhookSubscription | null>(null)
  const [revealedWebhookSecret, setRevealedWebhookSecret] = useState<WebhookSubscription | null>(null)
  const [deleteWebhookTarget, setDeleteWebhookTarget] = useState<WebhookSubscription | null>(null)

  const keysQuery = useAPIKeys(username, true)
  const webhooksQuery = useWebhooks(username, true)
  const deliveriesQuery = useWebhookDeliveries(username, '', tab === 'webhooks')
  const domainsQuery = useDomains(username, true)

  const domainNames = (domainsQuery.data?.domains ?? []).map((d) => d.name)
  const keys = keysQuery.data?.keys ?? []
  const webhooks = webhooksQuery.data?.webhooks ?? []
  const deliveries = deliveriesQuery.data?.deliveries ?? []

  const toggleKey = useMutation({
    mutationFn: ({ id, enabled }: { id: string; enabled: boolean }) =>
      api(`/api/v1/admin/api-keys/${encodeURIComponent(id)}`, 'PATCH', { enabled }),
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ['integrations', username, 'api-keys'] })
      toast.success('密钥状态已更新')
    },
    onError: (err) => toast.error('操作失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  const deleteKey = useMutation({
    mutationFn: (id: string) => api(`/api/v1/admin/api-keys/${encodeURIComponent(id)}`, 'DELETE'),
    onSuccess: async () => {
      setDeleteKeyTarget(null)
      await client.invalidateQueries({ queryKey: ['integrations', username, 'api-keys'] })
      toast.success('API 密钥已吊销删除')
    },
    onError: (err) => toast.error('删除失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  const toggleWebhook = useMutation({
    mutationFn: ({ id, enabled }: { id: string; enabled: boolean }) =>
      api(`/api/v1/admin/webhooks/${encodeURIComponent(id)}`, 'PATCH', { enabled }),
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ['integrations', username, 'webhooks'] })
      toast.success('Webhook 状态已更新')
    },
    onError: (err) => toast.error('更新状态失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  const deleteWebhook = useMutation({
    mutationFn: (id: string) => api(`/api/v1/admin/webhooks/${encodeURIComponent(id)}`, 'DELETE'),
    onSuccess: async () => {
      setDeleteWebhookTarget(null)
      await Promise.all([
        client.invalidateQueries({ queryKey: ['integrations', username, 'webhooks'] }),
        client.invalidateQueries({ queryKey: ['integrations', username, 'deliveries'] }),
      ])
      toast.success('Webhook 订阅已删除')
    },
  })

  const rotateWebhookSecret = useMutation({
    mutationFn: (id: string) =>
      api<{ webhook: WebhookSubscription }>(
        `/api/v1/admin/webhooks/${encodeURIComponent(id)}/rotate-secret`,
        'POST',
        {},
      ),
    onSuccess: async (res) => {
      await client.invalidateQueries({ queryKey: ['integrations', username, 'webhooks'] })
      setRevealedWebhookSecret(res.webhook)
      toast.success('Webhook 签名密钥已轮换', '请及时更新接收端的验签密钥')
    },
    onError: (err) => toast.error('轮换密钥失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  const testWebhook = useMutation({
    mutationFn: (id: string) =>
      api<{ delivery: WebhookDelivery }>(`/api/v1/admin/webhooks/${encodeURIComponent(id)}/test`, 'POST', {}),
    onSuccess: async (res) => {
      await client.invalidateQueries({ queryKey: ['integrations', username, 'deliveries'] })
      const d = res.delivery
      if (d.status === 'succeeded') {
        toast.success('测试事件推送成功', `HTTP ${d.lastHttpStatus} · 耗时 ${d.lastDurationMs} ms`)
      } else {
        toast.error(
          '测试推送返回失败',
          `HTTP ${d.lastHttpStatus || '连接失败'} · ${d.lastResponse || '请检查目标地址'}`,
        )
      }
    },
    onError: (err) => toast.error('测试发送异常', err instanceof Error ? err.message : '请稍后重试'),
  })

  const replayDelivery = useMutation({
    mutationFn: (id: string) =>
      api<{ delivery: WebhookDelivery }>(
        `/api/v1/admin/webhook-deliveries/${encodeURIComponent(id)}/replay`,
        'POST',
        {},
      ),
    onSuccess: async (res) => {
      await client.invalidateQueries({ queryKey: ['integrations', username, 'deliveries'] })
      if (res.delivery.status === 'succeeded') {
        toast.success('重放推送成功', `HTTP ${res.delivery.lastHttpStatus}`)
      } else {
        toast.error('重放仍未成功', `HTTP ${res.delivery.lastHttpStatus || '连接错误'}`)
      }
    },
    onError: (err) => toast.error('重放请求失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  return (
    <div className="animate-mcms-fade-up space-y-5">
      <PageHeader
        title="开放平台与第三方集成"
        description="通过 Scoped API Key 远程创建账号与增量拉取邮件，通过 HMAC 签名 Webhook 将新邮件实时导入外部业务系统。"
        actions={
          <>
            {tab === 'keys' && (
              <Button size="sm" onClick={() => setCreateKeyOpen(true)}>
                <Plus className="h-3.5 w-3.5" />
                签发 API 密钥
              </Button>
            )}
            {tab === 'webhooks' && (
              <Button
                size="sm"
                onClick={() => {
                  setEditingWebhook(null)
                  setWebhookDrawerOpen(true)
                }}
              >
                <Plus className="h-3.5 w-3.5" />
                新建 Webhook
              </Button>
            )}
          </>
        }
      />

      {/* Tabs */}
      <div className="flex gap-1 border-b border-zinc-200 dark:border-white/[0.08]">
        {(
          [
            ['keys', `API 密钥 (${keys.length})`, KeyRound],
            ['webhooks', `Webhook 实时推送 (${webhooks.length})`, Webhook],
            ['docs', '开发者文档与示例', BookOpen],
          ] as const
        ).map(([id, label, Icon]) => (
          <button
            key={id}
            type="button"
            onClick={() => setTab(id)}
            className={cn(
              'relative inline-flex items-center gap-1.5 px-3.5 py-2.5 text-xs font-semibold transition-colors cursor-pointer',
              tab === id
                ? 'text-indigo-600 after:absolute after:inset-x-0 after:bottom-0 after:h-0.5 after:bg-indigo-600 dark:text-indigo-400 dark:after:bg-indigo-400'
                : 'text-zinc-500 hover:text-zinc-800 dark:text-zinc-400 dark:hover:text-zinc-200',
            )}
          >
            <Icon className="h-3.5 w-3.5" />
            {label}
          </button>
        ))}
      </div>

      {/* TAB 1: API KEYS */}
      {tab === 'keys' && (
        <Card className="overflow-hidden">
          {keysQuery.isPending ? (
            <div className="space-y-2.5 p-5">
              <Skeleton className="h-12 w-full" />
              <Skeleton className="h-12 w-full" />
            </div>
          ) : keys.length === 0 ? (
            <EmptyState
              icon={<KeyRound className="h-5 w-5" />}
              title="尚未签发第三方 API 密钥"
              description="签发密钥后，你的外部服务即可通过 /open/v1/mailboxes 远程建号，或通过 /open/v1/sync/messages 增量导入全部邮件。"
              action={
                <Button size="sm" onClick={() => setCreateKeyOpen(true)}>
                  <Plus className="h-3.5 w-3.5" />
                  签发第一个密钥
                </Button>
              }
            />
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full min-w-[760px] text-left text-xs">
                <thead className="border-b border-zinc-200/80 bg-zinc-50/50 text-[11px] font-semibold text-zinc-500 uppercase dark:border-white/[0.08] dark:bg-white/[0.02] dark:text-zinc-400">
                  <tr>
                    <th className="px-5 py-3">名称 / 前缀</th>
                    <th className="px-4 py-3">权限 Scopes</th>
                    <th className="px-4 py-3">域名范围</th>
                    <th className="px-4 py-3">最近使用</th>
                    <th className="px-4 py-3">状态</th>
                    <th className="px-5 py-3 text-right">操作</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-zinc-100 dark:divide-white/[0.06]">
                  {keys.map((k) => (
                    <tr key={k.id} className="hover:bg-zinc-50/70 dark:hover:bg-white/[0.06]/30">
                      <td className="px-5 py-3">
                        <p className="font-semibold text-zinc-900 dark:text-zinc-100">{k.name}</p>
                        <code className="font-mono text-[11px] text-zinc-500">
                          {k.keyPrefix}••••••••
                        </code>
                      </td>
                      <td className="px-4 py-3">
                        <div className="flex flex-wrap gap-1">
                          {k.scopes.map((sc) => (
                            <Badge key={sc} variant="info" className="font-mono text-[10px]">
                              {sc}
                            </Badge>
                          ))}
                        </div>
                      </td>
                      <td className="px-4 py-3">
                        {k.allowedDomains.length === 0 ? (
                          <span className="text-zinc-500">全部域名</span>
                        ) : (
                          <div className="flex flex-wrap gap-1">
                            {k.allowedDomains.map((d) => (
                              <span
                                key={d}
                                className="rounded bg-zinc-100 px-1.5 py-0.5 font-mono text-[10px] dark:bg-white/[0.06]"
                              >
                                {d}
                              </span>
                            ))}
                          </div>
                        )}
                      </td>
                      <td className="px-4 py-3 text-zinc-500 tabular-nums dark:text-zinc-400">
                        {k.lastUsedAt ? formatRelativeTime(k.lastUsedAt) : '尚未使用'}
                      </td>
                      <td className="px-4 py-3">
                        <Badge variant={k.enabled ? 'success' : 'warning'} dot>
                          {k.enabled ? '启用' : '已停用'}
                        </Badge>
                      </td>
                      <td className="px-5 py-3 text-right">
                        <div className="inline-flex items-center gap-1.5">
                          <Button
                            variant="outline"
                            size="xs"
                            disabled={toggleKey.isPending}
                            onClick={() => toggleKey.mutate({ id: k.id, enabled: !k.enabled })}
                          >
                            {k.enabled ? '停用' : '启用'}
                          </Button>
                          <Button
                            variant="ghost"
                            size="icon"
                            onClick={() => setDeleteKeyTarget(k)}
                            aria-label="吊销密钥"
                            className="text-zinc-400 hover:text-rose-600"
                          >
                            <Trash2 className="h-3.5 w-3.5" />
                          </Button>
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Card>
      )}

      {/* TAB 2: WEBHOOKS & DELIVERIES */}
      {tab === 'webhooks' && (
        <div className="space-y-6">
          <Card className="overflow-hidden">
            <CardHeader>
              <div>
                <CardTitle>实时事件订阅（Inbound Mail Push）</CardTitle>
                <CardDescription>
                  新邮件入站索引后毫秒级触发 HTTP POST，自动附带 <code className="font-mono">X-MCMS-Signature</code> 签名并支持 5 次指数退避重试
                </CardDescription>
              </div>
            </CardHeader>
            {webhooksQuery.isPending ? (
              <div className="p-5">
                <Skeleton className="h-16 w-full" />
              </div>
            ) : webhooks.length === 0 ? (
              <EmptyState
                icon={<Webhook className="h-5 w-5" />}
                title="尚未配置 Webhook 推送"
                description="配置第三方回调 URL 后，指定域名或邮箱收到新邮件时将自动把结构化邮件内容推送到你的业务系统。"
                action={
                  <Button
                    size="sm"
                    onClick={() => {
                      setEditingWebhook(null)
                      setWebhookDrawerOpen(true)
                    }}
                  >
                    <Plus className="h-3.5 w-3.5" />
                    新建 Webhook 订阅
                  </Button>
                }
              />
            ) : (
              <div className="divide-y divide-zinc-100 dark:divide-white/[0.06]">
                {webhooks.map((wh) => (
                  <div
                    key={wh.id}
                    className="flex flex-wrap items-start justify-between gap-4 px-5 py-4"
                  >
                    <div className="min-w-0 flex-1 space-y-1.5">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-sm font-semibold text-zinc-900 dark:text-white">
                          {wh.name}
                        </span>
                        <Badge variant={wh.enabled ? 'success' : 'warning'} dot>
                          {wh.enabled ? '运行中' : '已暂停'}
                        </Badge>
                        {wh.includeBody && <Badge variant="violet">含纯文本正文</Badge>}
                        {wh.allowPrivate && <Badge variant="warning">允许内网目标</Badge>}
                      </div>
                      <p className="truncate font-mono text-xs text-indigo-600 dark:text-indigo-400">
                        {wh.targetUrl}
                      </p>
                      <div className="flex flex-wrap items-center gap-2 text-[11px] text-zinc-500 dark:text-zinc-400">
                        <span className="inline-flex items-center gap-1">
                          <ShieldCheck className="h-3 w-3 text-emerald-500" />
                          Secret: <code className="font-mono">{wh.secretPreview || 'whsec_••••'}</code>
                        </span>
                        {wh.filterDomains.length > 0 && (
                          <span>域名: {wh.filterDomains.join(', ')}</span>
                        )}
                        {wh.filterMailboxes.length > 0 && (
                          <span>邮箱: {wh.filterMailboxes.join(', ')}</span>
                        )}
                        {wh.filterSender && <span>发件人含「{wh.filterSender}」</span>}
                        {wh.filterSubject && <span>主题含「{wh.filterSubject}」</span>}
                      </div>
                    </div>
                    <div className="flex flex-wrap items-center gap-1.5">
                      <Button
                        variant="outline"
                        size="xs"
                        loading={testWebhook.isPending}
                        onClick={() => testWebhook.mutate(wh.id)}
                      >
                        <Send className="h-3 w-3" />
                        测试推送
                      </Button>
                      <Button
                        variant="outline"
                        size="xs"
                        loading={rotateWebhookSecret.isPending}
                        onClick={() => rotateWebhookSecret.mutate(wh.id)}
                      >
                        <KeyRound className="h-3 w-3" />
                        轮换密钥
                      </Button>
                      <Button
                        variant="outline"
                        size="xs"
                        onClick={() => {
                          setEditingWebhook(wh)
                          setWebhookDrawerOpen(true)
                        }}
                      >
                        编辑
                      </Button>
                      <Button
                        variant="outline"
                        size="xs"
                        onClick={() => toggleWebhook.mutate({ id: wh.id, enabled: !wh.enabled })}
                      >
                        {wh.enabled ? '暂停' : '启用'}
                      </Button>
                      <Button
                        variant="ghost"
                        size="icon"
                        onClick={() => setDeleteWebhookTarget(wh)}
                        aria-label="删除订阅"
                        className="text-zinc-400 hover:text-rose-600"
                      >
                        <Trash2 className="h-3.5 w-3.5" />
                      </Button>
                    </div>
                  </div>
                ))}
              </div>
            )}
          </Card>

          {/* Delivery Logs */}
          <Card className="overflow-hidden">
            <CardHeader>
              <div>
                <CardTitle>近期推送记录与重放</CardTitle>
                <CardDescription>保留最近 50 条 Webhook 投递日志，失败可一键手工重放</CardDescription>
              </div>
              <Button
                variant="outline"
                size="xs"
                loading={deliveriesQuery.isFetching}
                onClick={() => void deliveriesQuery.refetch()}
              >
                <RefreshCw className="h-3 w-3" />
                刷新日志
              </Button>
            </CardHeader>
            {deliveries.length === 0 ? (
              <div className="p-8 text-center text-xs text-zinc-400">
                暂无推送记录，点击上方订阅的「测试推送」即可立即验证连通性。
              </div>
            ) : (
              <div className="overflow-x-auto">
                <table className="w-full min-w-[780px] text-left text-xs">
                  <thead className="border-b border-zinc-200/80 bg-zinc-50/50 text-[11px] font-semibold text-zinc-500 dark:border-white/[0.08] dark:bg-white/[0.02] dark:text-zinc-400">
                    <tr>
                      <th className="px-4 py-2.5">时间 / 事件</th>
                      <th className="px-4 py-2.5">订阅目标</th>
                      <th className="px-4 py-2.5">状态</th>
                      <th className="px-4 py-2.5">HTTP / 耗时</th>
                      <th className="px-4 py-2.5">响应摘要</th>
                      <th className="px-4 py-2.5 text-right">操作</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-zinc-100 dark:divide-white/[0.06]">
                    {deliveries.map((d) => {
                      const badge = deliveryBadge[d.status] ?? deliveryBadge.pending
                      return (
                        <tr key={d.id} className="hover:bg-zinc-50/60 dark:hover:bg-white/[0.06]/30">
                          <td className="px-4 py-2.5">
                            <p className="font-mono text-[11px] font-semibold text-zinc-900 dark:text-zinc-100">
                              {d.eventType}
                            </p>
                            <p className="text-[10px] text-zinc-400 tabular-nums">
                              {formatFullDateTime(d.createdAt)}
                            </p>
                          </td>
                          <td className="px-4 py-2.5">
                            <p className="font-medium text-zinc-800 dark:text-zinc-200">
                              {d.subscriptionName}
                            </p>
                            <p className="max-w-xs truncate font-mono text-[10px] text-zinc-400">
                              {d.mailboxId || d.targetUrl}
                            </p>
                          </td>
                          <td className="px-4 py-2.5">
                            <Badge variant={badge.variant} dot>
                              {badge.label} ({d.attempts}/{d.maxAttempts})
                            </Badge>
                          </td>
                          <td className="px-4 py-2.5 font-mono text-[11px] tabular-nums text-zinc-600 dark:text-zinc-300">
                            {d.lastHttpStatus ? `HTTP ${d.lastHttpStatus}` : 'ERR'} · {d.lastDurationMs}ms
                          </td>
                          <td className="px-4 py-2.5">
                            <code className="block max-w-xs truncate font-mono text-[10px] text-zinc-500">
                              {d.lastResponse || '—'}
                            </code>
                          </td>
                          <td className="px-4 py-2.5 text-right">
                            <Button
                              variant="outline"
                              size="xs"
                              loading={replayDelivery.isPending}
                              onClick={() => replayDelivery.mutate(d.id)}
                            >
                              <RotateCcw className="h-3 w-3" />
                              重放
                            </Button>
                          </td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </Card>
        </div>
      )}

      {/* TAB 3: DOCS */}
      {tab === 'docs' && (
        <DeveloperDocsTab origin={window.location.origin} sampleDomain={domainNames[0] || ''} />
      )}

      {/* Modals & Drawers */}
      <CreateAPIKeyModal
        key={String(createKeyOpen)}
        open={createKeyOpen}
        onClose={() => setCreateKeyOpen(false)}
        username={username}
        domains={domainNames}
        onCreated={(k) => setRevealedKey(k)}
      />

      {/* One-time Token Reveal Modal */}
      <Modal
        open={!!revealedKey}
        onClose={() => setRevealedKey(null)}
        title="API 密钥签发成功（仅展示这一次）"
        size="md"
        footer={
          <Button size="sm" onClick={() => setRevealedKey(null)}>
            我已安全保存
          </Button>
        }
      >
        {revealedKey && (
          <div className="space-y-4">
            <div className="flex items-start gap-2.5 rounded-lg border border-amber-200 bg-amber-50 p-3 text-xs text-amber-800 dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-300">
              <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" />
              <span>服务端仅保存此密钥的 SHA-256 摘要，关闭弹窗后将无法再次查看明文。</span>
            </div>
            <div className="flex items-center justify-between gap-2 rounded-xl border border-zinc-200 bg-zinc-950 px-3.5 py-3 text-emerald-400 dark:border-white/[0.1]">
              <code className="break-all font-mono text-xs">{revealedKey.token}</code>
              <CopyButton
                value={revealedKey.token}
                toastLabel="完整 API 密钥"
                className="shrink-0 bg-zinc-800 text-white hover:bg-zinc-700"
              />
            </div>
            <div className="rounded-lg border border-zinc-200 bg-zinc-50 p-3 text-[11px] dark:border-white/[0.08] dark:bg-[#101219]">
              <div className="mb-1.5 flex items-center justify-between font-semibold text-zinc-700 dark:text-zinc-300">
                <span className="inline-flex items-center gap-1">
                  <Terminal className="h-3.5 w-3.5" />
                  立即测试连通性
                </span>
                <CopyButton
                  value={`curl -H "Authorization: Bearer ${revealedKey.token}" "${window.location.origin}/open/v1/health"`}
                  toastLabel="测试命令"
                />
              </div>
              <code className="block break-all font-mono text-zinc-600 dark:text-zinc-400">
                curl -H &quot;Authorization: Bearer {revealedKey.token}&quot; &quot;{window.location.origin}/open/v1/health&quot;
              </code>
            </div>
          </div>
        )}
      </Modal>

      <WebhookDrawer
        key={`${webhookDrawerOpen}-${editingWebhook?.id || 'new'}`}
        open={webhookDrawerOpen}
        editing={editingWebhook}
        domains={domainNames}
        username={username}
        onSecretRevealed={(sub) => setRevealedWebhookSecret(sub)}
        onClose={() => {
          setWebhookDrawerOpen(false)
          setEditingWebhook(null)
        }}
      />

      <Modal
        open={!!revealedWebhookSecret}
        onClose={() => setRevealedWebhookSecret(null)}
        title="Webhook 签名密钥（仅展示这一次）"
        size="md"
        footer={
          <Button size="sm" onClick={() => setRevealedWebhookSecret(null)}>
            我已保存密钥
          </Button>
        }
      >
        {revealedWebhookSecret?.secret && (
          <div className="space-y-4">
            <div className="flex items-start gap-2.5 rounded-lg border border-amber-200 bg-amber-50 p-3 text-xs text-amber-800 dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-300">
              <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" />
              <span>
                密钥已使用 AES-256-GCM 加密存储，列表页仅展示脱敏预览。关闭窗口后如需重置请点击「轮换密钥」。
              </span>
            </div>
            <div className="flex items-center justify-between gap-2 rounded-xl border border-zinc-200 bg-zinc-950 px-3.5 py-3 text-emerald-400 dark:border-white/[0.1]">
              <code className="break-all font-mono text-xs">{revealedWebhookSecret.secret}</code>
              <CopyButton
                value={revealedWebhookSecret.secret}
                toastLabel="Webhook 签名密钥"
                className="shrink-0 bg-zinc-800 text-white hover:bg-zinc-700"
              />
            </div>
          </div>
        )}
      </Modal>

      <ConfirmDialog
        open={!!deleteKeyTarget}
        onClose={() => setDeleteKeyTarget(null)}
        onConfirm={() => deleteKeyTarget && deleteKey.mutate(deleteKeyTarget.id)}
        loading={deleteKey.isPending}
        danger
        title={`吊销并删除密钥「${deleteKeyTarget?.name}」？`}
        description="吊销后使用此密钥的所有第三方调用将立即返回 401 Unauthorized，无法恢复。"
        confirmLabel="确认吊销"
      />

      <ConfirmDialog
        open={!!deleteWebhookTarget}
        onClose={() => setDeleteWebhookTarget(null)}
        onConfirm={() => deleteWebhookTarget && deleteWebhook.mutate(deleteWebhookTarget.id)}
        loading={deleteWebhook.isPending}
        danger
        title={`删除 Webhook「${deleteWebhookTarget?.name}」？`}
        description="删除后将停止向该目标地址推送新邮件事件，关联历史投递记录也会一并清理。"
        confirmLabel="确认删除"
      />
    </div>
  )
}
