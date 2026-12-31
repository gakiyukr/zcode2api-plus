/* 統一的後台 API 呼叫封裝：自動附 Bearer、401 時清除密鑰導回登入頁，並保留完整錯誤細節 */
import { adminKey } from '@/lib/admin-key'

const ADMIN_API = '/admin/api'

/* API 錯誤：除訊息外保留 HTTP 狀態與原始回應，供「詳細錯誤」對話框顯示 */
export class ApiError extends Error {
  status: number
  detail: string
  raw: string

  constructor(message: string, opts: { status?: number; detail?: string; raw?: string } = {}) {
    super(message)
    this.name = 'ApiError'
    this.status = opts.status ?? 0
    this.detail = opts.detail ?? message
    this.raw = opts.raw ?? ''
  }
}

/* 統一取出錯誤訊息，供 toast 顯示 */
export function errMsg(e: unknown): string {
  if (e instanceof Error) return e.message
  if (typeof e === 'string') return e
  try {
    return JSON.stringify(e)
  } catch {
    return String(e)
  }
}

function prettyRaw(raw: string): string {
  if (!raw) return '（無回應內容）'
  try {
    return JSON.stringify(JSON.parse(raw), null, 2)
  } catch {
    return raw.slice(0, 4000)
  }
}

/* 詳細錯誤文字：訊息、HTTP 狀態、後端 detail 與原始回應（或 JS Error stack） */
export function errDetail(e: unknown): string {
  if (e instanceof ApiError) {
    const lines = [`訊息：${e.message}`]
    if (e.status) lines.push(`HTTP 狀態：${e.status}`)
    if (e.detail && e.detail !== e.message) lines.push(`後端 detail：${e.detail}`)
    lines.push('', '原始回應：', prettyRaw(e.raw))
    return lines.join('\n')
  }
  if (e instanceof Error) {
    const lines = [`${e.name}：${e.message}`]
    if (e.stack) lines.push('', 'Stack：', e.stack)
    return lines.join('\n')
  }
  if (typeof e === 'string') return e
  try {
    return JSON.stringify(e, null, 2)
  } catch {
    return String(e)
  }
}

async function toApiError(r: Response): Promise<ApiError> {
  const raw = await r.text().catch(() => '')
  let detail = ''
  try {
    const parsed = JSON.parse(raw) as { detail?: unknown; message?: unknown }
    if (typeof parsed.detail === 'string' && parsed.detail.trim()) detail = parsed.detail
    else if (parsed.detail != null) detail = JSON.stringify(parsed.detail)
    else if (typeof parsed.message === 'string' && parsed.message.trim()) detail = parsed.message
  } catch {
    /* 非 JSON 回應（例如反向代理回傳的 502 HTML） */
  }
  const message = detail || raw.trim().slice(0, 500) || `後端服務異常（${r.status}${r.statusText ? ` ${r.statusText}` : ''}）`
  return new ApiError(message, { status: r.status, detail: detail || message, raw })
}

/* 驗證密鑰是否有效（登入頁與 AuthGuard 使用）；僅 401/403 視為密鑰無效，429/5xx 與其他非 2xx 向上拋出避免後端重啟誤踢出 */
export async function verifyKey(key: string): Promise<boolean> {
  const r = await fetch(`${ADMIN_API}/verify`, {
    headers: key ? { Authorization: `Bearer ${key}` } : {},
  })
  if (r.ok) return true
  if (r.status === 401 || r.status === 403) return false
  if (r.status === 429) {
    throw new ApiError('請求過於頻繁，請稍後再試', { status: 429, raw: await r.text().catch(() => '') })
  }
  throw await toApiError(r)
}

export async function api<T>(method: 'GET' | 'POST' | 'PUT' | 'DELETE', path: string, body?: unknown): Promise<T> {
  const key = await adminKey.get()
  const r = await fetch(ADMIN_API + path, {
    method,
    headers: {
      ...(body != null && { 'Content-Type': 'application/json' }),
      Authorization: `Bearer ${key}`,
    },
    ...(body != null && { body: JSON.stringify(body) }),
  })
  if (r.status === 401) {
    adminKey.clear()
    location.href = '/admin/login'
    throw new ApiError('登入已過期，請重新登入', { status: 401, raw: await r.text().catch(() => '') })
  }
  if (!r.ok) {
    throw await toApiError(r)
  }
  return r.json() as Promise<T>
}
