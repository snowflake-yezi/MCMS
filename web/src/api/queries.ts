import { useInfiniteQuery, useQuery } from '@tanstack/react-query'
import { api } from './client'
import type {
  DeliveryEntry,
  DraftSummary, User,
  APIKeyItem,
  PlatformUser,
  AuditEntry,
  DNSView,
  DiagnosticsReport,
  IngressSettings,
  MXTLSReport,
  Domain,
  DomainRelayRoute,
  MailRule,
  MailboxesResponse,
  MessagesResponse,
  OutboundRelay,
  OverviewData,
  ServiceStatusData,
  SessionData,
  SendCapabilities,
  SentListResponse,
  SentMessage,
  WebhookDelivery,
  WebhookSubscription,
} from './types'

export const domainEndpoint = '/api/v1/admin/domains'
export const domainPath = (id: string) => `${domainEndpoint}/${encodeURIComponent(id)}`
export const messagePath = (mailboxId: string, id: string, mailboxUid?: string) =>
  `/api/v1/mailboxes/${encodeURIComponent(mailboxId)}/messages/${encodeURIComponent(id)}${mailboxUid ? `?mailboxUid=${encodeURIComponent(mailboxUid)}` : ''}`

export function useSession() {
  return useQuery({
    queryKey: ['session'],
    queryFn: ({ signal }) => api<SessionData>('/api/v1/session', 'GET', undefined, signal),
    retry: false,
  })
}

export function useServiceStatus(enabled = true) {
  return useQuery({
    queryKey: ['status'],
    enabled,
    retry: false,
    refetchInterval: 30_000,
    queryFn: async ({ signal }) => {
      const response = await fetch('/api/v1/status', { signal, cache: 'no-store' })
      if (!response.ok && response.status !== 503) {
        throw new Error('无法获取服务状态')
      }
      return (await response.json()) as ServiceStatusData
    },
  })
}

export function useOverview(username: string, enabled = true) {
  return useQuery({
    queryKey: ['overview', username],
    enabled,
    retry: false,
    refetchInterval: 15_000,
    queryFn: ({ signal }) => api<OverviewData>('/api/v1/admin/overview', 'GET', undefined, signal),
  })
}

export const ingressEndpoint = '/api/v1/admin/ingress'

export function useIngressTLS(username: string, host = '', enabled = true) {
  return useQuery({
    queryKey: ['ingressTLS', username, host], enabled, retry: false, staleTime: 30_000,
    queryFn: ({ signal }) => api<MXTLSReport>(`${ingressEndpoint}/tls${host ? `?${new URLSearchParams({ host })}` : ''}`, 'GET', undefined, signal),
  })
}

export function useIngressSettings(username: string, enabled = true) {
  return useQuery({
    queryKey: ['ingress', username], enabled, retry: false,
    queryFn: ({ signal }) => api<IngressSettings>(ingressEndpoint, 'GET', undefined, signal),
  })
}

export function useDomains(username: string, enabled = true) {
  return useQuery({
    queryKey: ['domains', username, 'list'],
    enabled,
    retry: false,
    queryFn: ({ signal }) => api<{ domains: Domain[] }>(domainEndpoint, 'GET', undefined, signal),
  })
}

export function useSendCapabilities(username: string, enabled = true) {
  return useQuery({
    queryKey: ['send-capabilities', username],
    enabled,
    queryFn: ({ signal }) => api<SendCapabilities>('/api/v1/send/capabilities', 'GET', undefined, signal),
  })
}

export function useSentMessages(username: string, mailbox: string, q: string, offset: number, limit: number, enabled: boolean) {
  return useQuery({
    queryKey: ['sent', username, mailbox, q, offset, limit],
    enabled,
    queryFn: ({ signal }) => {
      const params = new URLSearchParams({ mailbox, q, offset: String(offset), limit: String(limit) })
      return api<SentListResponse>(`/api/v1/sent?${params}`, 'GET', undefined, signal)
    },
  })
}

export function useSentCount(username: string, mailbox: string, enabled: boolean) {
  return useQuery({ queryKey: ['sent', username, mailbox, 'count'], enabled,
    queryFn: ({ signal }) => api<{ total: number }>(`/api/v1/sent/count?${new URLSearchParams({ mailbox })}`, 'GET', undefined, signal) })
}

export const sentPath = (id: string) => `/api/v1/sent/${encodeURIComponent(id)}`

export function useSentDetail(username: string, id: string | null) {
  return useQuery({
    queryKey: ['sent-detail', username, id],
    enabled: !!id,
    queryFn: ({ signal }) => api<{ message: SentMessage }>(sentPath(id!), 'GET', undefined, signal),
  })
}

export function useMailboxes(username: string, enabled = true) {
  return useQuery({
    queryKey: ['boxes', username],
    enabled,
    retry: false,
    refetchInterval: 12_000,
    queryFn: ({ signal }) => api<MailboxesResponse>('/api/v1/mailboxes', 'GET', undefined, signal),
  })
}

export function useDomainDNS(username: string, domainId: string) {
  return useQuery({
    queryKey: ['domains', username, domainId, 'dns'],
    enabled: !!domainId,
    retry: false,
    queryFn: ({ signal }) => api<DNSView>(`${domainPath(domainId)}/dns`, 'GET', undefined, signal),
  })
}

export function useDomainMailboxes(username: string, domainId: string) {
  return useQuery({
    queryKey: ['domains', username, domainId, 'mailboxes'],
    enabled: !!domainId,
    retry: false,
    queryFn: ({ signal }) =>
      api<{ mailboxes: { id: string; address: string }[] }>(
        `${domainPath(domainId)}/mailboxes`,
        'GET',
        undefined,
        signal,
      ),
  })
}

export function useAPIKeys(username: string, enabled = true) {
  return useQuery({
    queryKey: ['integrations', username, 'api-keys'],
    enabled,
    retry: false,
    queryFn: ({ signal }) =>
      api<{ keys: APIKeyItem[]; availableScopes: string[] }>(
        '/api/v1/admin/api-keys',
        'GET',
        undefined,
        signal,
      ),
  })
}

export function useWebhooks(username: string, enabled = true) {
  return useQuery({
    queryKey: ['integrations', username, 'webhooks'],
    enabled,
    retry: false,
    queryFn: ({ signal }) =>
      api<{ webhooks: WebhookSubscription[] }>('/api/v1/admin/webhooks', 'GET', undefined, signal),
  })
}

export function useWebhookDeliveries(username: string, subscriptionId = '', enabled = true) {
  return useQuery({
    queryKey: ['integrations', username, 'deliveries', subscriptionId],
    enabled,
    retry: false,
    refetchInterval: 10_000,
    queryFn: ({ signal }) =>
      api<{ deliveries: WebhookDelivery[] }>(
        `/api/v1/admin/webhook-deliveries${subscriptionId ? `?subscriptionId=${encodeURIComponent(subscriptionId)}` : ''}`,
        'GET',
        undefined,
        signal,
      ),
  })
}

export function useMailRules(username: string, enabled = true) {
  return useQuery({
    queryKey: ['ops', username, 'rules'],
    enabled,
    retry: false,
    queryFn: ({ signal }) => api<{ rules: MailRule[] }>('/api/v1/admin/rules', 'GET', undefined, signal),
  })
}

export function useQuarantine(username: string, mailbox = '', q = '', enabled = true) {
  return useQuery({
    queryKey: ['ops', username, 'quarantine', mailbox, q],
    enabled,
    retry: false,
    refetchInterval: 15_000,
    queryFn: ({ signal }) => {
      const p = new URLSearchParams()
      if (mailbox) p.set('mailbox', mailbox)
      if (q) p.set('q', q)
      p.set('limit', '80')
      return api<MessagesResponse>(`/api/v1/admin/quarantine?${p.toString()}`, 'GET', undefined, signal)
    },
  })
}

export function useRelays(username: string, enabled = true) {
  return useQuery({
    queryKey: ['ops', username, 'relays'],
    enabled,
    retry: false,
    queryFn: ({ signal }) =>
      api<{ relays: OutboundRelay[]; routes: DomainRelayRoute[]; beta: boolean }>(
        '/api/v1/admin/relays',
        'GET',
        undefined,
        signal,
      ),
  })
}

export function useDiagnostics(username: string, enabled = true) {
  return useQuery({
    queryKey: ['ops', username, 'diagnostics'],
    enabled,
    retry: false,
    staleTime: 60_000,
    queryFn: ({ signal }) =>
      api<DiagnosticsReport>('/api/v1/admin/diagnostics', 'GET', undefined, signal),
  })
}

export function useAuditLogs(username: string, actorType = 'all', q = '', enabled = true) {
  return useQuery({
    queryKey: ['ops', username, 'audit-logs', actorType, q],
    enabled,
    retry: false,
    refetchInterval: 15_000,
    queryFn: ({ signal }) => {
      const p = new URLSearchParams()
      if (actorType && actorType !== 'all') p.set('actorType', actorType)
      if (q) p.set('q', q)
      p.set('limit', '120')
      return api<{ entries: AuditEntry[] }>(`/api/v1/admin/logs/audit?${p.toString()}`, 'GET', undefined, signal)
    },
  })
}

interface DeliveryPage { entries: DeliveryEntry[]; hasMore: boolean; nextCursor: string }

export function useDeliveryLogs(username: string, domain = '', q = '', enabled = true, direction = 'all') {
  return useInfiniteQuery({
    queryKey: ['ops', username, 'delivery-logs', domain, q, direction],
    enabled,
    retry: false,
    refetchInterval: 15_000,
    initialPageParam: '',
    getNextPageParam: (page: DeliveryPage) => page.hasMore ? page.nextCursor : undefined,
    queryFn: ({ signal, pageParam }) => {
      const p = new URLSearchParams()
      if (domain) p.set('domain', domain)
      if (q) p.set('q', q)
      p.set('limit', '80')
      if (pageParam) p.set('cursor', pageParam)
      p.set('direction', direction)
      return api<DeliveryPage>(`/api/v1/admin/logs/deliveries?${p.toString()}`, 'GET', undefined, signal)
    },
  })
}

export function usePlatformUsers(username: string) {
  return useQuery({queryKey: ['users', username], queryFn: ({signal}) => api<{users: PlatformUser[]}>('/api/v1/admin/users', 'GET', undefined, signal)})
}

export function useDrafts(username: string, mailbox: string, enabled: boolean) {
  return useQuery({ queryKey: ['drafts', username, mailbox], enabled,
    queryFn: ({ signal }) => api<{ items: DraftSummary[]; total: number }>(`/api/v1/drafts?${new URLSearchParams({ mailbox })}`, 'GET', undefined, signal) })
}

export const sessionScope = (user: User) => `${user.principalKey}:${user.sessionKey}`
export function useDraftCountQuery(scope: string, mailbox: string) {
  return useQuery({queryKey: ['draft-count', scope, mailbox], refetchInterval: 15000,
    queryFn: ({signal}) => api<{count:number}>(`/api/v1/drafts/count?${new URLSearchParams({mailbox})}`, 'GET', undefined, signal)})
}
