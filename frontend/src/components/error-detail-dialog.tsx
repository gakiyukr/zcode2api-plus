/* 全域詳細錯誤對話框：顯示完整錯誤訊息、HTTP 狀態與原始回應，可複製 */
import { useEffect, useState } from 'react'
import { Copy } from 'lucide-react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { closeErrorDetail, subscribeErrorDetail, type ErrorDetailState } from '@/lib/error-detail'

export function ErrorDetailDialog() {
  const [state, setState] = useState<ErrorDetailState | null>(null)

  useEffect(() => subscribeErrorDetail(setState), [])

  async function copyDetail() {
    if (!state) return
    const text = `${state.title}\n時間：${state.time}\n訊息：${state.message}\n\n${state.detail}`
    try {
      await navigator.clipboard.writeText(text)
      toast.success('已複製詳細資訊')
    } catch {
      toast.error('複製失敗')
    }
  }

  return (
    <Dialog
      open={!!state}
      onOpenChange={(open) => {
        if (!open) closeErrorDetail()
      }}
    >
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>詳細錯誤</DialogTitle>
          <DialogDescription>
            {state?.title}
            {state?.time ? ` · ${state.time}` : ''}
          </DialogDescription>
        </DialogHeader>
        {state ? (
          <div className="grid min-w-0 gap-3">
            <p className="text-sm font-medium break-words">{state.message}</p>
            <pre className="max-h-[50vh] overflow-auto rounded-md border bg-muted p-3 font-mono text-xs leading-relaxed break-words whitespace-pre-wrap">
              {state.detail}
            </pre>
          </div>
        ) : null}
        <DialogFooter>
          <Button variant="outline" onClick={() => void copyDetail()}>
            <Copy className="size-4" />
            複製詳細資訊
          </Button>
          <Button onClick={closeErrorDetail}>關閉</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
