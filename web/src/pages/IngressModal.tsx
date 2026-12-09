import { useEffect, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../api/client'
import { ingressEndpoint, useIngressSettings } from '../api/queries'
import type { IngressSettings } from '../api/types'
import { Modal } from '../components/ui/Modal'
import { Button } from '../components/ui/Button'
import { useToast } from '../components/ui/Toast'
import { formatFullDateTime } from '../lib/format'

type ModalProps = { username: string; onClose: () => void }

export function IngressModal({ username, onClose }: ModalProps) {
  const query = useIngressSettings(username)
  const { refetch } = query
  useEffect(() => { void refetch({ cancelRefetch: false }) }, [refetch])
  return <Modal open onClose={onClose} title="邮局入口设置">
    {query.data ? <IngressForm settings={query.data} username={username} onClose={onClose} />
      : query.isError ? <p role="alert">{query.error.message} <Button onClick={() => void query.refetch()}>重试</Button></p>
      : <p>正在读取入口设置…</p>}
  </Modal>
}

function IngressForm({ username, settings, onClose }: ModalProps & { settings: IngressSettings }) {
  const [dirtyMx, setHost] = useState<{ base: string; value: string }>()
  const [dirtyMode, setMode] = useState<{ base: string; value: IngressSettings['ipMode'] }>()
  const [dirtyManual, setManual] = useState<{ base: string; value: string }>()
  const mxHost = dirtyMx?.value ?? settings.mxHost
  const ipMode = dirtyMode?.value ?? settings.ipMode
  const manualAddresses = dirtyManual?.value ?? settings.manualAddresses
  const conflict = (dirtyMx && dirtyMx.base !== settings.mxHost && mxHost !== settings.mxHost)
    || (dirtyMode && dirtyMode.base !== settings.ipMode && ipMode !== settings.ipMode)
    || (dirtyManual && dirtyManual.base !== settings.manualAddresses && manualAddresses !== settings.manualAddresses)
  const toast = useToast()
  const client = useQueryClient()
  const mutation = useMutation({
    mutationFn: (action: 'save' | 'detect') => action === 'detect'
      ? api<IngressSettings>(`${ingressEndpoint}/detect`, 'POST', {})
      : api<IngressSettings>(ingressEndpoint, 'PUT', { mxHost, ipMode, manualAddresses, expectedUpdatedAt: settings.updatedAt }),
    onSuccess: async (result, action) => {
      client.setQueryData(['ingress', username], result)
      await Promise.all(['ingress', 'domains', 'dns', 'overview'].map(key => client.invalidateQueries({ queryKey: [key] })))
      toast.success(action === 'detect' ? '已刷新服务器公网 IP' : '邮局入口设置已保存')
      if (action === 'save') onClose()
    },
    onError: (err, action) => { if (action === 'detect') toast.error('公网 IP 探测失败', err.message) },
  })
  const inputClass = 'mt-1 block w-full rounded-lg border border-zinc-300 bg-transparent px-3 py-2 font-mono dark:border-zinc-700'
  const autoAddresses = settings.detectedAddresses || settings.envAddresses
  return <form className="space-y-4 text-sm" onSubmit={e => { e.preventDefault(); if (!conflict) mutation.mutate('save') }}>
    <label className="block">MX 收信主机名
      <input className={inputClass} placeholder={settings.envMxHost} value={mxHost} maxLength={253} onChange={e => setHost({ base: settings.mxHost, value: e.target.value })} />
    </label>
    <p className="text-xs text-zinc-500">留空使用启动配置 MCMS_MX_HOST。</p>
    <aside className="space-y-1 rounded-lg bg-amber-500/10 p-3 text-xs leading-relaxed">
      <strong>TLS 证书提示</strong>
      <p>外部邮局经 25 端口 STARTTLS 加密收信时会校验 MX 主机名对应的 TLS 证书。所有接入域名共用同一 MX 入口时，新域名无需单独申请证书；若将 MX 修改为其他主机名，请确保 Stalwart 的 25 端口 TLS 证书已包含新主机名。</p>
    </aside>
    <fieldset className="flex flex-wrap gap-3"><legend className="mb-2 font-medium">服务器公网 IP 获取方式</legend>
      <label><input type="radio" name="ipMode" checked={ipMode === 'auto'} onChange={() => setMode({ base: settings.ipMode, value: 'auto' })} /> 自动探测本机公网 IP</label>
      <label><input type="radio" name="ipMode" checked={ipMode === 'manual'} onChange={() => setMode({ base: settings.ipMode, value: 'manual' })} /> 手动指定 IPv4 / IPv6</label>
    </fieldset>
    {ipMode === 'auto' ? <div className="space-y-2 text-xs">
      <p>{settings.detectedAddresses ? `最近探测：${settings.detectedAddresses}` : settings.envAddresses ? `尚未探测到公网 IP，使用启动配置：${settings.envAddresses}` : '尚无可用公网 IP'}</p>
      {settings.detectedAt && <p>{formatFullDateTime(settings.detectedAt)}</p>}
      <Button size="sm" variant="outline" disabled={mutation.isPending} onClick={() => mutation.mutate('detect')}>立即重新探测</Button>
    </div> : <label className="block">IPv4 / IPv6 地址（多个地址用逗号分隔）
      <input className={inputClass} placeholder="例如 8.163.44.53" value={manualAddresses} onChange={e => setManual({ base: settings.manualAddresses, value: e.target.value })} />
    </label>}
    {conflict && <p role="alert">正在编辑的字段已被修改，请重新打开设置以确认最新值。</p>}
    {mutation.isError && <p role="alert" className="text-xs text-rose-600">{mutation.error.message}</p>}
    <div className="rounded-lg bg-indigo-500/10 p-3 text-xs leading-relaxed">
      <p>MX：{mxHost.trim() || settings.envMxHost} → A / AAAA：{(ipMode === 'manual' ? manualAddresses.trim() : autoAddresses) || '未设置'}</p>
      <p>保存后立即更新所有接入域名的推荐 DNS 记录，无需重启容器。</p>
    </div>
    <div className="flex justify-end gap-2"><Button variant="outline" onClick={onClose}>取消</Button><Button type="submit" disabled={mutation.isPending || !!conflict}>保存</Button></div>
  </form>
}
