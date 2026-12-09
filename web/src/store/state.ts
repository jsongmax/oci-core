import { computed, reactive, watch } from 'vue'
import type { Account, ConfirmRequest, DrawerRequest, Instance, ToastPayload } from '@/types'
import type { JobDTO } from '@/api/types'
import { isTransitional } from '@/lib/lifecycle'

export type Density = 'comfy' | 'compact'
export type StateFilter = 'all' | 'running' | 'stopped' | 'transition' | 'anomaly' | 'terminated'

export interface Options {
  /** §6.5：可全局禁用终止实例。与后端 /api/settings 同步 */
  allowTerminate: boolean
  allowBulk: boolean
  /** 危险操作是否需要重新验证 TOTP */
  reauthForDanger: boolean
  confirmForceRestart: boolean
  reduceMotion: boolean
  syncIntervalMinutes: number
  checkIntervalHours: number
  /** 审计日志保留天数，0 为永久保留 */
  auditRetentionDays: number
  /** 通知与后台任务文案的语言，服务端设置 */
  notifyLanguage: string
}

export const state = reactive({
  /** 未完成 /api/status 探测前为 null，路由据此决定落地页 */
  authed: null as boolean | null,
  setupRequired: false,
  setupTokenRequired: false,
  totpRequired: false,
  username: '',
  version: '',

  loading: true,
  /** 首次加载失败的原因。非空时页面显示错误态而不是空列表 */
  loadError: '',
  syncing: false,
  lastSync: '',
  /** SSE 连接是否正常。断开时顶栏提示，用户才知道状态可能不是最新的 */
  live: false,

  theme: (localStorage.getItem('oci.theme') as 'dark' | 'light') ?? 'dark',
  accentName: localStorage.getItem('oci.accent') ?? 'cyan',
  sidebarCollapsed: false,
  /** 移动端/窄屏导航抽屉开关，与桌面端 sidebarCollapsed 独立，避免缩放污染桌面偏好 */
  mobileNavOpen: false,
  density: (localStorage.getItem('oci.density') as Density) ?? 'comfy',
  /** 隐私模式：邮箱、IP、OCID、指纹默认打码，只影响显示不影响复制 */
  privacyMode: localStorage.getItem('oci.privacy') !== 'off',
  /** 重新开启隐私模式时自增，MaskedText 据此把所有「单独展开」收回 */
  revealEpoch: 0,
  /** 最近一次网卡增减落定的实例。详情抽屉据此重拉网络信息 */
  networkChanged: { id: '', at: 0 },
  groupByAccount: localStorage.getItem('oci.groupByAccount') === '1',
  stateFilter: 'all' as StateFilter,
  /** 账号筛选器：选中的账号 id 集合，跨页面保持（§3.2） */
  accountFilter: new Set<string>(),
  /** 区域筛选器。为空表示不限——与账号筛选器"空=全选"的语义一致 */
  regionFilter: new Set<string>(),
  selection: new Set<string>(),

  accounts: [] as Account[],
  instances: [] as Instance[],
  /** 后台任务，最新的在前。进度由 SSE 的 job.updated 推送 */
  jobs: [] as JobDTO[],
  /** 任务列表是否拉到过一次。任务页据此区分「还在读」与「真的没有任务」 */
  jobsLoaded: false,

  drawer: null as DrawerRequest | null,
  confirm: null as ConfirmRequest | null,
  /** 危险操作复核：后端要验证码时由 HTTP 层发起，DangerTotpPrompt 负责展示 */
  dangerPrompt: null as { message: string; resolve: (code: string | null) => void } | null,
  toast: null as ToastPayload | null,
  paletteOpen: false,

  options: {
    allowTerminate: true,
    allowBulk: true,
    reauthForDanger: false,
    confirmForceRestart: true,
    reduceMotion: localStorage.getItem('oci.motion') === 'reduced',
    syncIntervalMinutes: 5,
    checkIntervalHours: 6,
    auditRetentionDays: 0,
    notifyLanguage: 'zh-CN'
  } as Options
})

export const PLACEHOLDER_ACCOUNT: Account = {
  id: '', alias: '—', code: '···', colorIndex: 8, tenancyOcid: '', tenancyTail: '',
  regions: [], status: 'checking', lastCheckedAt: null, statusMessage: '',
  tier: 'unknown', subscriptionRead: false, trialEndsAt: null, openedAt: null,
  email: '', fingerprint: '',
  quota: {
    ocpuUsed: 0, ocpuLimit: 0, memUsed: 0, memLimit: 0,
    blockUsed: 0, blockLimit: 0, microUsed: 0, microLimit: 0,
    unlimited: { ocpu: false, mem: false, block: false, micro: false }
  },
  quotaRegion: '',
  createdAt: ''
}

export const accountById = (id: string): Account =>
  state.accounts.find(a => a.id === id) ?? PLACEHOLDER_ACCOUNT

export const visibleInstances = computed(() =>
  state.instances.filter(i =>
    (state.accountFilter.size === 0 || state.accountFilter.has(i.accountId)) &&
    (state.regionFilter.size === 0 || state.regionFilter.has(i.region))
  )
)

export const matchesFilter = (i: Instance, f: StateFilter): boolean => {
  switch (f) {
    case 'running': return i.state === 'RUNNING'
    case 'stopped': return i.state === 'STOPPED'
    case 'transition': return isTransitional(i.state)
    case 'anomaly': return !!i.anomaly
    case 'terminated': return i.state === 'TERMINATED'
    default: return i.state !== 'TERMINATED'
  }
}

export const filteredInstances = computed(() =>
  visibleInstances.value.filter(i => matchesFilter(i, state.stateFilter))
)

export function matchesGlobalFilters(accountId?: string, region?: string | string[]): boolean {
  if (accountId && state.accountFilter.size > 0 && !state.accountFilter.has(accountId)) {
    return false
  }
  if (region !== undefined && state.regionFilter.size > 0) {
    if (Array.isArray(region)) {
      if (region.length > 0 && !region.some(r => state.regionFilter.has(r))) return false
    } else if (region && !state.regionFilter.has(region)) {
      return false
    }
  }
  return true
}

export const transitioning = computed(() => state.instances.filter(i => isTransitional(i.state)))

export const allRegions = computed(() => {
  const set = new Set<string>()
  for (const account of state.accounts) {
    for (const region of account.regions) set.add(region)
  }
  return [...set].sort()
})

export const countByFilter = (f: StateFilter): number =>
  visibleInstances.value.filter(i => matchesFilter(i, f)).length

export function nextColorIndex(): number {
  const used = new Set<number>(state.accounts.map(a => a.colorIndex))
  for (let n = 1; n <= 8; n++) {
    if (!used.has(n)) return n
  }
  return (state.accounts.length % 8) + 1
}

export function toggleAccountFilter(id: string): void {
  if (state.accountFilter.has(id)) state.accountFilter.delete(id)
  else state.accountFilter.add(id)
  if (state.accountFilter.size === 0) selectAllAccounts()
}

export function selectAllAccounts(): void {
  state.accounts.forEach(a => state.accountFilter.add(a.id))
}

export function toggleSelection(id: string): void {
  if (state.selection.has(id)) state.selection.delete(id)
  else state.selection.add(id)
}

export function toggleRegionFilter(region: string): void {
  if (state.regionFilter.has(region)) state.regionFilter.delete(region)
  else state.regionFilter.add(region)
}

export function clearRegionFilter(): void {
  state.regionFilter.clear()
}

// 筛选条件变化或实例移除时自动剔除不可见选中项
watch(filteredInstances, (rows) => {
  if (state.selection.size === 0) return
  const visibleIds = new Set(rows.map(r => r.id))
  for (const id of [...state.selection]) {
    if (!visibleIds.has(id)) state.selection.delete(id)
  }
})

watch(() => state.theme, th => {
  document.documentElement.dataset.theme = th
  localStorage.setItem('oci.theme', th)
}, { immediate: true })

watch(() => state.accentName, a => {
  document.documentElement.dataset.accent = a
  localStorage.setItem('oci.accent', a)
}, { immediate: true })

watch(() => state.density, d => localStorage.setItem('oci.density', d))
watch(() => state.groupByAccount, g => localStorage.setItem('oci.groupByAccount', g ? '1' : ''))

watch(() => state.privacyMode, v => {
  localStorage.setItem('oci.privacy', v ? 'on' : 'off')
  if (v) state.revealEpoch++
})

watch(() => state.options.reduceMotion, r => {
  document.documentElement.dataset.motion = r ? 'reduced' : ''
  localStorage.setItem('oci.motion', r ? 'reduced' : '')
}, { immediate: true })
