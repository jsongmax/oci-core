import { locale } from '@/i18n'
import { AUTH_REQUIRED_EVENT } from './http'
import type { StatusDTO } from './types'

/**
 * SSE 实时事件流。
 *
 * 生命周期转换要 30–90 秒，轮询既慢又浪费。后端用 SSE 单向推送，
 * 浏览器的 EventSource 自带断线重连——但重连后必须重新拉一次全量列表，
 * 因为后端不做历史事件补发（见 docs/API.md）。
 */

export type ServerEventType =
  | 'instance.updated'
  | 'instance.removed'
  | 'instance.error'
  | 'instance.network'
  | 'account.status'
  | 'sync.started'
  | 'sync.finished'
  | 'job.updated'

export interface ServerEvent {
  type: ServerEventType
  at: string
  instanceId?: string
  accountId?: string
  state?: string
  message?: string
  data?: unknown
}

export interface EventHandlers {
  onEvent?: (event: ServerEvent) => void
  /** 连接建立时触发。断线重连也会触发，此时应重新拉全量数据。 */
  onOpen?: (reconnected: boolean) => void
  onError?: () => void
}

const ALL_TYPES: ServerEventType[] = [
  'instance.updated', 'instance.removed', 'instance.error', 'instance.network',
  'account.status', 'sync.started', 'sync.finished', 'job.updated'
]

/**
 * 建立事件流连接，返回断开函数。
 *
 * 只在整个应用生命周期内连一条：SSE 在 HTTP/1.1 下占用一个连接，
 * 每个页面各连一条很容易撞上浏览器的并发连接上限。
 */
export function connectEvents(handlers: EventHandlers): () => void {
  // 演示站：事件来自浏览器里的模拟后端，见 @/demo/server。
  if (import.meta.env.VITE_DEMO === 'true') {
    let stop = () => {}
    let closed = false
    void import('@/demo/server').then(m => { if (!closed) stop = m.demoConnect(handlers) })
    return () => { closed = true; stop() }
  }

  let source: EventSource | null = null
  let opened = false
  let closed = false
  let retryAttempt = 0
  let retryTimer = 0
  let probing = false

  const clearRetry = () => {
    if (retryTimer) {
      window.clearTimeout(retryTimer)
      retryTimer = 0
    }
  }

  const scheduleReconnect = () => {
    if (closed || retryTimer) return
    const base = Math.min(30_000, 1_000 * (2 ** Math.min(retryAttempt, 5)))
    const jittered = Math.round(base * (0.85 + Math.random() * 0.3))
    retryAttempt++
    retryTimer = window.setTimeout(() => {
      retryTimer = 0
      if (!closed) open()
    }, jittered)
  }

  const probeSessionOrReconnect = async () => {
    if (closed || probing) return
    probing = true
    try {
      const resp = await fetch('/api/status', {
        method: 'GET',
        headers: { Accept: 'application/json' },
        credentials: 'same-origin'
      })
      if (closed) return
      if (resp.ok) {
        const status = (await resp.json().catch(() => null)) as StatusDTO | null
        if (status && !status.authenticated) {
          window.dispatchEvent(new CustomEvent(AUTH_REQUIRED_EVENT, {
            detail: { code: status.totpRequired ? 'totp_required' : 'unauthenticated' }
          }))
          return
        }
      }
    } catch {
      // 网络中断或后端正在重启（502/503）：交给指数退避重连继续尝试。
    } finally {
      probing = false
    }
    scheduleReconnect()
  }

  const open = () => {
    if (closed) return
    clearRetry()
    source?.close()
    // EventSource 不能带自定义请求头，语言放在查询参数里。推送里的任务步骤、
    // 错误信息由后端按这个语言写；切换语言时 store 会断开重连。
    const es = new EventSource(`/api/events?lang=${encodeURIComponent(locale.value)}`, { withCredentials: true })
    source = es

    es.onopen = () => {
      if (closed || source !== es) return
      retryAttempt = 0
      const reconnected = opened
      opened = true
      handlers.onOpen?.(reconnected)
    }

    es.onerror = () => {
      if (closed || source !== es) return
      handlers.onError?.()
      // 规范规定非 200 响应（如网关 502/503 或会话失效 401）会直接把 readyState
      // 置为 CLOSED 并永久放弃重连；此时必须主动核实会话并按退避重新建连。
      if (es.readyState === EventSource.CLOSED) {
        es.close()
        source = null
        void probeSessionOrReconnect()
      }
    }

    for (const type of ALL_TYPES) {
      es.addEventListener(type, (raw) => {
        if (closed || source !== es) return
        try {
          const event = JSON.parse((raw as MessageEvent).data) as ServerEvent
          handlers.onEvent?.(event)
        } catch {
          // 事件体解析失败没有补救办法，丢掉即可——
          // 前端本来就有定期兜底刷新。
        }
      })
    }
  }

  open()

  return () => {
    closed = true
    clearRetry()
    source?.close()
    source = null
  }
}
