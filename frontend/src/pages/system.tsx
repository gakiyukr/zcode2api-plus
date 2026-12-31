/* 系統頁：顯示目前執行的版本、建置資訊、執行期環境與資料庫位置 */
import { useQuery } from '@tanstack/react-query'
import { CheckCircle2, ExternalLink, Loader2, RefreshCw } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { api, errMsg } from '@/lib/api'
import type { SystemResponse } from '@/lib/types'

function formatBytes(value: number): string {
  if (!Number.isFinite(value) || value <= 0) return '—'
  const units = ['B', 'KiB', 'MiB', 'GiB']
  let size = value
  let index = 0
  while (size >= 1024 && index < units.length - 1) {
    size /= 1024
    index++
  }
  return `${size.toFixed(index === 0 ? 0 : 1)} ${units[index]}`
}

function formatUptime(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 0) return '—'
  const days = Math.floor(seconds / 86400)
  const hours = Math.floor((seconds % 86400) / 3600)
  const minutes = Math.floor((seconds % 3600) / 60)
  if (days > 0) return `${days} 天 ${hours} 小時 ${minutes} 分`
  if (hours > 0) return `${hours} 小時 ${minutes} 分`
  return `${minutes} 分`
}

function formatTime(value: string): string {
  if (!value) return '—'
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  return date.toLocaleString('zh-TW', { hour12: false })
}

export function SystemPage() {
  const { data: info, isLoading, isFetching, isError, error, refetch } = useQuery({
    queryKey: ['system'],
    queryFn: () => api<SystemResponse>('GET', '/system'),
  })

  const runtimeRows = info
    ? [
        ['版本', info.version || '—'],
        ['提交版本', info.commit || '—'],
        ['執行環境', `${info.go_version} (${info.os}/${info.arch})`],
        ['資料目錄', info.data_dir || '—'],
        ['資料庫', info.db_path || '—'],
        ['執行檔', info.executable || '—'],
        ['管理介面位址', info.base_url || window.location.origin],
        ['啟動時間', formatTime(info.started_at)],
        ['PID / CPU', `${info.pid} / ${info.num_cpu} 核心`],
      ]
    : []

  return (
    <div className="mx-auto flex w-full max-w-5xl flex-col gap-6">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight">系統</h1>
          <p className="text-sm text-muted-foreground">執行期資訊、資料庫位置與版本資訊</p>
        </div>
        <Button variant="outline" size="sm" onClick={() => void refetch()} disabled={isFetching}>
          {isFetching ? <Loader2 className="animate-spin" /> : <RefreshCw />}
          重新整理
        </Button>
      </div>

      {isLoading ? (
        <Card>
          <CardContent className="flex items-center justify-center gap-2 py-12 text-sm text-muted-foreground">
            <Loader2 className="animate-spin" /> 載入系統資訊…
          </CardContent>
        </Card>
      ) : isError ? (
        <Card>
          <CardContent className="flex flex-col items-center gap-3 py-12 text-sm text-muted-foreground">
            <span>載入系統資訊失敗：{errMsg(error)}</span>
            <Button variant="outline" size="sm" onClick={() => void refetch()}>重試</Button>
          </CardContent>
        </Card>
      ) : info ? (
        <>
          <Card>
            <CardContent className="grid gap-6 lg:grid-cols-[1.6fr_1fr_1fr_1fr] lg:items-center">
              <div>
                <div className="flex items-center gap-2 text-sm font-medium text-emerald-600">
                  <CheckCircle2 className="size-4" />
                  進程運行中
                </div>
                <p className="mt-3 text-3xl font-bold tracking-tight">{info.version || '—'}</p>
                <p className="mt-1 font-mono text-xs text-muted-foreground">
                  {info.commit || '—'} · {info.os}/{info.arch}
                </p>
              </div>
              <div>
                <p className="text-xs text-muted-foreground">運行時長</p>
                <p className="mt-1 text-lg font-semibold">{formatUptime(info.uptime_seconds)}</p>
              </div>
              <div>
                <p className="text-xs text-muted-foreground">資料庫大小</p>
                <p className="mt-1 text-lg font-semibold">{formatBytes(info.db_size)}</p>
              </div>
              <div>
                <p className="text-xs text-muted-foreground">記憶體 / Goroutines</p>
                <p className="mt-1 text-lg font-semibold">
                  {formatBytes(info.memory_alloc)} · {info.goroutines}
                </p>
              </div>
            </CardContent>
          </Card>

          <Card>
            <CardHeader className="flex flex-row flex-wrap items-center justify-between gap-2">
              <CardTitle>運行資訊</CardTitle>
              <span className="rounded-full bg-muted px-2.5 py-1 text-xs text-muted-foreground">
                {info.os}/{info.arch}
              </span>
            </CardHeader>
            <CardContent className="grid gap-1">
              {runtimeRows.map(([label, value]) => (
                <div
                  key={label}
                  className="grid gap-1 border-b py-2 last:border-0 sm:grid-cols-[150px_1fr] sm:gap-4"
                >
                  <span className="text-sm text-muted-foreground">{label}</span>
                  <span className="break-all font-mono text-xs sm:text-sm">{value || '—'}</span>
                </div>
              ))}
            </CardContent>
          </Card>

          <Card>
            <CardHeader className="flex flex-row flex-wrap items-center justify-between gap-2">
              <div>
                <CardTitle>版本資訊</CardTitle>
                <p className="mt-1 text-xs text-muted-foreground">目前實際執行的建置版本</p>
              </div>
              <Button asChild variant="outline" size="sm">
                <a
                  href="https://github.com/gakiyukr/zcode2api-plus/releases"
                  target="_blank"
                  rel="noreferrer"
                >
                  <ExternalLink /> GitHub Releases
                </a>
              </Button>
            </CardHeader>
            <CardContent className="grid gap-1">
              <div className="grid gap-1 border-b py-2 sm:grid-cols-[150px_1fr] sm:gap-4">
                <span className="text-sm text-muted-foreground">目前版本</span>
                <span className="font-mono text-sm font-semibold">{info.version || '—'}</span>
              </div>
              <div className="grid gap-1 py-2 sm:grid-cols-[150px_1fr] sm:gap-4">
                <span className="text-sm text-muted-foreground">提交版本</span>
                <span className="font-mono text-xs sm:text-sm">{info.commit || '—'}</span>
              </div>
            </CardContent>
          </Card>
        </>
      ) : null}
    </div>
  )
}
