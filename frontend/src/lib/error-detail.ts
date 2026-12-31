/* 詳細錯誤對話框的全域狀態：任何頁面都能以 toastError / openErrorDetail 呼叫 */
import { toast } from 'sonner'
import { errDetail, errMsg } from '@/lib/api'

export interface ErrorDetailState {
  title: string
  message: string
  detail: string
  time: string
}

let current: ErrorDetailState | null = null
const listeners = new Set<(state: ErrorDetailState | null) => void>()

function emit() {
  for (const fn of listeners) fn(current)
}

export function subscribeErrorDetail(fn: (state: ErrorDetailState | null) => void): () => void {
  listeners.add(fn)
  fn(current)
  return () => {
    listeners.delete(fn)
  }
}

export function openErrorDetail(title: string, errorOrMessage: unknown, detailOverride?: string) {
  const message = typeof errorOrMessage === 'string' ? errorOrMessage : errMsg(errorOrMessage)
  const detail =
    detailOverride ??
    (typeof errorOrMessage === 'string' ? errorOrMessage : errDetail(errorOrMessage))
  current = {
    title,
    message,
    detail,
    time: new Date().toLocaleString('zh-TW', { hour12: false }),
  }
  emit()
}

export function closeErrorDetail() {
  current = null
  emit()
}

/* 錯誤 toast：附「詳細錯誤」按鈕，開啟全域詳細錯誤對話框 */
export function toastError(title: string, error: unknown) {
  toast.error(`${title}：${errMsg(error)}`, {
    action: { label: '詳細錯誤', onClick: () => openErrorDetail(title, error) },
  })
}

/* 警告 toast（例如部分操作失敗）：附「詳細錯誤」按鈕與外部提供的完整 detail */
export function toastWarningDetail(title: string, message: string, detail: string) {
  toast.warning(message, {
    action: { label: '詳細錯誤', onClick: () => openErrorDetail(title, message, detail) },
  })
}
