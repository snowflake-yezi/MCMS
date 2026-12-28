import type { ConnectionInfo } from '../../api/types'
// Request and response examples follow docs/openapi-open-v1.yaml. Path segments use
// directory/message IDs; RFC Message-ID is a query parameter, never a path ID.
export const categories = ['连接与规范', '域名与 DNS', '邮箱管理', '邮件搜索、同步与导出', '发信与投递记录'] as const
export interface Parameter {
  name: string
  location: 'path' | 'query' | 'header'
  type: string
  description: string
}
export interface Endpoint {
  method: 'GET' | 'POST' | 'PATCH' | 'PUT' | 'DELETE'
  path: string
  category: typeof categories[number]
  scope: string
  title: string
  note: string
  params: Parameter[]
  body?: object
  response: object | string
  statuses: number[]
  query?: string
}
const query = (name: string, description: string, type = 'string'): Parameter => ({ name, location: 'query', type, description })
const path = (name: string, description: string): Parameter => ({ name, location: 'path', type: 'string', description })
const idempotency: Parameter = { name: 'Idempotency-Key', location: 'header', type: 'string', description: '最多 128 字节，每项操作使用独立键。重试须保持请求体字节一致。' }
const domainFilter = query('domain', '限定授权域名')
const mailboxFilter = query('mailbox', '完整邮箱地址')
const addressPath = path('address', '目标邮箱的完整地址')
const messagePath = [path('mailbox', '搜索结果中的 mailboxId（完整地址）'), path('id', '同一结果中的 MCMS 邮件 id')]
const folder = query('folder', 'all（默认）、starred、inbox、archive、trash 或 junk')
const search = query('q', '全文检索词，最多 256 字符')
const limit = (range: string) => query('limit', range, 'integer')
const offset = query('offset', '非负偏移量，默认 0', 'integer')
const pageLimit = limit('1–100，默认 30')
const mutation = [200, 400, 401, 403, 404, 409, 415, 429, 502, 503]
const creation = [201, 400, 401, 403, 404, 409, 415, 429, 500, 502, 503]
const indexed = [200, 400, 401, 403, 404, 409, 429, 503]
const download = [200, 401, 403, 404, 409, 429, 502, 503]
export const createMailboxBody = (domain: string) => ({ domain, localPart: 'ops', quotaBytes: 1073741824, description: '工单收件箱', autoGeneratePassword: true })

export function catalog(domain: string, host: string, connection?: ConnectionInfo): Endpoint[] {
  const address = `ops@${domain}`
  const entry = { id: 'd1', name: domain, enabled: true, catchAll: '', defaultQuotaBytes: null, effectiveDefaultQuotaBytes: 1073741824, dkimCount: 1, mailboxCount: 1, health: 'unknown' }
  const mailbox = { id: address, domain, address, description: '工单收件箱', quotaBytes: 1073741824, aliases: [] }
  const summary = { total: 1, unread: 1, starred: 0, inbox: 1, inboxUnread: 1, archive: 0, junk: 0, trash: 0, usedBytes: 512, quotaBytes: mailbox.quotaBytes, mailboxCount: 1, aliasCount: 0 }
  const item = { id: 'M1', syncSeq: 37, mailboxId: address, address, subject: '工单', from: 'Alice <alice@example.net>', to: address, receivedAt: '2026-04-01T10:00:00Z', snippet: '请处理', unread: true, starred: false, hasAttachments: true, folderRoles: ['inbox'], messageId: '<abc@example.net>' }
  const receipt = { id: 'S1', mailboxId: address, subject: '工单更新', status: 'sent', deliveries: [{ target: 'smtp', recipients: ['it@example.net'], status: 'sent', error: '', sentAt: item.receivedAt }] }
  const [service, domains, boxes, messages, sent] = categories
  const key = '任意有效密钥'
  const receipts = 'messages:send 或 messages:read'
  return [
    { method: 'GET', path: '/health', category: service, scope: key, title: '查看服务与密钥权限', note: '核对 scopes、可见域名与公网连接。connection 仅公布显式配置的服务。', params: [], response: { ok: true, keyId: 'key_1', keyName: 'archive', scopes: ['messages:read'], allowedDomains: [domain], mxHost: host, connection }, statuses: [200, 401, 429, 503] },
    { method: 'GET', path: '/openapi.yaml', category: service, scope: key, title: '下载 OpenAPI 3.1 规范', note: '使用 Bearer 密钥获取当前实例的 YAML 规范，可导入 API 客户端。', params: [query('download', '设为 1 时以附件下载')], query: 'download=1', response: 'application/yaml\n\nopenapi: 3.1.0\ninfo:\n  title: MCMS Open API\n  version: 1.0.0', statuses: [200, 401, 429, 503] },
    { method: 'GET', path: '/domains', category: domains, scope: 'domains:read', title: '列出授权域名', note: 'defaultQuotaBytes 为 null 表示继承默认配额。', params: [], response: { domains: [entry] }, statuses: [200, 401, 403, 429, 502, 503] },
    { method: 'POST', path: '/domains', category: domains, scope: 'domains:write', title: '接入新域名', note: '提交新域名后用返回的 id 检查 DNS。目标域须在密钥授权范围内。', params: [idempotency], body: { name: domain }, response: { domain: { ...entry, mailboxCount: 0 } }, statuses: creation },
    { method: 'GET', path: '/domains/{id}/dns', category: domains, scope: 'domains:read', title: '查看 DNS 记录与检查结果', note: '默认读取记录，按需刷新公网 DNS 检查。', params: [path('id', '域名 ID 或完整域名'), query('check', 'true 刷新公网 DNS 检查', 'boolean')], query: 'check=true', response: { records: [{ type: 'MX', name: domain, value: `10 ${host}.` }], checks: [] }, statuses: [200, 401, 403, 404, 409, 429, 502, 503] },
    { method: 'GET', path: '/mailboxes', category: boxes, scope: 'mailboxes:read', title: '查询邮箱目录与用量', note: 'total 是过滤后的数量。totalAll、domains 与 summary 在授权和精确地址限定后、搜索分页前统计。', params: [domainFilter, query('q', '匹配地址、描述或可见别名'), query('address', '精确地址，空值返回空结果'), query('unreadOnly', '仅含未读邮件的邮箱', 'boolean'), query('sort', 'address（默认）、unread、usage 或 recent'), limit('1–200，省略时列出全部匹配项'), offset], query: `domain=${encodeURIComponent(domain)}`, response: { mailboxes: [{ ...mailbox, usedBytes: 512, messageCount: 1, unreadCount: 1, lastReceivedAt: item.receivedAt, starredCount: 0, inboxCount: 1, inboxUnread: 1, archiveCount: 0, junkCount: 0, trashCount: 0 }], total: 1, totalAll: 1, hasMore: false, domains: [{ name: domain, count: 1, unreadCount: 1 }], defaultQuotaBytes: mailbox.quotaBytes, mxHost: host, connection, summary }, statuses: [200, 400, 401, 403, 409, 429, 502, 503] },
    { method: 'POST', path: '/mailboxes', category: boxes, scope: 'mailboxes:write', title: '创建邮箱并获取连接信息', note: '指定 domain 或优先使用的 domainId、localPart，以及 12–128 字符的 password 或 autoGeneratePassword=true。quotaBytes 最大为 10 TiB。可附最多 50 个授权域 aliases。生成的密码只在首次响应返回，请安全保存。', params: [idempotency], body: createMailboxBody(domain), response: { mailbox, connection, passwordOnlyReturnedOnce: true, password: '<首次返回的密码>' }, statuses: creation },
    { method: 'POST', path: '/mailboxes/batch', category: boxes, scope: 'mailboxes:write', title: '批量创建邮箱', note: '每次 1–5000 个，每组最多 50 个。可选 prefix 为最多 16 位小写字母或数字，系统追加随机后缀。默认独立随机密码，仅首次成功时返回。可传 12–128 个字符的 sharedPassword 设置本批统一密码，响应标记 passwordMode 为 shared，不回传密码。收到 nextOffset 后用原始请求体和同一 UUID 继续，未返回时停止。', params: [{ ...idempotency, description: '必填。每个批次使用独立 UUID，续建和重试保留原值。' }, query('offset', '首次省略，续建取上组的 nextOffset，重试保持当前组 offset。', 'integer')], body: { domain, count: 1, prefix: 'team' }, response: { created: 1, failed: 0, results: [{ address: 'teamrandom@' + domain, password: '<首次返回的密码>' }] }, statuses: [...mutation, 413, 500, 503] },
    { method: 'POST', path: '/mailboxes/direct', category: boxes, scope: 'mailboxes:write', title: '无订单随机创建邮箱', note: '发送 {} 自动选择授权范围内允许分配且邮箱最少的域名，或只填写 domain 指定域名。随机密码仅首次返回。同一操作重试时保留原幂等键和请求体。', params: [idempotency], body: { domain }, response: { mailbox, connection, passwordOnlyReturnedOnce: true, password: '<首次返回的密码>' }, statuses: creation },
    { method: 'PATCH', path: '/mailboxes/{address}/settings', category: boxes, scope: 'mailboxes:write', title: '更新配额或备注', note: '空对象 {} 保留现有设置。quotaBytes 为 0–10 TiB 范围内的字节数，0 表示不限；description 去除首尾空白后截取 120 字符。', params: [addressPath], body: { quotaBytes: 0, description: '值班' }, response: { mailbox: { mailboxUid: 'uid1', address, domainId: 'd1', accountId: 'a1', usedBytes: 512, quotaBytes: 0, description: '值班', aliases: [] } }, statuses: mutation },
    { method: 'PATCH', path: '/mailboxes/{address}/password', category: boxes, scope: 'mailboxes:write', title: '重置邮箱密码', note: '可提交 12–128 字符的 password，或要求自动生成。仅自动生成时回传密码。', params: [addressPath], body: { autoGeneratePassword: true }, response: { ok: true, address, password: '<新生成的密码>' }, statuses: mutation },
    { method: 'PUT', path: '/mailboxes/{address}/aliases', category: boxes, scope: 'mailboxes:write', title: '替换邮箱别名', note: '传入完整目标列表（最多 50 项），空列表或省略 aliases 将清空。须有原别名与新别名所属域权限。', params: [addressPath], body: { aliases: [{ localPart: 'help', domain, enabled: true }] }, response: { address, aliases: [{ address: `help@${domain}`, localPart: 'help', domainId: 'd1', domainName: domain, enabled: true }] }, statuses: mutation },
    { method: 'DELETE', path: '/mailboxes/{address}', category: boxes, scope: 'mailboxes:write', title: '删除邮箱账号', note: '执行前核对完整地址。密钥须覆盖该邮箱及全部关联别名的域。', params: [addressPath], response: { deleted: true, address }, statuses: [200, 400, 401, 403, 404, 409, 429, 502, 503] },
    { method: 'GET', path: '/messages', category: messages, scope: 'messages:read', title: '全文检索收件', note: '按收件时间倒序浏览。用 mailboxId、id 下载原文；已索引的 messageId 可关联 IMAP。', params: [domainFilter, mailboxFilter, query('sender', '发件人子串，忽略大小写，最多 320 字符'), query('after', '包含指定 UTC 日期或 RFC3339 时间戳'), query('before', '包含指定 UTC 日期；RFC3339 时间戳为排他上界'), query('messageId', '精确匹配 RFC 5322 ID，区分大小写，可省略尖括号，含括号最多 256 字节'), folder, search, query('searchIn', 'all 综合索引（默认），body 只查正文。body 必须提供 q，空格分隔的多个片段需全部命中，响应含 searchIn=body。'), query('unread', '仅未读', 'boolean'), query('starred', '仅星标', 'boolean'), query('attachments', '仅有附件', 'boolean'), pageLimit, offset], query: `domain=${encodeURIComponent(domain)}&limit=30`, response: { items: [item], hasMore: false }, statuses: indexed },
    { method: 'GET', path: '/messages/{mailbox}/{id}', category: messages, scope: 'messages:read', title: '读取邮件详情', note: '读取正文、地址和附件元信息。truncated 为 true 时可下载完整原文。渲染邮件 HTML 时隔离不可信内容。', params: messagePath, response: { ...item, syncSeq: 0, text: '请处理', truncated: false, replyTo: [], toAddresses: [address], cc: [], inReplyTo: [], references: [], deliveredTo: [address], attachments: [{ id: 'blob1', name: 'ticket.txt', type: 'text/plain', size: 6 }] }, statuses: download },
    { method: 'GET', path: '/messages/{mailbox}/{id}/raw', category: messages, scope: 'messages:read', title: '下载原始 .eml', note: '原样返回 MIME 字节，Content-Disposition 指定文件名 message.eml。', params: messagePath, response: `application/octet-stream\n\nMessage-ID: ${item.messageId}\nFrom: alice@example.net\nTo: ${address}\nSubject: Ticket\n\nHello`, statuses: download },
    { method: 'GET', path: '/messages/{mailbox}/{id}/attachments/{part}', category: messages, scope: 'messages:read', title: '下载单个附件', note: 'Content-Disposition 携带附件名称。写盘时自行指定安全路径。', params: [...messagePath, path('part', '详情中 attachments[].id（blob ID）')], response: 'application/octet-stream\nContent-Disposition: attachment; filename="ticket.txt"\n\nHello!', statuses: download },
    { method: 'GET', path: '/sync/messages', category: messages, scope: 'messages:read', title: '按游标增量同步', note: '按 syncSeq 升序读取新增索引行。下游提交后保存 nextCursor，每个权限范围独立维护游标。', params: [domainFilter, mailboxFilter, query('cursor', '非负游标，从 0 开始', 'integer'), limit('1–200，默认 50')], query: 'cursor=0&limit=50', response: { items: [item], nextCursor: 37, hasMore: false }, statuses: indexed },
    { method: 'GET', path: '/export/messages', category: messages, scope: 'messages:read', title: '导出 NDJSON 摘要', note: '按 syncSeq 升序，每行一个 Item。流中途失败会断开传输，完整读取后再提交文件。', params: [domainFilter, mailboxFilter, folder, search, limit('1–5000，默认 1000')], query: `domain=${encodeURIComponent(domain)}`, response: 'application/x-ndjson\n\n' + JSON.stringify(item), statuses: indexed },
    { method: 'POST', path: '/messages/send', category: sent, scope: 'messages:send', title: '提交外发邮件', note: '路由按发件域或默认中继配置。fromAddress 可选授权别名。to/cc/bcc 合计最多 50 项，附件最多 5 个、解码合计 10 MiB，JSON 最大 16 MiB。非空 clientKey 返回 400，非空 relayId 返回 403。', params: [idempotency], body: { fromMailbox: address, to: ['it@example.net'], subject: receipt.subject, text: '已处理' }, response: { message: receipt }, statuses: [200, 400, 401, 403, 409, 415, 429, 500, 502, 503] },
    { method: 'GET', path: '/sent', category: sent, scope: receipts, title: '查询投递记录', note: '只返回当前授权邮箱身份对应的记录。', params: [mailboxFilter, query('q', '搜索投递记录'), pageLimit, offset], response: { items: [receipt], total: 1, hasMore: false }, statuses: [200, 400, 401, 403, 404, 429, 500, 503] },
    { method: 'GET', path: '/sent/{id}', category: sent, scope: receipts, title: '查看投递回执', note: '重试前检查 deliveries 中每个收件人的结果，尤其是部分成功或状态未知的投递。', params: [path('id', '提交回执的 id')], response: { message: receipt }, statuses: [200, 401, 403, 404, 429, 500, 503] },
  ]
}

export function shQuote(value: string) {
  return "'" + value.replaceAll("'", "'\\''") + "'"
}

export function endpointCurl(endpoint: Endpoint, base: string, domain: string) {
  const values: Record<string, string> = { address: `ops@${domain}`, mailbox: `ops@${domain}`, id: endpoint.category === '域名与 DNS' ? domain : endpoint.path.startsWith('/sent') ? 'S1' : 'M1', part: 'blob1' }
  const url = base + endpoint.path.replace(/\{(\w+)\}/g, (_, key: string) => encodeURIComponent(values[key])) + (endpoint.query ? '?' + endpoint.query : '')
  const args = [`curl -fsS -X ${endpoint.method} ${shQuote(url)}`, '-H "Authorization: Bearer $MCMS_API_KEY"']
  if (endpoint.params.includes(idempotency)) args.push('-H "Idempotency-Key: ${OPERATION_ID:?set a unique operation ID}"')
  if (endpoint.body) args.push("-H 'Content-Type: application/json'", `--data ${shQuote(JSON.stringify(endpoint.body))}`)
  if (endpoint.path.endsWith('/raw')) args.push('-o message.eml')
  if (endpoint.path.endsWith('/{part}')) args.push('-o attachment.bin')
  return args.join(' \\\n  ')
}
