import type { ReactNode } from 'react'
import { Card, CardContent, CardHeader, CardTitle } from '../ui/Card'
import { CopyButton } from '../ui/CopyButton'

export function Section({ title, action, children }: { title: string; action?: ReactNode; children: ReactNode }) {
  return <Card className="min-w-0">
    <CardHeader><CardTitle>{title}</CardTitle>{action}</CardHeader>
    <CardContent className="min-w-0 space-y-4">{children}</CardContent>
  </Card>
}

export function CodeBlock({ label, value }: { label: string; value: string }) {
  return <figure className="min-w-0 overflow-hidden rounded-lg border border-zinc-800 bg-[#101219] text-zinc-100">
    <figcaption className="flex items-center justify-between border-b border-white/10 px-3 py-1 font-mono text-xs text-zinc-300">
      {label}<CopyButton iconOnly label={`复制${label}`} value={value} className="hover:bg-white/10 hover:text-white" />
    </figcaption>
    <pre tabIndex={0} className="max-h-96 overflow-auto p-4 font-mono text-xs leading-6"><code>{value.split('\n').map((line, index) => (
      <span key={index} className={/^\s*(#|\/\/)/.test(line) ? 'text-emerald-300' : /^\s*(import |from |def |export |const |curl )/.test(line) ? 'text-sky-200' : undefined}>{index > 0 && '\n'}{line}</span>
    ))}</code></pre>
  </figure>
}

export function Pill({ active, children, onClick }: { active: boolean; children: ReactNode; onClick: () => void }) {
  return <button type="button" aria-pressed={active} onClick={onClick} className={'rounded-full border px-3 py-1.5 text-xs font-medium ' + (active
    ? 'border-indigo-500 bg-indigo-600 text-white' : 'border-zinc-200/80 hover:bg-zinc-100 dark:border-white/[0.08] dark:hover:bg-white/5')}>{children}</button>
}

export function ReferenceList({ entries }: { entries: Record<string, string> }) {
  return <dl className="divide-y divide-zinc-100 dark:divide-white/[0.06]">{Object.entries(entries).map(([term, detail]) => (
    <div key={term} className="flex flex-wrap items-baseline gap-x-3 py-2"><dt className="font-mono font-medium">{term}</dt><dd>{detail}</dd></div>
  ))}</dl>
}
