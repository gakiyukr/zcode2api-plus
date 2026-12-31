/* 操作日誌頁：顯示後台寫入類操作與錯誤，支援級別/關鍵字篩選、檢視詳細錯誤與清除 */
import { useCallback, useEffect, useState } from 'react'
import { Eye, Loader2, RefreshCw, ScrollText, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { useConfirm } from '@/components/confirm'
import { api } from '@/lib/api'
import { openErrorDetail, toastError } from '@/lib/error-detail'
import type { OperationLog, OperationLogsResponse } from '@/lib/types'

const LEVEL_LABEL: Record<string, string> = { info: '資訊', warn: '警告', error: '錯誤' }

function formatTime(value: string): string {
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return value || '—'
  return d.toLocaleString('zh-TW', { hour12: false })
}

function levelBadgeClass(level: string): string {
  if (level === 'error') return 'bg-red-100 text-red-700'
  if (level === 'warn') return 'bg-amber-100 text-amber-700'
  return 'bg-blue-100 text-blue-700'
}

export function LogsPage() {
  const [items, setItems] = useState<OperationLog[]>([])
  const [level, setLevel] = useState('all')
  const [query, setQuery] = useState('')
  const [loading, setLoading] = useState(true)
  const { confirm, element: confirmElement } = useConfirm()

  const load = useCallback(
    async (silent = false) => {
      if (!silent) setLoading(true)
      try {
        const params = new URLSearchParams({ limit: '200' })
        if (level !== 'all') params.set('level', level)
        if (query.trim()) params.set('q', query.trim())
        const data = await api<OperationLogsResponse>('GET', `/logs?${params.toString()}`)
        setItems(data.items ?? [])
      } catch (e) {
        toastError('載入操作日誌失敗', e)
      } finally {
        setLoading(false)
      }
    },
    [level, query],
  )

  useEffect(() => {
    const timer = window.setTimeout(() => void load(), query.trim() ? 250 : 0)
    return () => window.clearTimeout(timer)
  }, [load, query])

  function showDetail(log: OperationLog) {
    const detail = [
      `時間：${formatTime(log.time)}`,
      `級別：${LEVEL_LABEL[log.level] ?? log.level}`,
      `操作：${log.action}`,
      `目標：${log.target || '—'}`,
      `狀態：${log.status === 'ok' ? '成功' : '失敗'}`,
      `訊息：${log.message || '—'}`,
      '',
      '詳細內容：',
      log.detail || '（無）',
    ].join('\n')
    openErrorDetail(`操作日誌 #${log.id} · ${log.action}`, log.message || log.action, detail)
  }

  function clearLogs() {
    confirm({
      title: '清除操作日誌',
      description: '確定要清除全部操作日誌嗎？此操作無法復原。',
      confirmText: '清除',
      danger: true,
      onConfirm: async () => {
        try {
          await api('DELETE', '/logs')
          setItems([])
          toast.success('已清除操作日誌')
        } catch (e) {
          toastError('清除操作日誌失敗', e)
        }
      },
    })
  }

  return (
    <div className="flex flex-col gap-5">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight">操作日誌</h1>
          <p className="mt-1 text-sm text-muted-foreground">
            後台操作與錯誤的詳細記錄（最多保留最近 5,000 筆）
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button variant="outline" size="sm" disabled={loading} onClick={() => void load()}>
            {loading ? <Loader2 className="size-4 animate-spin" /> : <RefreshCw className="size-4" />}
            重新整理
          </Button>
          <Button variant="outline" size="sm" className="text-destructive" disabled={loading} onClick={clearLogs}>
            <Trash2 className="size-4" />
            清除日誌
          </Button>
        </div>
      </div>

      <Card>
        <CardContent className="flex flex-wrap items-center gap-3 p-4">
          <Input
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="搜尋操作、目標、訊息或詳細內容"
            className="w-full max-w-sm"
          />
          <Select value={level} onValueChange={setLevel}>
            <SelectTrigger className="w-36">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">全部級別</SelectItem>
              <SelectItem value="info">資訊</SelectItem>
              <SelectItem value="warn">警告</SelectItem>
              <SelectItem value="error">錯誤</SelectItem>
            </SelectContent>
          </Select>
          <span className="ml-auto text-xs text-muted-foreground">共 {items.length} 筆</span>
        </CardContent>
      </Card>

      <Card>
        <CardContent className="p-0">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="pl-4">時間</TableHead>
                <TableHead>級別</TableHead>
                <TableHead>操作</TableHead>
                <TableHead>目標</TableHead>
                <TableHead>狀態</TableHead>
                <TableHead>訊息</TableHead>
                <TableHead className="pr-4 text-right">詳細</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {items.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={7} className="h-32 text-center text-sm text-muted-foreground">
                    {loading ? (
                      <span className="inline-flex items-center gap-2">
                        <Loader2 className="size-4 animate-spin" />
                        載入中…
                      </span>
                    ) : (
                      <span className="inline-flex items-center gap-2">
                        <ScrollText className="size-4" />
                        尚無操作記錄
                      </span>
                    )}
                  </TableCell>
                </TableRow>
              ) : (
                items.map((log) => (
                  <TableRow key={log.id}>
                    <TableCell className="pl-4 text-xs whitespace-nowrap text-muted-foreground">
                      {formatTime(log.time)}
                    </TableCell>
                    <TableCell>
                      <Badge className={`border-0 ${levelBadgeClass(log.level)}`}>
                        {LEVEL_LABEL[log.level] ?? log.level}
                      </Badge>
                    </TableCell>
                    <TableCell className="text-sm font-medium whitespace-nowrap">{log.action}</TableCell>
                    <TableCell className="max-w-[180px] truncate text-sm" title={log.target}>
                      {log.target || '—'}
                    </TableCell>
                    <TableCell>
                      <Badge
                        variant={log.status === 'ok' ? 'secondary' : 'destructive'}
                        className={log.status === 'ok' ? 'border-0 bg-emerald-100 text-emerald-700' : 'border-0'}
                      >
                        {log.status === 'ok' ? '成功' : '失敗'}
                      </Badge>
                    </TableCell>
                    <TableCell className="max-w-[320px] truncate text-sm" title={log.message}>
                      {log.message || '—'}
                    </TableCell>
                    <TableCell className="pr-4 text-right">
                      <Button variant="ghost" size="sm" onClick={() => showDetail(log)}>
                        <Eye className="size-4" />
                        詳細
                      </Button>
                    </TableCell>
                  </TableRow>
                ))
              )}
            </TableBody>
          </Table>
        </CardContent>
      </Card>
      {confirmElement}
    </div>
  )
}
