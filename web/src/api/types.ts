export type Role = 'super_admin' | 'domain_admin' | 'member'
export interface PlatformUser {
  id: string
  username: string
  displayName: string
  role: Role
  enabled: boolean
  domainGrants: string[]
  mailboxGrants: Record<string, string>
  activeSessions: number
  lastLoginAt: string | null
}
export interface User {
  principalKey: string
  sessionKey: string
  id?: string
  displayName?: string
  role?: Role
  superAdmin?: boolean
  domainAdmin?: boolean
  allowedDomains?: string[]
  authSource?: 'db_user' | 'config_user' | 'mailbox'
  name: string
  admin: boolean
}

export interface SessionData {
  user: User | null
  configured: boolean
}

export type ComponentState = 'ready' | 'unconfigured' | 'unavailable'

export interface ServiceStatusData {
  ready: boolean
  components: {
    postgres: ComponentState
    stalwart: ComponentState
  }
}

export interface Domain {
  defaultQuotaBytes?: number | null
  effectiveDefaultQuotaBytes?: number
  id: string
  name: string
  enabled: boolean
  allocationEnabled: boolean
  catchAll: string
  dkimCount: number
  mailboxCount?: number
  checkedAt?: string
  health: 'ok' | 'attention' | 'unchecked' | string
}

export interface DNSRecord {
  type: string
  name: string
  value: string
}

export interface DNSCheck extends DNSRecord {
  status: 'ok' | 'missing' | 'mismatch' | 'error'
  actual?: string[] | string
  detail?: string
}

export interface DNSView {
  records: DNSRecord[]
  checks: DNSCheck[]
  checkedAt?: string
}

export interface RegistrationLookup {
  name: string
  status: 'registered' | 'available' | 'unknown'
  registrarUrl?: string
  registryUrl?: string
}

export interface MailboxAlias {
  address: string
  localPart: string
  domainId: string
  domainName: string
  enabled: boolean
  description?: string
}

export interface MailboxItem {
  id: string
  mailboxUid?: string
  address: string
  domain?: string
  description?: string
  usedBytes?: number
  quotaBytes?: number
  aliases?: MailboxAlias[]
  messageCount?: number
  unreadCount?: number
  starredCount?: number
  inboxCount?: number
  inboxUnread?: number
  archiveCount?: number
  junkCount?: number
  trashCount?: number
  lastReceivedAt?: string
}

export interface VacationConfig {
  isEnabled: boolean
  fromDate: string | null
  toDate: string | null
  subject: string | null
  textBody: string | null
}

export interface MailboxesSummary {
  usedBytes?: number
  quotaBytes?: number
  mailboxCount?: number
  aliasCount?: number
  total: number
  unread: number
  starred: number
  inbox: number
  inboxUnread: number
  archive: number
  junk: number
  trash: number
}

export interface DomainFacet {
  name: string
  count: number
  unreadCount: number
}

export type MailboxSortKey = 'address' | 'unread' | 'usage' | 'recent'

export interface MailboxQueryParams {
  address?: string
  managed?: boolean
  q?: string
  domain?: string
  sort?: MailboxSortKey
  unreadOnly?: boolean
  limit?: number
  offset?: number
}

export interface ConnectionInfo {
  imap?: { host: string; port: number; security?: string }
  smtp?: { host: string; sslPort: number; starttlsPort: number }
  jmap?: { url: string }
}

export interface MailboxesResponse {
  connection?: ConnectionInfo
  total?: number
  totalAll?: number
  hasMore?: boolean
  domains?: DomainFacet[]
  defaultQuotaBytes?: number
  mailboxes: MailboxItem[]
  mxHost?: string
  summary?: MailboxesSummary
}

export type FolderId = 'drafts' | 'inbox' | 'sent' | 'starred' | 'archive' | 'junk' | 'trash' | 'all'

export interface SendCapabilities {
  canSend: boolean
  routes: Record<string, { available: boolean; relayId: string; relayName: string; mode: string; reason: string }>
  domainRoutes: Record<string, string>
}

export interface SendAttachmentInput {
  name: string
  type: string
  contentBase64: string
}

export interface SendMailPayload {
  draftId?: string
  draftRevision?: number
  clientKey?: string
  retryOf?: string
  fromMailbox: string
  mailboxUid?: string
  fromAddress?: string
  fromName?: string
  to: string[]
  cc?: string[]
  bcc?: string[]
  subject: string
  text?: string
  html?: string
  inReplyTo?: string
  references?: string
  attachments?: SendAttachmentInput[]
}

export interface SentAttachmentMeta {
  name: string
  type: string
  size: number
}

interface SentEnvelope {
  id: string
  mailboxId: string
  fromAddress: string
  fromName: string
  to: string[]
  cc: string[]
  subject: string
  snippet: string
  relayId: string
  relayName: string
  deliveries: { target: string; recipients: string[]; status: 'pending' | 'sent' | 'failed' | 'unknown'; error: string; sentAt: string | null }[]
  status: 'sent' | 'failed' | 'pending' | 'partial' | 'unknown'
  errorMessage: string
  sizeBytes: number
  sentAt: string
}

export interface SentMessageSummary extends SentEnvelope {
  hasAttachments: boolean
  attachmentCount: number
}

export interface SentMessage extends SentEnvelope {
  bcc: string[]
  text: string
  html: string
  messageId: string
  inReplyTo: string
  references: string
  retryableRecipients?: { to: string[]; cc: string[]; bcc: string[] }
  actor: string
  attachments: SentAttachmentMeta[]
}

export interface SentListResponse {
  items: SentMessageSummary[]
  hasMore: boolean
  total: number
}

export interface MessageItem {
  mailboxUid?: string
  id: string
  syncSeq?: number
  mailboxId: string
  address: string
  subject: string
  from: string
  to?: string
  receivedAt: string
  snippet: string
  unread: boolean
  starred: boolean
  hasAttachments: boolean
  folderRoles?: string[]
}

export interface AttachmentItem {
  id: string
  name: string
  type?: string
  size: number
}

export interface MessageDetail extends MessageItem {
  replyTo: string[]
  messageId: string
  inReplyTo: string[]
  references: string[]
  deliveredTo: string[] | null
  toAddresses: string[]
  cc: string[]
  to: string
  text: string
  html?: string
  truncated: boolean
  attachments: AttachmentItem[]
}

export interface MessagesResponse {
  items: MessageItem[]
  hasMore: boolean
}

export interface DayVolume {
  date: string
  count: number
}

export interface OverviewData {
  mxHost: string
  serverTime: string
  domains: {
    total: number
    enabled: number
    paused: number
    dnsOk: number
    dnsAttention: number
    dnsUnchecked: number
  }
  mailboxes: {
    total: number
    aliases?: number
  }
  messages: {
    total: number
    unread: number
    starred: number
    last24h: number
    junk?: number
  }
  storage?: {
    usedBytes: number
    quotaBytes: number
    dbBytes: number
  }
  ops?: {
    rulesEnabled: number
    relaysEnabled: number
    apiKeysActive: number
    webhooksActive: number
  }
  dailyVolume?: DayVolume[]
  domainList: Domain[]
  recentMessages: MessageItem[]
}

export interface APIKeyItem {
  id: string
  name: string
  keyPrefix: string
  scopes: string[]
  allowedDomains: string[]
  enabled: boolean
  createdAt: string
  lastUsedAt?: string
}

export interface CreatedAPIKey extends APIKeyItem {
  token: string
}

export interface WebhookSubscription {
  id: string
  name: string
  targetUrl: string
  secret?: string
  secretPreview?: string
  hasSecret?: boolean
  events: string[]
  filterDomains: string[]
  filterMailboxes: string[]
  filterSender: string
  filterSubject: string
  includeBody: boolean
  allowPrivate?: boolean
  enabled: boolean
  createdAt: string
  updatedAt: string
}

export interface WebhookDelivery {
  id: string
  subscriptionId: string
  subscriptionName?: string
  targetUrl?: string
  eventType: string
  mailboxId: string
  emailId: string
  status: 'pending' | 'delivering' | 'succeeded' | 'retrying' | 'failed' | string
  attempts: number
  maxAttempts: number
  nextRetryAt: string
  lastHttpStatus: number
  lastDurationMs: number
  lastResponse: string
  createdAt: string
  completedAt?: string
}

export interface MailRule {
  id: string
  name: string
  priority: number
  enabled: boolean
  domainFilter: string
  mailboxFilter: string
  fromPattern: string
  subjectPattern: string
  hasAttachments: boolean | null
  action: 'move_junk' | 'move_archive' | 'move_trash' | 'mark_read' | 'star' | string
  actionValue: string
  matchCount: number
  lastMatchedAt?: string
  createdAt: string
  updatedAt: string
}

export interface OutboundRelay {
  id: string
  name: string
  provider: 'direct' | 'aliyun' | 'resend' | 'ses' | 'mailgun' | 'smtp_custom' | string
  host: string
  port: number
  security: 'starttls' | 'tls' | 'plain' | string
  username: string
  hasPassword: boolean
  fromRewrite: string
  dailyLimit: number
  enabled: boolean
  isDefault: boolean
  lastTestOk?: boolean
  lastTestMessage: string
  lastTestAt?: string
  createdAt: string
  updatedAt: string
}

export interface DomainRelayRoute {
  domainName: string
  relayId: string
  relayName: string
  mode: 'relay' | 'direct' | string
  updatedAt: string
}

export interface RelayTestResult {
  ok: boolean
  latencyMs: number
  tls: string
  auth: string
  message: string
}

export interface DNSBLResult {
  zone: string
  label: string
  ip: string
  status: 'clean' | 'listed' | 'error' | string
  detail: string
  latencyMs: number
}

export interface TLSProbeResult {
  service: string
  target: string
  status: 'ok' | 'warn' | 'error' | string
  chainTrusted: boolean
  hostnameMatches: boolean
  tlsVersion: string
  subject: string
  issuer: string
  sans: string[]
  notAfter?: string
  daysRemaining: number
  latencyMs: number
  detail: string
}

export interface PortProbeResult {
  name: string
  host: string
  port: number
  scope: 'internal' | 'external' | string
  status: 'open' | 'closed' | string
  latencyMs: number
  detail: string
}

export interface RuntimeReport {
  scheduler: {
    total: number; hot: number; warm: number; cold: number; running: number; queued: number
    overdue: number; oldestOverdueSec: number; backoffCount: number
    totalSyncs: number; errorSyncs: number; avgSyncMs: number
  }
  usageRefresh: { queued: number; dropped: number; active: number }
  rules: { queued: number; dropped: number; executed: number; errors: number }
  sse: { activeConnections: number; droppedEvents: number }
  webhooks: { pending: number; retrying: number; delivering: number; failed24h: number; oldestDueSec: number }
  database: {
    poolTotal: number; poolIdle: number; poolAcquired: number; poolMax: number
    largestTables: { name: string; bytes: number }[]
  }
}

export interface DiagnosticsReport {
  checkedAt: string
  mxHost: string
  ipv4Addresses: string[]
  ptrRecords: string[]
  dnsbl: DNSBLResult[]
  tlsChecks: TLSProbeResult[]
  portChecks: PortProbeResult[]
  telemetry: {
    uptimeSeconds: number
    goVersion: string
    goroutines: number
    memAllocBytes: number
    memSysBytes: number
    postgresDbBytes: number
    mailboxUsedBytes: number
    mailboxQuotaBytes: number
  }
}

export interface AuditEntry {
  id: string
  actor: string
  actorType: 'admin' | 'open_api' | 'rule' | 'system' | string
  action: string
  resourceType: string
  resourceId: string
  summary: string
  status: 'ok' | 'error' | string
  ipAddress: string
  metadata: Record<string, unknown>
  createdAt: string
}

export interface SavedDraft extends Omit<SendMailPayload, 'fromMailbox' | 'attachments'> {
  id: string
  mailboxId: string
  htmlMode: boolean
  revision: number
  updatedAt: string
}

export type DraftSummary = Pick<SavedDraft, 'id'|'mailboxId'|'fromAddress'|'fromName'|'to'|'cc'|'bcc'|'subject'|'htmlMode'|'revision'|'updatedAt'> & { snippet: string }

export interface DeliveryEntry {
  id: string
  direction: 'inbound' | 'outbound'
  mailbox: string
  from: string
  to: string
  timestamp: string
  status: string
  subject: string
  relayName?: string
  errorMessage?: string
  hasAttachments: boolean
}

export interface MXTLSReport {
  mxHost: string
  webHost?: string
  effectiveAddresses: string
  status: 'ok' | 'expiring' | 'mismatch' | 'expired' | 'untrusted' | 'no_starttls' | 'error'
  validForMx: boolean
  hostnameMatches: boolean
  chainTrusted: boolean
  starttlsSupported: boolean
  subject?: string
  issuer?: string
  dnsNames?: string[]
  notBefore?: string
  notAfter?: string
  daysRemaining?: number
  probeSource: 'smtp_starttls' | 'none'
  error?: string
  checkedAt: string
}

export interface IngressSettings {
  mxHost: string
  envMxHost: string
  effectiveMxHost: string
  ipMode: 'auto' | 'manual'
  manualAddresses: string
  envAddresses: string
  detectedAddresses: string
  detectedAt: string | null
  effectiveAddresses: string
  ipSource: 'manual' | 'detected' | 'env' | 'none'
  updatedAt: string
}
