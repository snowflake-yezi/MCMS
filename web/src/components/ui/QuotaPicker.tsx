import { useState } from 'react'
import { formatBytes } from '../../lib/format'
import { Button } from './Button'

const MB = 1024 * 1024
const MAX_QUOTA_BYTES = 10 * 1024 ** 4
const presets = [0, 500, 1024, 5120, 10240]
const globalPresets = [0, 500, 1024, 2048, 5120, 10240]
export const quotaLabel = (bytes: number) => bytes === 0 ? '不限制' : formatBytes(bytes).replace('.0 ', ' ')

export function useQuotaChoice(initial: number | null, global = false) {
  const options = global ? globalPresets : presets
  const known = initial !== null && options.includes(initial / MB)
  const [mode, setMode] = useState(initial === null ? 'inherit' : known ? String(initial / MB) : 'custom')
  const [custom, setCustom] = useState(initial !== null && !known ? String(initial / MB) : '')
  const value = mode === 'inherit' ? null : Math.round(Number(mode === 'custom' ? custom : mode) * MB)
  const valid = value === null || (Number.isSafeInteger(value) && value <= MAX_QUOTA_BYTES && (mode !== 'custom' || value > 0))
  return { options, mode, setMode, custom, setCustom, value, valid }
}

export function QuotaPicker({ choice, inheritLabel, label }: {
  choice: ReturnType<typeof useQuotaChoice>
  inheritLabel?: string
  label: string
}) {
  const options = choice.options.map(mb => [String(mb), quotaLabel(mb * MB)])
  if (inheritLabel) options.unshift(['inherit', inheritLabel])
  options.push(['custom', '自定义'])
  return <fieldset className="space-y-2">
    <legend className="text-xs font-semibold">{label}</legend>
    <div className="flex flex-wrap gap-1.5">
      {options.map(([key, text]) => <Button key={key} size="xs" aria-pressed={choice.mode === key}
        variant={choice.mode === key ? 'secondary' : 'outline'} onClick={() => choice.setMode(key)}>{text}</Button>)}
    </div>
    {choice.mode === 'custom' && <label className="flex items-center gap-2 text-xs text-zinc-500">自定义 MB
      <input type="number" min="0" step="any" aria-invalid={!choice.valid} value={choice.custom}
        onChange={e => choice.setCustom(e.target.value)} className="h-8 w-32 rounded-lg border border-zinc-200 bg-transparent px-2 tabular-nums dark:border-white/[0.08]" />
      上限 10 TB
      {!choice.valid && '请输入大于 0 的有效配额'}
    </label>}
  </fieldset>
}
