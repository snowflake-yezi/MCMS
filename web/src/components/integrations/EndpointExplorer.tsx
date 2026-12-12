import type { ConnectionInfo } from '../../api/types'
import { useMemo, useState } from 'react'
import { ChevronDown } from 'lucide-react'
import { Badge } from '../ui/Badge'
import { CodeBlock, Pill, Section } from './DocsUI'
import { catalog, categories, endpointCurl, type Endpoint } from './openApiCatalog'

const keyOf = (e: Endpoint) => `${e.method} ${e.path}`
const variants = { GET: 'info', POST: 'success', PATCH: 'warning', PUT: 'violet', DELETE: 'danger' } as const

function Parameters({ endpoint }: { endpoint: Endpoint }) {
  if (!endpoint.params.length) return <p>此接口无需路径或查询参数。</p>
  return <div className="overflow-x-auto"><table className="w-full text-left text-xs">
    <caption className="pb-2 text-left font-semibold">路径与查询参数 / 请求头</caption>
    <thead><tr>{['名称', '位置', '类型', '必填', '说明'].map(label => <th key={label} className="p-2">{label}</th>)}</tr></thead>
    <tbody>{endpoint.params.map(p => <tr key={p.name} className="border-t border-zinc-200/80 dark:border-white/[0.08]">
      <th scope="row" className="p-2 font-mono">{p.name}</th><td className="p-2">{p.location}</td><td className="p-2">{p.type}</td><td className="p-2">{p.location === 'path' ? '是' : '否'}</td><td className="min-w-36 p-2">{p.description}</td>
    </tr>)}</tbody>
  </table></div>
}

export function EndpointExplorer({ base, domain, host, connection }: { base: string; domain: string; host: string; connection?: ConnectionInfo }) {
  const endpoints = useMemo(() => catalog(domain, host, connection), [domain, host, connection])
  const [category, setCategory] = useState('全部')
  const [query, setQuery] = useState('')
  const [expanded, setExpanded] = useState(new Set<string>())
  const needle = query.trim().toLowerCase()
  const matches = endpoints.filter(e => [e.method, '/open/v1' + e.path, e.scope, e.title, e.note, ...e.params.map(p => p.name), JSON.stringify(e.body), JSON.stringify(e.response)].join(' ').toLowerCase().includes(needle))
  const visible = matches.filter(e => category === '全部' || category === e.category)
  const allOpen = visible.length > 0 && visible.every(e => expanded.has(keyOf(e)))
  function toggle(rows: Endpoint[], open: boolean) {
    setExpanded(previous => {
      const next = new Set(previous)
      for (const row of rows) {
        if (open) next.add(keyOf(row))
        else next.delete(keyOf(row))
      }
      return next
    })
  }
  return <Section title="API 接口参考" action={<Badge>{visible.length} 个接口</Badge>}>
    <input aria-label="搜索接口" type="search" value={query} onChange={e => setQuery(e.target.value)} placeholder="搜索接口路径、参数、Scope 或用途，例如 messageId / quotaBytes / raw…" className="w-full rounded-lg border border-zinc-200/80 bg-transparent px-3 py-2 dark:border-white/[0.12]" />
    <div className="flex flex-wrap items-center gap-2">{['全部', ...categories].map(name => <Pill key={name} active={category === name} onClick={() => setCategory(name)}>{name} ({matches.filter(e => name === '全部' || e.category === name).length})</Pill>)}
      <button type="button" disabled={!visible.length} className="ml-auto text-indigo-600 disabled:opacity-50 dark:text-indigo-300" onClick={() => toggle(visible, !allOpen)}>{allOpen ? '收起全部' : '展开全部'}</button>
    </div>
    <div className="divide-y divide-zinc-200/80 rounded-lg border border-zinc-200/80 dark:divide-white/[0.08] dark:border-white/[0.08]">
      {!visible.length && <p className="p-5">没有匹配的接口。请调整分类或检索词。</p>}
      {visible.map(e => {
        const open = expanded.has(keyOf(e))
        return <div key={keyOf(e)}>
          <button type="button" aria-expanded={open} onClick={() => toggle([e], !open)} className="flex w-full flex-wrap items-center gap-2 p-3 text-left hover:bg-zinc-50 dark:hover:bg-white/[0.04]">
            <Badge variant={variants[e.method]} className="font-mono">{e.method}</Badge><code className="min-w-0 break-all font-semibold">/open/v1{e.path}</code><Badge className="font-mono">{e.scope}</Badge>{e.method === 'POST' && <Badge variant="violet">幂等</Badge>}
            <span className="text-zinc-500 dark:text-zinc-400">{e.title}</span><ChevronDown aria-hidden size={14} className={'ml-auto shrink-0 ' + (open ? 'rotate-180' : '')} />
          </button>
          {open && <div className="space-y-4 bg-zinc-50 p-4 dark:bg-white/[0.02]">
            <p>{e.note}</p><Parameters endpoint={e} />
            {e.body && <CodeBlock label="请求体 JSON 示例" value={JSON.stringify(e.body, null, 2)} />}
            <CodeBlock label={typeof e.response === 'string' ? '响应流格式（节选）' : '响应 JSON 示例（字段节选）'} value={typeof e.response === 'string' ? e.response : JSON.stringify(e.response, null, 2)} />
            <CodeBlock label="cURL 命令" value={endpointCurl(e, base, domain)} />
            <div className="flex flex-wrap items-center gap-1.5">常见状态码 {e.statuses.map(status => <Badge key={status} variant={status < 300 ? 'success' : 'neutral'}>{status}</Badge>)}</div>
          </div>}
        </div>
      })}
    </div>
  </Section>
}
