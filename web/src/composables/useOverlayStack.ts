import { onBeforeUnmount, watch, type Ref } from 'vue'

export interface OverlayLayerOptions {
  /** 当前层是否处于打开状态 */
  active: Ref<boolean> | (() => boolean)
  /** 返回层容器节点（用于 Tab 焦点陷阱） */
  getContainer?: () => HTMLElement | null | undefined
  /** 按下 Esc 时调用——全局仅栈顶层会收到 */
  onEscape: () => void
  /** 是否将 Tab / Shift+Tab 限制在容器内循环（模态框与抽屉为 true，轻量下拉为 false） */
  trapFocus?: boolean
  /** 关闭后是否将焦点归还给打开前的触发元素 */
  restoreFocus?: boolean
}

interface InternalLayer {
  id: number
  getContainer?: () => HTMLElement | null | undefined
  onEscape: () => void
  trapFocus: boolean
  restoreFocus: boolean
  previousFocus: HTMLElement | null
}

const FOCUSABLE_SELECTOR =
  'a[href], button:not([disabled]), input:not([disabled]), textarea:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])'

const stack: InternalLayer[] = []
let nextLayerId = 1
let listenerAttached = false

function isFocusableVisible(el: HTMLElement): boolean {
  return el.offsetParent !== null || el.getClientRects().length > 0
}

function handleGlobalKeydown(e: KeyboardEvent): void {
  if (stack.length === 0) return

  if (e.key === 'Escape' && !e.defaultPrevented) {
    const top = stack[stack.length - 1]
    if (!top) return
    e.preventDefault()
    e.stopPropagation()
    top.onEscape()
    return
  }

  if (e.key === 'Tab') {
    for (let i = stack.length - 1; i >= 0; i--) {
      const layer = stack[i]
      if (!layer || !layer.trapFocus) continue
      const container = layer.getContainer?.()
      if (!container) return

      const nodes = Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR))
        .filter(isFocusableVisible)
      if (nodes.length === 0) {
        e.preventDefault()
        return
      }

      const first = nodes[0]
      const last = nodes[nodes.length - 1]
      if (!first || !last) {
        e.preventDefault()
        return
      }
      const active = document.activeElement as HTMLElement | null

      if (!active || !container.contains(active)) {
        e.preventDefault()
        ;(e.shiftKey ? last : first).focus()
      } else if (!e.shiftKey && active === last) {
        e.preventDefault()
        first.focus()
      } else if (e.shiftKey && active === first) {
        e.preventDefault()
        last.focus()
      }
      return
    }
  }
}

function syncListener(): void {
  if (stack.length > 0 && !listenerAttached) {
    window.addEventListener('keydown', handleGlobalKeydown, true)
    listenerAttached = true
  } else if (stack.length === 0 && listenerAttached) {
    window.removeEventListener('keydown', handleGlobalKeydown, true)
    listenerAttached = false
  }
}

function pushLayer(layer: InternalLayer): void {
  const existingIdx = stack.findIndex(item => item.id === layer.id)
  if (existingIdx >= 0) stack.splice(existingIdx, 1)
  layer.previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null
  stack.push(layer)
  syncListener()
}

function removeLayer(id: number): void {
  const idx = stack.findIndex(item => item.id === id)
  if (idx < 0) return
  const [removed] = stack.splice(idx, 1)
  syncListener()
  if (removed && removed.restoreFocus && removed.previousFocus?.isConnected) {
    const target = removed.previousFocus
    requestAnimationFrame(() => {
      if (target.isConnected && (document.activeElement === document.body || !document.activeElement)) {
        target.focus()
      }
    })
  }
}

/**
 * 统一的浮层 LIFO 栈：保证多层叠加（如抽屉内弹确认框 / TOTP 复核 / 下拉框）时，
 * Esc 只关闭最顶层，Tab 焦点严格锁在最顶层模态层内。
 */
export function useOverlayStack(options: OverlayLayerOptions): void {
  const id = nextLayerId++
  const layer: InternalLayer = {
    id,
    getContainer: options.getContainer,
    onEscape: options.onEscape,
    trapFocus: options.trapFocus ?? true,
    restoreFocus: options.restoreFocus ?? true,
    previousFocus: null
  }

  const activeSource = options.active
  const readActive = typeof activeSource === 'function'
    ? activeSource
    : () => activeSource.value

  watch(
    readActive,
    (isOpen) => {
      if (isOpen) pushLayer(layer)
      else removeLayer(id)
    },
    { immediate: true }
  )

  onBeforeUnmount(() => removeLayer(id))
}
