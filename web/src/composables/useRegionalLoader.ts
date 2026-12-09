import { computed, onBeforeUnmount, type ComputedRef } from 'vue'
import { useStore } from '@/store'

export interface RegionalTarget {
  accountId: string
  region: string
}

export function isAbortError(err: unknown): boolean {
  return (err as { name?: string } | null)?.name === 'AbortError'
}

/**
 * 跨（账号 × 区域）扇出请求的统一调度器：
 *  1. 同步响应顶栏 accountFilter / regionFilter；
 *  2. 新一轮请求发起或组件卸载时通过 AbortController 立即中止上一轮在途请求，
 *     避免快速连点筛选器时堆积过期连接、耗尽浏览器并发槽位与 OCI 配额；
 *  3. 按指定并发批大小（默认 4）分批执行，自动忽略已被取消的 AbortError。
 */
export function useRegionalLoader() {
  const { state } = useStore()

  const targets: ComputedRef<RegionalTarget[]> = computed(() =>
    state.accounts
      .filter(a => (state.accountFilter.size === 0 || state.accountFilter.has(a.id)) && a.status !== 'disabled')
      .flatMap(a => a.regions
        .filter(r => state.regionFilter.size === 0 || state.regionFilter.has(r))
        .map(region => ({ accountId: a.id, region })))
  )

  let seq = 0
  let controller: AbortController | null = null

  function cancel(): void {
    controller?.abort()
    controller = null
  }

  function begin(): { seq: number; signal: AbortSignal; isCurrent: () => boolean } {
    cancel()
    const currentSeq = ++seq
    const ac = new AbortController()
    controller = ac
    return {
      seq: currentSeq,
      signal: ac.signal,
      isCurrent: () => currentSeq === seq && !ac.signal.aborted
    }
  }

  async function runBatched(
    list: readonly RegionalTarget[],
    signal: AbortSignal,
    worker: (target: RegionalTarget, signal: AbortSignal) => Promise<void>,
    batchSize = 4
  ): Promise<void> {
    for (let i = 0; i < list.length; i += batchSize) {
      if (signal.aborted) return
      const slice = list.slice(i, i + batchSize)
      await Promise.all(slice.map(async (target) => {
        if (signal.aborted) return
        try {
          await worker(target, signal)
        } catch (err) {
          if (isAbortError(err) || signal.aborted) return
          throw err
        }
      }))
    }
  }

  onBeforeUnmount(cancel)

  return {
    targets,
    begin,
    cancel,
    runBatched
  }
}
