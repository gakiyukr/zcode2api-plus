/* 代理設定頁：線路清單、目前出口測試、新增／編輯／刪除／測試線路（含 WARP 與 VPN Gate 出口） */
import { Activity, Globe, Pencil, Plus, Trash2, Zap } from 'lucide-react'
import { useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'
import { useConfirm } from '@/components/confirm'
import { Empty, PanelCard } from '@/components/panel'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { api, errMsg } from '@/lib/api'
import { proxyScheme } from '@/lib/format'
import type { EgressInfo, ProxyProfile, VPNGateCountry } from '@/lib/types'

interface ProxiesResponse {
  profiles: ProxyProfile[]
}

/* 目前出口測試狀態 */
type CurrentResult =
  | { state: 'idle' }
  | { state: 'testing' }
  | { state: 'ok'; main: string; sub: string }
  | { state: 'error'; text: string }

/* 單線路測試結果 */
interface RowResult {
  state: 'testing' | 'ok' | 'error'
  text: string
}

type ProxyKind = 'url' | 'warp' | 'vpngate'
type WarpHelperKind = 'builtin' | 'custom' | 'vpngate'

const WARP_COUNTRIES: [string, string][] = [
  ['', '預設（由 WARP 自動分配）'],
  ['us', '美國 (US)'],
  ['de', '德國 (DE)'],
  ['fi', '芬蘭 (FI)'],
  ['nl', '荷蘭 (NL)'],
  ['gb', '英國 (GB)'],
  ['my', '馬來西亞 (MY)'],
]

const WARP_STATUS: Record<string, string> = {
  starting: '啟動中',
  connecting: '連線中',
  connected: '已連線',
  error: '連線失敗',
  stopped: '已停止',
}

function maskUrl(url: string): string {
  return String(url || '').replace(/\/\/([^@/]+)@/, '//***@')
}

function formatProbe(d: EgressInfo): string {
  return [d.ip, d.asn, d.operator, d.latency_ms != null ? d.latency_ms + ' ms' : ''].filter(Boolean).join(' · ')
}

function countryLabel(d: EgressInfo): string {
  return [d.country_code, d.country].filter(Boolean).join(' ')
}

function isWarp(p: ProxyProfile): boolean {
  return p.kind === 'warp'
}

function isVPNGate(p: ProxyProfile): boolean {
  return p.kind === 'vpngate'
}

function warpSubtitle(p: ProxyProfile): string {
  const country = p.warp?.country ? p.warp.country.toUpperCase() : '預設'
  const exit = p.exit_country ? ` → ${p.exit_country.toUpperCase()}` : ''
  const helper = p.warp?.helper_kind === 'vpngate' ? ' · 前置 VPN Gate' : ''
  return `WARP · ${country}${helper}${exit} · ${maskUrl(p.url)}`
}

function vpnGateSubtitle(p: ProxyProfile): string {
  const country = p.vpngate?.country ? p.vpngate.country.toUpperCase() : '自動'
  const server = p.vpngate?.server ? ` · ${p.vpngate.server}` : ''
  const exit = p.exit_country ? ` → ${p.exit_country.toUpperCase()}` : ''
  return `VPN Gate · ${country}${server}${exit} · ${maskUrl(p.url)}`
}

function statusText(p: ProxyProfile): string {
  const state = p.status || 'stopped'
  const base = WARP_STATUS[state] || state
  if (state === 'connected' && p.exit_ip) {
    return `${base} · ${p.exit_country || ''} ${p.exit_ip}${p.server_ip ? `（節點 ${p.server_ip}）` : ''}`.trim()
  }
  if (state === 'error' && p.last_error) return `${base}：${p.last_error}`
  return base
}

export function ProxiesPage() {
  const qc = useQueryClient()
  const { confirm, element: confirmElement } = useConfirm()

  const { data } = useQuery({
    queryKey: ['proxies'],
    queryFn: () => api<ProxiesResponse>('GET', '/proxies'),
    refetchInterval: (q) => {
      const ps = (q.state.data as ProxiesResponse | undefined)?.profiles ?? []
      return ps.some((p) => (isWarp(p) || isVPNGate(p)) && (p.status === 'starting' || p.status === 'connecting'))
        ? 2000
        : false
    },
  })
  const profiles = data?.profiles ?? []

  const [current, setCurrent] = useState<CurrentResult>({ state: 'idle' })
  const [testingCurrent, setTestingCurrent] = useState(false)
  const [rowResults, setRowResults] = useState<Record<string, RowResult>>({})
  const testSeqRef = useRef<Record<string, number>>({})

  const [modalOpen, setModalOpen] = useState(false)
  const [editingId, setEditingId] = useState('')
  const [kind, setKind] = useState<ProxyKind>('url')
  const [name, setName] = useState('')
  const [url, setUrl] = useState('')
  const [country, setCountry] = useState('')
  const [helperKind, setHelperKind] = useState<WarpHelperKind>('builtin')
  const [helper, setHelper] = useState('')
  const [server, setServer] = useState('')
  const [saving, setSaving] = useState(false)

  const needCountries = modalOpen && (kind === 'vpngate' || (kind === 'warp' && helperKind === 'vpngate'))
  const { data: countryData } = useQuery({
    queryKey: ['vpngate-countries'],
    queryFn: () => api<{ countries: VPNGateCountry[] }>('GET', '/proxies/countries'),
    enabled: needCountries,
    retry: false,
  })
  const vpnGateCountries = countryData?.countries ?? []

  function invalidate() {
    void qc.invalidateQueries({ queryKey: ['proxies'] })
  }

  function openModal(p?: ProxyProfile, nextKind?: ProxyKind) {
    setEditingId(p?.id ?? '')
    setKind(p ? (isWarp(p) ? 'warp' : isVPNGate(p) ? 'vpngate' : 'url') : (nextKind ?? 'url'))
    setName(p?.name ?? '')
    setUrl(p?.url ?? '')
    setCountry(p ? (p.warp?.country ?? p.vpngate?.country ?? '') : '')
    setHelperKind(((p?.warp?.helper_kind as WarpHelperKind) || 'builtin'))
    setHelper(p?.warp?.helper ?? '')
    setServer(p?.vpngate?.server ?? '')
    setModalOpen(true)
  }

  async function save() {
    if (kind === 'url' && !url.trim()) {
      toast.error('請輸入代理地址')
      return
    }
    setSaving(true)
    try {
      if (kind === 'warp') {
        const payload = {
          name: name.trim(),
          country,
          helper_kind: helperKind,
          helper: helper.trim(),
          enabled: true,
        }
        if (editingId) {
          await api('PUT', '/proxies/' + encodeURIComponent(editingId), payload)
        } else {
          await api('POST', '/proxies', { kind: 'warp', ...payload })
        }
        toast.success(editingId ? 'WARP 出口已更新' : 'WARP 出口已建立')
      } else if (kind === 'vpngate') {
        const payload = {
          name: name.trim(),
          country: country.trim().toUpperCase(),
          server: server.trim(),
          enabled: true,
        }
        if (editingId) {
          await api('PUT', '/proxies/' + encodeURIComponent(editingId), payload)
        } else {
          await api('POST', '/proxies', { kind: 'vpngate', ...payload })
        }
        toast.success(editingId ? 'VPN Gate 出口已更新' : 'VPN Gate 出口已建立')
      } else {
        await api(editingId ? 'PUT' : 'POST', editingId ? '/proxies/' + encodeURIComponent(editingId) : '/proxies', {
          name: name.trim(),
          url: url.trim(),
          enabled: true,
        })
        toast.success(editingId ? '代理已更新' : '代理已建立')
      }
      setModalOpen(false)
      invalidate()
    } catch (e) {
      toast.error('儲存失敗：' + errMsg(e))
    } finally {
      setSaving(false)
    }
  }

  function deleteProxy(p: ProxyProfile) {
    confirm({
      title: isWarp(p) ? '刪除 WARP 出口' : isVPNGate(p) ? '刪除 VPN Gate 出口' : '刪除代理',
      danger: true,
      description: (
        <>
          確認刪除 <code className="rounded bg-muted px-1 py-0.5">{p.name}</code>？使用此線路的帳號將切換為直連。
        </>
      ),
      onConfirm: async () => {
        try {
          await api('DELETE', '/proxies/' + encodeURIComponent(p.id))
          toast.success(isWarp(p) ? 'WARP 出口已刪除' : isVPNGate(p) ? 'VPN Gate 出口已刪除' : '代理已刪除')
          invalidate()
        } catch (e) {
          toast.error('刪除失敗：' + errMsg(e))
        }
      },
    })
  }

  async function testProxy(p: ProxyProfile) {
    if (rowResults[p.id]?.state === 'testing') return
    const seq = (testSeqRef.current[p.id] ?? 0) + 1
    testSeqRef.current[p.id] = seq
    setRowResults((m) => ({ ...m, [p.id]: { state: 'testing', text: '正在測試線路…' } }))
    try {
      const d = await api<EgressInfo>('POST', '/proxies/' + encodeURIComponent(p.id) + '/test')
      if (testSeqRef.current[p.id] !== seq) return
      setRowResults((m) => ({ ...m, [p.id]: { state: 'ok', text: formatProbe(d) } }))
      toast.success('代理線路正常')
    } catch (e) {
      if (testSeqRef.current[p.id] !== seq) return
      setRowResults((m) => ({ ...m, [p.id]: { state: 'error', text: errMsg(e) } }))
      toast.error('代理測試失敗：' + errMsg(e))
    }
  }

  async function testCurrentLine() {
    setTestingCurrent(true)
    setCurrent({ state: 'testing' })
    try {
      const d = await api<EgressInfo>('POST', '/proxies/test-current')
      setCurrent({
        state: 'ok',
        main: [d.ip, d.asn, d.operator].filter(Boolean).join(' · '),
        sub: [countryLabel(d), d.latency_ms != null ? d.latency_ms + ' ms' : '', d.source ? '來源 ' + d.source : '']
          .filter(Boolean)
          .join(' · '),
      })
      toast.success('目前線路查詢完成')
    } catch (e) {
      setCurrent({ state: 'error', text: errMsg(e) })
      toast.error('目前線路測試失敗：' + errMsg(e))
    } finally {
      setTestingCurrent(false)
    }
  }

  const countryOptions = (
    <datalist id="vpngate-country-list">
      {vpnGateCountries.map((c) => (
        <option key={c.code} value={c.code}>
          {c.name}（{c.servers} 節點，最低 {c.best_ping_ms} ms）
        </option>
      ))}
    </datalist>
  )

  return (
    <div className="mx-auto flex w-full max-w-6xl flex-col gap-6">
      {/* 頁首 */}
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight">代理設定</h1>
          <p className="text-sm text-muted-foreground">集中管理 HTTP／SOCKS5、WARP 與 VPN Gate 出口線路</p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button variant="outline" size="sm" onClick={() => void testCurrentLine()} disabled={testingCurrent}>
            <Activity /> 測試目前線路
          </Button>
          <Button variant="outline" size="sm" onClick={() => openModal(undefined, 'vpngate')}>
            <Zap /> 新增 VPN Gate
          </Button>
          <Button variant="outline" size="sm" onClick={() => openModal(undefined, 'warp')}>
            <Globe /> 新增 WARP
          </Button>
          <Button size="sm" onClick={() => openModal(undefined, 'url')}>
            <Plus /> 新增代理
          </Button>
        </div>
      </div>

      {/* 伺服器目前出口 */}
      <div
        aria-live="polite"
        className={
          'flex items-center gap-3 rounded-xl border bg-card px-4 py-3 ' +
          (current.state === 'error' ? 'border-destructive/40' : '')
        }
      >
        <span
          className={
            'size-2.5 shrink-0 rounded-full ' +
            (current.state === 'ok'
              ? 'bg-emerald-500'
              : current.state === 'error'
                ? 'bg-red-500'
                : current.state === 'testing'
                  ? 'animate-pulse bg-amber-500'
                  : 'bg-muted-foreground/30')
          }
        />
        <div className="min-w-0 flex-1 leading-tight">
          <span className="block text-xs text-muted-foreground">伺服器目前出口</span>
          <strong className="block truncate text-sm">
            {current.state === 'ok'
              ? current.main
              : current.state === 'testing'
                ? '正在查詢出口…'
                : current.state === 'error'
                  ? '出口查詢失敗'
                  : '尚未測試'}
          </strong>
          <small className="block truncate text-xs text-muted-foreground">
            {current.state === 'ok'
              ? current.sub
              : current.state === 'testing'
                ? '正在連線至 IP 查詢服務'
                : current.state === 'error'
                  ? current.text
                  : '透過 ip.sb 等服務查詢公網 IP 與 ASN'}
          </small>
        </div>
      </div>

      {/* 線路清單＋連線格式說明 */}
      <div className="grid gap-4 lg:grid-cols-5">
        <PanelCard title="代理線路" subtitle="建立後可在帳號設定中選用" badge={`${profiles.length} 條線路`} className="lg:col-span-3">
          {profiles.length ? (
            <div className="flex flex-col divide-y">
              {profiles.map((p) => {
                const result = rowResults[p.id]
                return (
                  <div key={p.id} className="flex flex-wrap items-center gap-3 py-3 first:pt-0 last:pb-0">
                    <span className="flex size-9 shrink-0 items-center justify-center rounded-lg bg-muted text-muted-foreground [&>svg]:size-4">
                      {isWarp(p) ? <Globe /> : isVPNGate(p) ? <Zap /> : <Activity />}
                    </span>
                    <div className="min-w-0 flex-1 leading-tight">
                      <strong className="block truncate text-sm">{p.name}</strong>
                      <small className="block truncate font-mono text-xs text-muted-foreground">
                        {isWarp(p) ? warpSubtitle(p) : isVPNGate(p) ? vpnGateSubtitle(p) : maskUrl(p.url)}
                      </small>
                      {(isWarp(p) || isVPNGate(p)) && (
                        <em
                          className={
                            'mt-0.5 block truncate text-xs not-italic ' +
                            (p.status === 'connected'
                              ? 'text-emerald-600'
                              : p.status === 'error'
                                ? 'text-destructive'
                                : 'text-muted-foreground')
                          }
                        >
                          {statusText(p)}
                        </em>
                      )}
                      {result && (
                        <em
                          className={
                            'mt-0.5 block truncate text-xs not-italic ' +
                            (result.state === 'ok'
                              ? 'text-emerald-600'
                              : result.state === 'error'
                                ? 'text-destructive'
                                : 'text-muted-foreground')
                          }
                        >
                          {result.text}
                        </em>
                      )}
                    </div>
                    <span
                      className={
                        'rounded-md px-2 py-1 text-xs font-medium ' +
                        (isWarp(p) ? 'bg-cyan-100 text-cyan-700' : isVPNGate(p) ? 'bg-violet-100 text-violet-700' : 'bg-muted')
                      }
                    >
                      {isWarp(p) ? 'WARP' : isVPNGate(p) ? 'VPN GATE' : proxyScheme(p.url)}
                    </span>
                    <span
                      className={
                        'flex items-center gap-1.5 rounded-full px-2.5 py-1 text-xs ' +
                        (p.enabled ? 'bg-emerald-100 text-emerald-700' : 'bg-muted text-muted-foreground')
                      }
                    >
                      <span className={'size-1.5 rounded-full ' + (p.enabled ? 'bg-emerald-500' : 'bg-muted-foreground/50')} />
                      {p.enabled ? '啟用' : '停用'}
                    </span>
                    <span className="flex gap-0.5">
                      <Button variant="ghost" size="icon-sm" title="測試線路" onClick={() => void testProxy(p)}>
                        <Activity />
                      </Button>
                      <Button variant="ghost" size="icon-sm" title="編輯" onClick={() => openModal(p)}>
                        <Pencil />
                      </Button>
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        className="text-destructive hover:text-destructive"
                        title="刪除"
                        onClick={() => deleteProxy(p)}
                      >
                        <Trash2 />
                      </Button>
                    </span>
                  </div>
                )
              })}
            </div>
          ) : (
            <Empty>尚未建立代理線路</Empty>
          )}
        </PanelCard>

        <PanelCard title="連線格式" subtitle="支援帶認證的代理、內建 WARP 與 VPN Gate" className="lg:col-span-2">
          <div className="flex flex-col gap-3">
            {(
              [
                ['HTTP', 'http://host:port', 'bg-blue-100 text-blue-700'],
                ['S5', 'socks5://host:port', 'bg-violet-100 text-violet-700'],
                ['AUTH', 'http://user:pass@host:port', 'bg-amber-100 text-amber-700'],
                ['WARP', 'Cloudflare WARP', 'bg-cyan-100 text-cyan-700'],
                ['VGATE', 'VPN Gate OpenVPN', 'bg-violet-100 text-violet-700'],
              ] as [string, string, string][]
            ).map(([mark, sample, cls]) => (
              <div key={mark} className="flex items-center gap-3">
                <span className={'w-14 shrink-0 rounded-md px-2 py-1 text-center text-xs font-semibold ' + cls}>{mark}</span>
                <code className="truncate rounded-md bg-muted px-2.5 py-1.5 font-mono text-xs">{sample}</code>
              </div>
            ))}
            <p className="rounded-lg bg-muted/60 px-3 py-2 text-xs text-muted-foreground">
              手動代理僅接受 HTTP、HTTPS、SOCKS4、SOCKS5 地址，可包含 user:pass 認證。WARP 由程式直接註冊並建立 MASQUE 隧道；
              VPN Gate 從公開志工清單挑選節點建立 OpenVPN 隧道，可作為直接出口，也可作為 WARP 指定國家時的前置通道。
            </p>
          </div>
        </PanelCard>
      </div>

      {/* 新增／編輯代理對話框 */}
      <Dialog open={modalOpen} onOpenChange={setModalOpen}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>
              {kind === 'warp'
                ? editingId ? '編輯 WARP 出口' : '新增 WARP 出口'
                : kind === 'vpngate'
                  ? editingId ? '編輯 VPN Gate 出口' : '新增 VPN Gate 出口'
                  : editingId ? '編輯代理出口' : '新增代理出口'}
            </DialogTitle>
            <DialogDescription>
              {kind === 'warp'
                ? '向 Cloudflare 註冊免費 WARP 帳號，經 MASQUE 隧道提供本機 SOCKS5 出口。'
                : kind === 'vpngate'
                  ? '從 VPN Gate 公開志工清單選擇節點，經 OpenVPN 隧道提供本機 SOCKS5 出口。'
                  : '支援帶認證的 HTTP／SOCKS5 地址。'}
            </DialogDescription>
          </DialogHeader>
          <div className="flex flex-col gap-4">
            <div className="flex flex-col gap-2">
              <Label htmlFor="proxy-name">名稱</Label>
              <Input
                id="proxy-name"
                placeholder={kind === 'warp' ? '例如：WARP 美國' : kind === 'vpngate' ? '例如：VPN Gate 日本' : '例如：香港出口 1'}
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
            </div>

            {kind === 'warp' ? (
              <>
                <div className="flex flex-col gap-2">
                  <Label htmlFor="warp-helper-kind">前置通道（指定國家時使用）</Label>
                  <select
                    id="warp-helper-kind"
                    className="h-9 rounded-md border border-input bg-background px-3 text-sm"
                    value={helperKind}
                    onChange={(e) => setHelperKind(e.target.value as WarpHelperKind)}
                  >
                    <option value="builtin">內建 IPv6 端點</option>
                    <option value="custom">自訂輔助端點</option>
                    <option value="vpngate">VPN Gate 節點</option>
                  </select>
                </div>
                {helperKind === 'builtin' ? (
                  <div className="flex flex-col gap-2">
                    <Label htmlFor="warp-country">出口國家</Label>
                    <select
                      id="warp-country"
                      className="h-9 rounded-md border border-input bg-background px-3 text-sm"
                      value={country}
                      onChange={(e) => setCountry(e.target.value)}
                    >
                      {WARP_COUNTRIES.map(([code, label]) => (
                        <option key={code} value={code}>
                          {label}
                        </option>
                      ))}
                    </select>
                    <p className="text-xs text-muted-foreground">
                      經內建 IPv6 輔助端點建立 WARP 工作階段，再遷移到官方端點；需要主機具備 IPv6。
                    </p>
                  </div>
                ) : (
                  <>
                    <div className="flex flex-col gap-2">
                      <Label htmlFor="warp-country">出口國家代碼</Label>
                      <Input
                        id="warp-country"
                        list={helperKind === 'vpngate' ? 'vpngate-country-list' : undefined}
                        placeholder={helperKind === 'vpngate' ? '例如 JP、US' : '例如 jp、us'}
                        value={country}
                        onChange={(e) => setCountry(e.target.value)}
                      />
                      {helperKind === 'vpngate' && countryOptions}
                      <p className="text-xs text-muted-foreground">
                        {helperKind === 'vpngate'
                          ? '先經該國 VPN Gate 節點建立 WARP 工作階段，遷移後改為直連 Cloudflare 官方端點。'
                          : '自訂輔助端點需要同時填寫國家代碼（用於核對出口）。'}
                      </p>
                    </div>
                    <div className="flex flex-col gap-2">
                      <Label htmlFor="warp-helper">
                        {helperKind === 'vpngate' ? '指定 VPN Gate 節點（可選）' : '自訂輔助端點'}
                      </Label>
                      <Input
                        id="warp-helper"
                        placeholder={helperKind === 'vpngate' ? 'IP 或主機名稱，留空自動挑選' : 'IPv6 位址或主機名稱'}
                        autoComplete="off"
                        value={helper}
                        onChange={(e) => setHelper(e.target.value)}
                      />
                    </div>
                  </>
                )}
              </>
            ) : kind === 'vpngate' ? (
              <>
                <div className="flex flex-col gap-2">
                  <Label htmlFor="vpngate-country">出口國家代碼（可留空自動）</Label>
                  <Input
                    id="vpngate-country"
                    list="vpngate-country-list"
                    placeholder="例如 JP、KR、US；留空自動挑選"
                    value={country}
                    onChange={(e) => setCountry(e.target.value)}
                  />
                  {countryOptions}
                </div>
                <div className="flex flex-col gap-2">
                  <Label htmlFor="vpngate-server">指定節點（可選）</Label>
                  <Input
                    id="vpngate-server"
                    placeholder="IP 或主機名稱，留空自動挑選"
                    autoComplete="off"
                    value={server}
                    onChange={(e) => setServer(e.target.value)}
                  />
                </div>
              </>
            ) : (
              <div className="flex flex-col gap-2">
                <Label htmlFor="proxy-url">地址</Label>
                <Input
                  id="proxy-url"
                  placeholder="http://host:port 或 socks5://host:port"
                  autoComplete="off"
                  value={url}
                  onChange={(e) => setUrl(e.target.value)}
                />
                <p className="text-xs text-muted-foreground">僅接受 HTTP、HTTPS、SOCKS4、SOCKS5 代理地址，可包含 user:pass 認證。</p>
              </div>
            )}
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setModalOpen(false)}>取消</Button>
            <Button disabled={saving} onClick={() => void save()}>
              {!editingId && kind !== 'url' ? '建立出口' : '儲存'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {confirmElement}
    </div>
  )
}
