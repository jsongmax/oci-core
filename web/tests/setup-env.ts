/**
 * Minimal deterministic DOM / Web API shim for running Vue composable & utility unit tests in Node.
 */

type ListenerEntry = {
  fn: (ev: any) => void
  capture: boolean
}

class FakeElement {
  tagName: string
  disabled = false
  tabIndex = 0
  isConnected = true
  children: FakeElement[] = []
  parentElement: FakeElement | null = null
  attrs = new Map<string, string>()
  style: Record<string, string> = {}

  constructor(tagName = 'DIV') {
    this.tagName = tagName.toUpperCase()
  }

  get nextSibling(): FakeElement | null {
    if (!this.parentElement) return null
    const idx = this.parentElement.children.indexOf(this)
    return idx >= 0 ? (this.parentElement.children[idx + 1] ?? null) : null
  }

  appendChild(child: FakeElement): FakeElement {
    child.parentElement = this
    child.isConnected = this.isConnected
    this.children.push(child)
    return child
  }

  insertBefore(child: FakeElement, anchor: FakeElement | null): FakeElement {
    child.parentElement = this
    child.isConnected = this.isConnected
    if (!anchor) {
      this.children.push(child)
      return child
    }
    const idx = this.children.indexOf(anchor)
    if (idx >= 0) this.children.splice(idx, 0, child)
    else this.children.push(child)
    return child
  }

  removeChild(child: FakeElement): FakeElement {
    const idx = this.children.indexOf(child)
    if (idx >= 0) this.children.splice(idx, 1)
    child.parentElement = null
    child.isConnected = false
    return child
  }

  set innerHTML(_val: string) {
    this.children = []
  }

  get innerHTML(): string {
    return ''
  }

  setAttribute(k: string, v: string): void {
    this.attrs.set(k, v)
  }

  removeAttribute(k: string): void {
    this.attrs.delete(k)
  }

  getAttribute(k: string): string | null {
    return this.attrs.get(k) ?? null
  }

  hasAttribute(k: string): boolean {
    return this.attrs.has(k)
  }

  contains(target: unknown): boolean {
    if (target === this) return true
    return this.children.some(c => c.contains(target))
  }

  focus(): void {
    ;(globalThis as any).document.activeElement = this
  }

  getClientRects(): { width: number; height: number }[] {
    if (this.style.display === 'none') return []
    return [{ width: 100, height: 32 }]
  }

  querySelectorAll<T = FakeElement>(): T[] {
    const out: FakeElement[] = []
    const walk = (node: FakeElement) => {
      for (const ch of node.children) {
        if (
          ['BUTTON', 'INPUT', 'SELECT', 'TEXTAREA', 'A'].includes(ch.tagName) &&
          !ch.disabled &&
          ch.getAttribute('tabindex') !== '-1'
        ) {
          out.push(ch)
        }
        walk(ch)
      }
    }
    walk(this)
    return out as unknown as T[]
  }
}

class FakeKeyboardEvent {
  type: string
  key: string
  shiftKey: boolean
  ctrlKey: boolean
  metaKey: boolean
  defaultPrevented = false
  propagationStopped = false
  immediateStopped = false

  constructor(type: string, init: { key: string; shiftKey?: boolean; ctrlKey?: boolean; metaKey?: boolean }) {
    this.type = type
    this.key = init.key
    this.shiftKey = !!init.shiftKey
    this.ctrlKey = !!init.ctrlKey
    this.metaKey = !!init.metaKey
  }

  preventDefault(): void {
    this.defaultPrevented = true
  }

  stopPropagation(): void {
    this.propagationStopped = true
  }

  stopImmediatePropagation(): void {
    this.immediateStopped = true
    this.propagationStopped = true
  }
}

const storageMap = new Map<string, string>()
const localStorageShim = {
  getItem: (k: string) => storageMap.get(k) ?? null,
  setItem: (k: string, v: string) => { storageMap.set(k, String(v)) },
  removeItem: (k: string) => { storageMap.delete(k) },
  clear: () => { storageMap.clear() }
}

const windowListeners = new Map<string, ListenerEntry[]>()

const windowShim = {
  innerWidth: 1440,
  innerHeight: 900,
  localStorage: localStorageShim,
  setInterval: (fn: (...args: any[]) => void, ms?: number) => setInterval(fn, ms).unref(),
  clearInterval: (id: any) => clearInterval(id),
  setTimeout: (fn: (...args: any[]) => void, ms?: number) => setTimeout(fn, ms).unref(),
  clearTimeout: (id: any) => clearTimeout(id),
  addEventListener(type: string, fn: (ev: any) => void, opts?: boolean | { capture?: boolean }) {
    const capture = typeof opts === 'boolean' ? opts : !!opts?.capture
    const list = windowListeners.get(type) ?? []
    list.push({ fn, capture })
    windowListeners.set(type, list)
  },
  removeEventListener(type: string, fn: (ev: any) => void, opts?: boolean | { capture?: boolean }) {
    const capture = typeof opts === 'boolean' ? opts : !!opts?.capture
    const list = windowListeners.get(type) ?? []
    windowListeners.set(
      type,
      list.filter(item => !(item.fn === fn && item.capture === capture))
    )
  },
  dispatchEvent(ev: { type: string; immediateStopped?: boolean }) {
    const list = [...(windowListeners.get(ev.type) ?? [])]
    const captures = list.filter(l => l.capture)
    const bubbles = list.filter(l => !l.capture)
    for (const entry of [...captures, ...bubbles]) {
      entry.fn(ev)
      if (ev.immediateStopped) break
    }
    return true
  },
  getComputedStyle(el: FakeElement) {
    return {
      display: el.style.display || 'block',
      visibility: el.style.visibility || 'visible'
    }
  }
}

const body = new FakeElement('BODY')
const documentElement = new FakeElement('HTML')
documentElement.appendChild(body)

const documentShim = {
  documentElement,
  body,
  activeElement: body as FakeElement | null,
  visibilityState: 'visible',
  title: '',
  addEventListener: () => {},
  removeEventListener: () => {},
  createElement: (tag: string) => new FakeElement(tag),
  createTextNode: () => new FakeElement('#TEXT'),
  createComment: () => new FakeElement('#COMMENT')
}

class FakeSVGElement extends FakeElement {}
class FakeMathMLElement extends FakeElement {}

Object.assign(globalThis, {
  window: windowShim,
  document: documentShim,
  localStorage: localStorageShim,
  Node: FakeElement,
  Element: FakeElement,
  HTMLElement: FakeElement,
  SVGElement: FakeSVGElement,
  MathMLElement: FakeMathMLElement,
  KeyboardEvent: FakeKeyboardEvent,
  requestAnimationFrame: (cb: () => void) => {
    cb()
    return 1
  }
})

if (!globalThis.navigator) {
  Object.defineProperty(globalThis, 'navigator', {
    value: { language: 'zh-CN', languages: ['zh-CN', 'en-US'] },
    configurable: true
  })
}

export { FakeElement, FakeKeyboardEvent }
