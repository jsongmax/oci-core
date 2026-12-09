<script setup lang="ts">
/** §4.4.1 实例列表：跨账号聚合表格 · 筛选 · 分组 · 密度 · 批量条 */
import { t, intlLocale } from '@/i18n'
import { computed, nextTick, ref, watch } from 'vue'
import { useStore, type StateFilter } from '@/store'
import { acctColor, copy } from '@/lib/format'
import { maskIP } from '@/lib/mask'
import { baselineText, instanceUptime } from '@/lib/adapt'
import { MAX_CONCURRENT_PULSES, isTransitional } from '@/lib/lifecycle'
import type { Instance } from '@/types'
import MaskedText from '@/components/MaskedText.vue'
import AccountChip from '@/components/AccountChip.vue'
import StateBadge from '@/components/StateBadge.vue'
import EmptyState from '@/components/EmptyState.vue'
import InstanceRowActions from '@/components/InstanceRowActions.vue'
import SkeletonRows from '@/components/SkeletonRows.vue'
import LoadingBar from '@/components/LoadingBar.vue'
import ColumnPicker from '@/components/ColumnPicker.vue'
import { useColumns, isMobile, type ColumnDef } from '@/lib/columns'

const store = useStore()
const {
  state, accountById, filteredInstances, countByFilter,
  openDrawer, bulk, toggleSelection, selectAllAccounts, clearRegionFilter,
  dismissInstanceError, syncNow, toast, toastError
} = store

/* ---------- 备注就地编辑 ---------- */

const editingNote = ref('')
const noteDraft = ref('')

function startNote(i: Instance) {
  editingNote.value = i.id
  noteDraft.value = i.note
  // 等输入框渲染出来再聚焦，否则 focus 落在还不存在的元素上。
  void nextTick(() => {
    const el = document.querySelector<HTMLInputElement>('.note-edit')
    el?.focus()
    el?.select()
  })
}

async function saveNote(i: Instance) {
  if (editingNote.value !== i.id) return
  const next = noteDraft.value.trim()
  editingNote.value = ''
  if (next === i.note) return

  // 先本地更新再发请求：备注是纯展示字段，乐观更新不会造成状态错乱，
  // 失败时回滚并提示。
  const before = i.note
  i.note = next
  try {
    const { instances: api } = await import('@/api')
    await api.setNote(i.id, next)
  } catch (err) {
    i.note = before
    toastError(t.instancesPage.noteFailed, err)
  }
}

/* ---------- 实例名就地编辑 ---------- */

const editingName = ref('')
const nameDraft = ref('')

/** 已终止或正在终止的实例改名没有意义，OCI 也会拒。 */
const canRename = (i: Instance) => i.state !== 'TERMINATED' && i.state !== 'TERMINATING'

function startRename(i: Instance) {
  editingName.value = i.id
  nameDraft.value = i.name
  void nextTick(() => {
    const el = document.querySelector<HTMLInputElement>('.name-edit')
    el?.focus()
    el?.select()
  })
}

async function saveName(i: Instance) {
  if (editingName.value !== i.id) return
  const next = nameDraft.value.trim()
  editingName.value = ''
  // 空名 OCI 会拒，直接当作取消，不必发一次注定失败的请求。
  if (!next || next === i.name) return

  // 与备注一样先乐观更新；不同的是改名要走 OCI，失败的概率高得多，
  // 所以失败时必须回滚并把原因报出来。
  const before = i.name
  i.name = next
  try {
    const { instances: api } = await import('@/api')
    await api.rename(i.id, next)
    toast({ tone: 'accent', title: t.instancesPage.renamed, body: `${before} → ${next}` })
  } catch (err) {
    i.name = before
    toastError(t.instancesPage.renameFailed, err)
  }
}

/* ---------- 公网 IP 一键显隐 ---------- */

/**
 * 只作用于本表的 IP 列，不动全局隐私模式：别处的租户 OCID、邮箱仍然打码。
 * 不持久化——刷新后回到打码，免得下次截图时忘了它还开着。
 */
const ipsRevealed = ref(false)
// 隐私模式被重新开启（revealEpoch 递增）时一并收回，与 MaskedText 的单项展开同一规则。
watch(() => state.revealEpoch, () => { ipsRevealed.value = false })

/**
 * IP 列第二行「+N」：除了已显示的主 IPv4 和第一个 IPv6 之外，还有几个地址。
 * 附属网卡的公网 IPv4 / IPv6 也算在内——只数主网卡会让多网卡实例看起来只有一个 IP。
 */
function extraIpCount(i: Instance): number {
  return Math.max(0, i.ipv6.length - 1) + i.secondaryIpv4.length + i.secondaryIpv6.length
}

/**
 * 「+N」的悬停提示，按网卡分组列出全部地址。
 * 原生 title 不归 MaskedText 管，隐私模式下得自己打码，否则悬停一下就把原文露出来了。
 */
function ipTitle(i: Instance): string {
  const show = (ip: string) => (state.privacyMode && !ipsRevealed.value ? maskIP(ip) : ip)
  const lines: string[] = []
  const group = (label: string, ips: string[]) => {
    if (!ips.length) return
    lines.push(label, ...ips.map(ip => '  ' + show(ip)))
  }
  group(t.instancesPage.primaryV6, i.ipv6)
  group(t.instancesPage.secondaryV4, i.secondaryIpv4)
  group(t.instancesPage.secondaryV6, i.secondaryIpv6)
  return lines.join('\n')
}

/** 复制公网 IP。整行是可点的，按钮必须 @click.stop 才不会顺手打开抽屉。 */
function copyIp(ip: string) {
  const shown = state.privacyMode ? maskIP(ip) : ip
  void copy(ip).then(() => toast({ tone: 'accent', title: t.instancesPage.ipCopied, body: shown }))
}

const allVisibleSelected = computed(() =>
  filteredInstances.value.length > 0 &&
  filteredInstances.value.every(i => state.selection.has(i.id))
)

function toggleSelectAll() {
  if (allVisibleSelected.value) {
    state.selection.clear()
  } else {
    filteredInstances.value.forEach(i => state.selection.add(i.id))
  }
}

function clearAllFilters() {
  state.stateFilter = 'all'
  clearRegionFilter()
  selectAllAccounts()
}

const collapsedGroups = ref<Set<string>>(new Set())

/**
 * 实例表的列。宽度就是原来写死在 .cols 里的那串，只是拆开成了每列一段。
 *
 * minViewport 沿用原先媒体查询的断点：运行时长 1600、引导卷与备注 1280、
 * 规格与区域 1024。区别是现在它和用户的勾选走同一条计算路径，
 * 不会出现「CSS 藏了一列但 grid 模板还留着那一格」导致整行错位。
 */
const INSTANCE_COLUMNS: ColumnDef[] = [
  { key: 'check', get label() { return t.instancesPage.col.check },     width: '40px',                 fixed: true, minWidth: 0 },
  { key: 'state', get label() { return t.instancesPage.col.state },     width: '104px',                fixed: true },
  { key: 'name', get label() { return t.instancesPage.col.name },     width: 'minmax(180px, 1.5fr)', fixed: true, minWidth: 120 },
  { key: 'account', get label() { return t.instancesPage.col.account },     width: '78px' },
  { key: 'region', get label() { return t.instancesPage.col.region }, width: '158px',               minViewport: 1024 },
  { key: 'shape', get label() { return t.instancesPage.col.shape },     width: 'minmax(170px, 1.2fr)', minViewport: 1024 },
  // 172px 放得下最长的 IPv4（15 位）+ 展开按钮 + 复制按钮。
  // 原来 132px 时 xxx.xxx.xxx.xxx 一展开就被截成省略号。
  { key: 'ip', get label() { return t.instancesPage.col.ip },  width: '172px' },
  { key: 'boot', get label() { return t.instancesPage.col.boot },   width: '84px',                 minViewport: 1280 },
  { key: 'note', get label() { return t.instancesPage.col.note },     width: 'minmax(110px, 1fr)',   minViewport: 1280 },
  { key: 'uptime', get label() { return t.instancesPage.col.uptime }, width: '88px',                 minViewport: 1600 },
  { key: 'actions', get label() { return t.instancesPage.col.actions },     width: '132px',                fixed: true, minWidth: 0 }
]

const cols = useColumns('oci.cols.instances', INSTANCE_COLUMNS)

/* ---------- 拖动调列宽 ---------- */

/** 正在拖的列，拖动条在拖动期间保持高亮 */
const resizing = ref('')

/**
 * 从表头单元格的实际渲染宽度起算，而不是从定义里的值：fr 列的定义
 * 只是个比例，换算不出像素。拖动中只改内存，松手才写 localStorage。
 */
function startResize(e: PointerEvent, key: string) {
  if (e.button !== 0) return
  e.preventDefault()
  const handle = e.currentTarget as HTMLElement
  const cell = handle.parentElement
  if (!cell) return
  const startX = e.clientX
  const startW = cell.getBoundingClientRect().width
  resizing.value = key
  handle.setPointerCapture(e.pointerId)
  // 拖动期间全局光标与禁选，否则指针一离开 4px 的拖动条光标就跳回去，还会顺手选中一片文字。
  document.body.classList.add('is-col-resizing')

  const onMove = (ev: PointerEvent) => cols.setWidth(key, startW + ev.clientX - startX, false)
  const onUp = (ev: PointerEvent) => {
    handle.releasePointerCapture(ev.pointerId)
    handle.removeEventListener('pointermove', onMove)
    handle.removeEventListener('pointerup', onUp)
    handle.removeEventListener('pointercancel', onUp)
    document.body.classList.remove('is-col-resizing')
    resizing.value = ''
    const w = cols.widthOf(key)
    if (w !== undefined) cols.setWidth(key, w)
  }
  handle.addEventListener('pointermove', onMove)
  handle.addEventListener('pointerup', onUp)
  handle.addEventListener('pointercancel', onUp)
}

const filters: StateFilter[] = ['all', 'running', 'stopped', 'transition', 'anomaly', 'terminated']

const rowHeight = computed(() => (state.density === 'comfy' ? 56 : 44))

/** 首次加载完成前显示骨架屏，而不是"暂无实例"的空态——那会误导用户。 */
const showSkeleton = computed(() => state.loading && state.instances.length === 0)

/** §7 性能红线：同屏脉冲行 ≤ 12，超出降级为静态徽章 */
const pulseBudget = computed(() => {
  const ids = filteredInstances.value.filter(i => isTransitional(i.state)).slice(0, MAX_CONCURRENT_PULSES)
  return new Set(ids.map(i => i.id))
})

/* ---------- 排序 ---------- */

type SortKey = 'name' | 'state' | 'account' | 'region' | 'shape' | 'boot' | 'note' | 'uptime'
interface SortState { key: SortKey; dir: 1 | -1 }

const SORT_STORAGE = 'oci.sort.instances'
const SORTABLE = new Set<string>(['name', 'state', 'account', 'region', 'shape', 'boot', 'note', 'uptime'])

function loadSort(): SortState | null {
  try {
    const v = JSON.parse(localStorage.getItem(SORT_STORAGE) ?? 'null')
    return v && SORTABLE.has(v.key) && (v.dir === 1 || v.dir === -1) ? v : null
  } catch {
    return null
  }
}

/** null 表示不排序，保持后端给的顺序。 */
const sort = ref<SortState | null>(loadSort())

/** 点表头循环：升序 → 降序 → 取消。 */
function toggleSort(key: SortKey) {
  const cur = sort.value
  sort.value = !cur || cur.key !== key ? { key, dir: 1 }
    : cur.dir === 1 ? { key, dir: -1 } : null
  try {
    localStorage.setItem(SORT_STORAGE, JSON.stringify(sort.value))
  } catch {
    // 偏好存不下就算了，不影响本次排序。
  }
}

const ariaSort = (key: SortKey) =>
  sort.value?.key !== key ? 'none' : sort.value.dir === 1 ? 'ascending' : 'descending'

const collator = computed(() => new Intl.Collator(intlLocale(), { numeric: true, sensitivity: 'base' }))

/**
 * 运行时长按开机时刻比较：越早开机越长。没在跑的实例没有运行时长，
 * 不管升降序都排在最后——它们混在中间只会打断阅读。空备注同理。
 */
const startedAt = (i: Instance) =>
  i.state === 'RUNNING' ? Date.parse(i.runningSince ?? i.createdAt) : NaN

function compare(a: Instance, b: Instance, key: SortKey): number {
  const c = collator.value
  switch (key) {
    case 'name': return c.compare(a.name, b.name)
    case 'state': return c.compare(a.state, b.state)
    case 'account': return c.compare(accountById(a.accountId).code, accountById(b.accountId).code)
    case 'region': return c.compare(`${a.region} ${a.ad}`, `${b.region} ${b.ad}`)
    case 'shape': return c.compare(a.shape, b.shape) || a.ocpu - b.ocpu || a.memGb - b.memGb
    case 'boot': return a.bootGb - b.bootGb
    case 'note': return c.compare(a.note, b.note)
    case 'uptime': return startedAt(b) - startedAt(a)
  }
}

function sortRows(rows: Instance[]): Instance[] {
  const s = sort.value
  if (!s) return rows
  const c = collator.value
  return [...rows].sort((a, b) => {
    if (s.key === 'uptime') {
      const na = Number.isNaN(startedAt(a))
      const nb = Number.isNaN(startedAt(b))
      if (na || nb) return Number(na) - Number(nb)
    }
    if (s.key === 'note' && (!a.note || !b.note)) return Number(!a.note) - Number(!b.note)
    // 同值时按名称兜底，免得每次刷新同值的几行互换位置。
    return s.dir * compare(a, b, s.key) || c.compare(a.name, b.name)
  })
}

interface Group { account?: ReturnType<typeof accountById>; rows: Instance[]; open: boolean }

const groups = computed<Group[]>(() => {
  // 分组时只在组内排序：组本身按账号顺序，打散了分组就没意义了。
  if (!state.groupByAccount) return [{ rows: sortRows(filteredInstances.value), open: true }]
  return state.accounts
    .map(a => ({
      account: a,
      rows: sortRows(filteredInstances.value.filter(i => i.accountId === a.id)),
      open: !collapsedGroups.value.has(a.id)
    }))
    .filter(g => g.rows.length > 0)
})

function toggleGroup(id: string) {
  const next = new Set(collapsedGroups.value)
  next.has(id) ? next.delete(id) : next.add(id)
  collapsedGroups.value = next
}

const subtitle = computed(() => {
  const scope = state.accountFilter.size === state.accounts.length
    ? t.instancesPage.scopeAll(state.accounts.length)
    : t.instancesPage.scopeSome(state.accountFilter.size)
  return t.instancesPage.subtitle(scope, filteredInstances.value.length)
})

const bootTone = (i: Instance) =>
  i.bootGb / i.bootLimitGb >= 0.9 ? 'var(--warning)' : 'var(--text-primary)'
</script>

<template>
  <div class="page">
    <header class="page-head">
      <div>
        <h1 class="page-title">{{ t.instancesPage.title }}</h1>
        <p class="page-sub">{{ subtitle }}</p>
      </div>
      <div class="head-actions">
        <span v-if="!state.live" class="offline" :title="t.instancesPage.offlineTitle">{{ t.instancesPage.offline }}</span>
        <button class="btn" :disabled="state.syncing" @click="syncNow()">
          <span v-if="state.syncing" class="btn-spin" aria-hidden="true" />{{ state.syncing ? t.instancesPage.syncing : t.instancesPage.sync }}
        </button>
        <button class="btn btn--primary" @click="openDrawer({ kind: 'create-instance' })">{{ t.instancesPage.create }}</button>
      </div>
    </header>
    <!-- 同步要去 OCI 逐个区域查，可能几十秒；列表照常可用，只在页头下走一条进度 -->
    <LoadingBar :active="state.syncing || (state.loading && !showSkeleton)" />

    <p v-if="state.loadError" class="load-err">{{ state.loadError }}</p>

    <div class="toolbar">
      <div class="toolbar__filters">
        <button v-for="f in filters" :key="f" class="pill"
                :class="{ 'is-active': state.stateFilter === f }" @click="state.stateFilter = f">
          {{ t.instancesPage.filter[f] }}<span class="mono toolbar__count">{{ countByFilter(f) }}</span>
        </button>
      </div>
      <span class="toolbar__spacer" />
      <div class="toolbar__tools">
        <!-- 隐私模式关着时 IP 本来就是明文，按钮没有意义 -->
        <button v-if="state.privacyMode" class="pill" :class="{ 'is-active': ipsRevealed }"
                :title="ipsRevealed ? t.instancesPage.maskIps : t.instancesPage.revealIps"
                @click="ipsRevealed = !ipsRevealed">{{ ipsRevealed ? t.instancesPage.hideIp : t.instancesPage.showIp }}</button>
        <button class="pill" :class="{ 'is-active': state.groupByAccount }"
                @click="state.groupByAccount = !state.groupByAccount">{{ t.instancesPage.groupByAccount }}</button>
        <button v-if="!isMobile" class="pill" @click="state.density = state.density === 'comfy' ? 'compact' : 'comfy'">
          {{ state.density === 'comfy' ? t.instancesPage.comfy : t.instancesPage.compact }}
        </button>
        <ColumnPicker v-if="!isMobile" :columns="cols" />
      </div>
    </div>

    <div v-if="!isMobile" class="card table">
      <div class="table-head cols" :style="{ gridTemplateColumns: cols.template.value }">
        <span v-for="c in cols.visible.value" :key="c.key" class="th"
              :class="{ table__right: c.key === 'actions' }"
              :aria-sort="SORTABLE.has(c.key) ? ariaSort(c.key as SortKey) : undefined">
          <template v-if="c.key === 'check'">
            <input v-if="state.options.allowBulk && filteredInstances.length > 0" type="checkbox"
                   :checked="allVisibleSelected" :aria-label="t.instancesPage.selectAll"
                   @change="toggleSelectAll()" />
          </template>
          <template v-else-if="c.key === 'actions'">{{ c.label }}</template>
          <template v-else-if="!SORTABLE.has(c.key)">{{ c.label }}</template>
          <button v-else class="th-sort" :class="{ 'is-on': sort?.key === c.key }"
                  :title="t.instancesPage.sortBy(c.label)" @click="toggleSort(c.key as SortKey)">
            {{ c.label }}<span class="th-sort__dir">{{ sort?.key === c.key ? (sort.dir === 1 ? '↑' : '↓') : '↕' }}</span>
          </button>
          <span v-if="cols.resizable(c.key)" class="th__resize" :class="{ 'is-active': resizing === c.key }"
                role="separator" aria-orientation="vertical" :aria-label="t.instancesPage.resizeCol(c.label)"
                :title="t.instancesPage.resizeHint"
                @pointerdown="startResize($event, c.key)" @dblclick.stop="cols.resetWidth(c.key)" />
        </span>
      </div>

      <SkeletonRows v-if="showSkeleton" :rows="6" />

      <template v-for="(g, gi) in groups" :key="g.account?.id ?? gi">
        <button v-if="g.account" class="group" @click="toggleGroup(g.account.id)">
          <span class="group__bar" :style="{ background: acctColor(g.account.colorIndex) }" />
          <span class="group__caret">{{ g.open ? '▼' : '▶' }}</span>
          <span class="mono group__code" :style="{ color: acctColor(g.account.colorIndex) }">{{ g.account.code }}</span>
          <span class="t-xs">{{ g.account.alias }}</span>
          <span class="group__spacer" />
          <span class="mono t-2xs dim-3">
            {{ t.instancesPage.groupStats(g.rows.length, g.rows.filter(i => i.state === 'RUNNING').length, g.rows.filter(i => i.state === 'STOPPED').length) }}
          </span>
        </button>

        <TransitionGroup v-if="g.open" name="rows">
          <div v-for="i in g.rows" :key="i.id" class="row-wrap">
          <div class="table-row cols"
               :class="{ 'is-selected': state.selection.has(i.id), 'is-dimmed': i.state === 'TERMINATING' || i.state === 'TERMINATED', 'has-err': !!i.lastError }"
               :style="{ height: rowHeight + 'px', gridTemplateColumns: cols.template.value }">
            <span class="acct-bar" :style="{ background: acctColor(accountById(i.accountId).colorIndex) }" />
            <span v-if="state.selection.has(i.id)" class="sel-bar" />

            <label class="cell cell--check" :style="{ order: cols.pos('check') }">
              <input v-if="state.options.allowBulk" type="checkbox" :checked="state.selection.has(i.id)"
                     @change="toggleSelection(i.id)" :aria-label="t.instancesPage.select(i.name)" />
            </label>

            <span class="cell" :style="{ order: cols.pos('state') }">
              <StateBadge :state="i.state" :anomaly="i.anomaly" :settled="!!i.settledAt"
                          :static-dot="isTransitional(i.state) && !pulseBudget.has(i.id)" />
            </span>

            <span class="cell cell--name" :style="{ order: cols.pos('name') }">
              <input v-if="editingName === i.id" class="name-edit" maxlength="255"
                     :value="nameDraft" @click.stop
                     @input="nameDraft = ($event.target as HTMLInputElement).value"
                     @keydown.enter.stop.prevent="saveName(i)"
                     @keydown.esc.stop.prevent="editingName = ''"
                     @blur="saveName(i)" />
              <span v-else class="name-row">
                <button class="name" :class="{ 'is-terminated': i.state === 'TERMINATED' }"
                        @click="openDrawer({ kind: 'instance', id: i.id, tab: 'overview' })">{{ i.name }}</button>
                <button v-if="canRename(i)" class="name__edit"
                        :title="t.instancesPage.renameTitle" :aria-label="t.instancesPage.rename"
                        @click.stop="startRename(i)">✎</button>
              </span>
              <span class="mono t-2xs dim-3">ocid1…{{ i.ocidTail }}</span>
            </span>

            <span v-if="cols.has('account')" class="cell" :style="{ order: cols.pos('account') }"><AccountChip :account="accountById(i.accountId)" /></span>
            <span v-if="cols.has('region')" class="cell mono t-xs dim" :style="{ order: cols.pos('region') }">{{ i.region }} · {{ i.ad }}</span>

            <span v-if="cols.has('shape')" class="cell cell--shape" :style="{ order: cols.pos('shape') }">
              <span class="mono t-xs">{{ i.shape }}</span>
              <span class="mono t-2xs dim-3">{{ i.ocpu }} OCPU · {{ i.memGb }} GB<template v-if="baselineText(i.baseline)"> · <span class="burst-tag">{{ baselineText(i.baseline) }}</span></template></span>
            </span>

            <span v-if="cols.has('ip')" class="cell mono t-xs ip" :style="{ order: cols.pos('ip') }"
                  :class="{ 'is-fresh': i.settledAt, 'is-changed': i.previousIp }">
              <span class="ip__v">
                <MaskedText :value="i.publicIp" kind="ip" :plain="ipsRevealed" />
                <span v-if="i.previousIp" class="ip__old t-2xs">{{ t.instancesPage.previous }} <MaskedText :value="i.previousIp" kind="ip" :plain="ipsRevealed" /></span>
                <!-- IPv6 动辄 39 个字符，列宽放不下全部：显示第一个，其余数量标在后面，
                     悬停看全部 -->
                <span v-if="i.ipv6.length || extraIpCount(i)" class="ip__v6 t-2xs" :title="ipTitle(i)">
                  <span v-if="i.ipv6.length" class="ip__v6-addr"><MaskedText :value="i.ipv6[0] ?? ''" kind="ip" :plain="ipsRevealed" /></span>
                  <span v-if="extraIpCount(i)" class="ip__v6-more">+{{ extraIpCount(i) }}</span>
                </span>
              </span>
              <button v-if="i.publicIp && i.publicIp !== '—'" class="ip__copy" :title="t.instancesPage.copyIp"
                      @click.stop="copyIp(i.publicIp)">⧉</button>
            </span>

            <span v-if="cols.has('boot')" class="cell cell--boot" :style="{ order: cols.pos('boot') }">
              <!-- 0 表示还没查到（实例刚创建），不是真的 0 GB -->
              <template v-if="i.bootGb > 0">
                <span class="mono t-xs" :style="{ color: bootTone(i) }">{{ i.bootGb }} GB</span>
                <span class="mono t-2xs dim-3">VPU {{ i.vpu }}</span>
              </template>
              <span v-else class="mono t-xs dim-3" :title="t.instancesPage.bootLoading">—</span>
            </span>

            <span v-if="cols.has('note')" class="cell col-note" :style="{ order: cols.pos('note') }">
              <input v-if="editingNote === i.id" ref="noteInput" class="note-edit" maxlength="500"
                     :value="noteDraft" @click.stop
                     @input="noteDraft = ($event.target as HTMLInputElement).value"
                     @keydown.enter.stop.prevent="saveNote(i)"
                     @keydown.esc.stop.prevent="editingNote = ''"
                     @blur="saveNote(i)" />
              <button v-else class="note-view" :class="{ 'is-empty': !i.note }"
                      :title="i.note || t.instancesPage.addNote" @click.stop="startNote(i)">
                {{ i.note || '＋' }}
              </button>
            </span>
            <span v-if="cols.has('uptime')" class="cell mono t-xs dim col-uptime" :style="{ order: cols.pos('uptime') }"
                  :title="instanceUptime(i).approx
                    ? t.instancesPage.uptimeApprox
                    : t.instancesPage.uptimeExact">
              <template v-if="instanceUptime(i).approx">~</template>{{ instanceUptime(i).text }}
            </span>

            <span class="cell cell--actions" :style="{ order: cols.pos('actions') }"><InstanceRowActions :instance="i" /></span>

            <!-- 过渡期间的不定进度条（§7 Tier 1.2） -->
            <span v-if="isTransitional(i.state)" class="row-progress"><span /></span>
            <!-- instance-ready 扫光（§7 Tier 3.15） -->
            <span v-if="i.settledAt" class="row-sweep"><span /></span>
          </div>
          <div v-if="i.lastError" class="row-err" role="alert">
            <span class="row-err__text">{{ i.lastError }}</span>
            <button type="button" class="row-err__close" :aria-label="t.instancesPage.dismissError"
                    @click.stop="dismissInstanceError(i.id)">✕</button>
          </div>
          </div>
        </TransitionGroup>
      </template>

      <template v-if="!showSkeleton && !filteredInstances.length">
        <EmptyState v-if="state.accounts.length === 0" icon="⬡"
                    :title="t.instancesPage.emptyNoAccounts" :sub="t.instancesPage.emptyNoAccountsSub"
                    :action-label="t.instancesPage.addAccount" @action="openDrawer({ kind: 'add-account' })" />
        <EmptyState v-else-if="state.instances.length === 0" icon="▣"
                    :title="t.instancesPage.emptyNoInstances" :sub="t.instancesPage.emptyNoInstancesSub"
                    :action-label="t.instancesPage.create" @action="openDrawer({ kind: 'create-instance' })" />
        <EmptyState v-else :title="t.instancesPage.emptyFiltered"
                    :action-label="t.instancesPage.clearFilter" @action="clearAllFilters()" />
      </template>
    </div>

    <!-- 移动端专属实例卡片流：PC 表格分支完全独立，避免改坏桌面端列宽拖拽与密度 -->
    <div v-else class="m-insts">
      <div v-if="showSkeleton" class="card"><SkeletonRows :rows="5" :height="68" /></div>

      <template v-else v-for="(g, gi) in groups" :key="g.account?.id ?? gi">
        <button v-if="g.account" class="card group m-group" @click="toggleGroup(g.account.id)">
          <span class="group__bar" :style="{ background: acctColor(g.account.colorIndex) }" />
          <span class="group__caret">{{ g.open ? '▼' : '▶' }}</span>
          <span class="mono group__code" :style="{ color: acctColor(g.account.colorIndex) }">{{ g.account.code }}</span>
          <span class="t-xs m-group__alias">{{ g.account.alias }}</span>
          <span class="group__spacer" />
          <span class="mono t-2xs dim-3">
            {{ t.instancesPage.groupStats(g.rows.length, g.rows.filter(i => i.state === 'RUNNING').length, g.rows.filter(i => i.state === 'STOPPED').length) }}
          </span>
        </button>

        <div v-if="g.open" class="m-cards">
          <article v-for="i in g.rows" :key="i.id" class="card m-card"
                   :class="{ 'is-selected': state.selection.has(i.id), 'is-dimmed': i.state === 'TERMINATING' || i.state === 'TERMINATED' }">
            <span class="acct-bar" :style="{ background: acctColor(accountById(i.accountId).colorIndex) }" />
            <span v-if="state.selection.has(i.id)" class="sel-bar" />

            <header class="m-card__head">
              <label v-if="state.options.allowBulk" class="m-card__check" @click.stop>
                <input type="checkbox" :checked="state.selection.has(i.id)" @change="toggleSelection(i.id)"
                       :aria-label="t.instancesPage.select(i.name)" />
              </label>

              <div class="m-card__title-wrap">
                <input v-if="editingName === i.id" class="name-edit" maxlength="255"
                       :value="nameDraft" @click.stop
                       @input="nameDraft = ($event.target as HTMLInputElement).value"
                       @keydown.enter.stop.prevent="saveName(i)"
                       @keydown.esc.stop.prevent="editingName = ''"
                       @blur="saveName(i)" />
                <div v-else class="m-card__name-row">
                  <button class="name m-card__name" :class="{ 'is-terminated': i.state === 'TERMINATED' }"
                          @click="openDrawer({ kind: 'instance', id: i.id, tab: 'overview' })">{{ i.name }}</button>
                  <button v-if="canRename(i)" class="m-card__edit"
                          :title="t.instancesPage.renameTitle" :aria-label="t.instancesPage.rename"
                          @click.stop="startRename(i)">✎</button>
                </div>
                <div class="m-card__sub">
                  <AccountChip :account="accountById(i.accountId)" />
                  <span class="mono t-2xs dim-3">{{ i.region }} · {{ i.ad }}</span>
                </div>
              </div>

              <StateBadge :state="i.state" :anomaly="i.anomaly" :settled="!!i.settledAt"
                          :static-dot="isTransitional(i.state) && !pulseBudget.has(i.id)" />
            </header>

            <div class="m-card__ip" :class="{ 'is-fresh': i.settledAt, 'is-changed': i.previousIp }">
              <div class="ip__v">
                <span class="mono t-sm"><MaskedText :value="i.publicIp" kind="ip" :plain="ipsRevealed" /></span>
                <span v-if="i.previousIp" class="ip__old mono t-2xs">
                  {{ t.instancesPage.previous }} <MaskedText :value="i.previousIp" kind="ip" :plain="ipsRevealed" />
                </span>
                <span v-if="i.ipv6.length || extraIpCount(i)" class="ip__v6 mono t-2xs" :title="ipTitle(i)">
                  <span v-if="i.ipv6.length" class="ip__v6-addr"><MaskedText :value="i.ipv6[0] ?? ''" kind="ip" :plain="ipsRevealed" /></span>
                  <span v-if="extraIpCount(i)" class="ip__v6-more">+{{ extraIpCount(i) }}</span>
                </span>
              </div>
              <button v-if="i.publicIp && i.publicIp !== '—'" class="icon-btn m-card__copy"
                      :title="t.instancesPage.copyIp" :aria-label="t.instancesPage.copyIp"
                      @click.stop="copyIp(i.publicIp)">⧉</button>
            </div>

            <div class="m-card__specs mono t-2xs dim">
              <span>{{ i.shape }}</span>
              <span>{{ i.ocpu }}C · {{ i.memGb }}G<template v-if="baselineText(i.baseline)"> · <span class="burst-tag">{{ baselineText(i.baseline) }}</span></template></span>
              <span v-if="i.bootGb > 0" :style="{ color: bootTone(i) }">{{ i.bootGb }} GB (VPU {{ i.vpu }})</span>
              <span v-if="instanceUptime(i).text !== '—'">
                <template v-if="instanceUptime(i).approx">~</template>{{ instanceUptime(i).text }}
              </span>
            </div>

            <div class="m-card__note">
              <input v-if="editingNote === i.id" ref="noteInput" class="note-edit" maxlength="500"
                     :value="noteDraft" @click.stop
                     @input="noteDraft = ($event.target as HTMLInputElement).value"
                     @keydown.enter.stop.prevent="saveNote(i)"
                     @keydown.esc.stop.prevent="editingNote = ''"
                     @blur="saveNote(i)" />
              <button v-else class="note-view m-card__note-btn" :class="{ 'is-empty': !i.note }"
                      @click.stop="startNote(i)">
                {{ i.note || `＋ ${t.instancesPage.addNote}` }}
              </button>
            </div>

            <div v-if="i.lastError" class="m-card__err" role="alert">
              <span class="row-err__text">{{ i.lastError }}</span>
              <button type="button" class="row-err__close" :aria-label="t.instancesPage.dismissError"
                      @click.stop="dismissInstanceError(i.id)">✕</button>
            </div>

            <footer class="m-card__foot">
              <button class="btn btn--sm m-card__detail"
                      @click="openDrawer({ kind: 'instance', id: i.id, tab: 'overview' })">
                {{ t.rowActions.viewDetails }}
              </button>
              <InstanceRowActions :instance="i" />
            </footer>

            <span v-if="isTransitional(i.state)" class="row-progress"><span /></span>
            <span v-if="i.settledAt" class="row-sweep"><span /></span>
          </article>
        </div>
      </template>

      <div v-if="!showSkeleton && !filteredInstances.length" class="card">
        <EmptyState v-if="state.accounts.length === 0" icon="⬡"
                    :title="t.instancesPage.emptyNoAccounts" :sub="t.instancesPage.emptyNoAccountsSub"
                    :action-label="t.instancesPage.addAccount" @action="openDrawer({ kind: 'add-account' })" />
        <EmptyState v-else-if="state.instances.length === 0" icon="▣"
                    :title="t.instancesPage.emptyNoInstances" :sub="t.instancesPage.emptyNoInstancesSub"
                    :action-label="t.instancesPage.create" @action="openDrawer({ kind: 'create-instance' })" />
        <EmptyState v-else :title="t.instancesPage.emptyFiltered"
                    :action-label="t.instancesPage.clearFilter" @action="clearAllFilters()" />
      </div>
    </div>

    <!-- 批量操作条：批量终止不提供（§4.4.1） -->
    <Transition name="scrim">
      <div v-if="state.selection.size && state.options.allowBulk" class="bulk glass">
        <span class="t-sm"><span class="mono bulk__n">{{ state.selection.size }}</span> {{ t.instancesPage.selected }}</span>
        <span class="bulk__sep" />
        <button class="btn btn--sm" @click="bulk('start')">{{ t.instancesPage.bulkStart }}</button>
        <button class="btn btn--sm" @click="bulk('stop')">{{ t.instancesPage.bulkStop }}</button>
        <button class="btn btn--sm" @click="bulk('restart')">{{ t.instancesPage.bulkRestart }}</button>
        <button class="btn btn--sm" @click="bulk('force-restart')">{{ t.instancesPage.bulkForceRestart }}</button>
        <span class="t-2xs dim-3">{{ t.instancesPage.noBulkTerminate }}</span>
        <button class="bulk__close" @click="state.selection.clear()">✕</button>
      </div>
    </Transition>
  </div>
</template>

<style scoped>
.note-view {
  width: 100%; min-height: 24px; padding: 2px 6px; border: 0; border-radius: var(--radius-sm);
  background: transparent; color: var(--text-secondary);
  font-size: 11px; font-family: inherit; text-align: left; cursor: text;
  overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
}
.note-view:hover { background: var(--bg-inset); }
/* 空备注只留一个很淡的加号：一整列的占位符会比备注本身还抢眼。 */
.note-view.is-empty { color: var(--text-tertiary); opacity: 0.35; }
.table-row:hover .note-view.is-empty { opacity: 1; }
.note-edit {
  width: 100%; height: 26px; padding: 0 6px;
  border: 1px solid var(--accent); border-radius: var(--radius-sm);
  background: var(--bg-surface); color: var(--text-primary);
  font-size: 11px; font-family: inherit; outline: none;
}

.burst-tag { color: var(--info); }
.ip { display: flex; align-items: center; gap: 6px; }

.th-sort {
  display: inline-flex; align-items: center; gap: 4px; padding: 0;
  border: 0; background: transparent; color: inherit; font: inherit;
  letter-spacing: inherit; text-transform: inherit; cursor: pointer;
}
.th-sort:hover, .th-sort.is-on { color: var(--text-primary); }
.th-sort__dir { font-size: 10px; opacity: 0.45; }
.th-sort.is-on .th-sort__dir { opacity: 1; color: var(--accent); }
/* 本次会话里换过 IP 的行：新 IP 用强调色，下方带一行原 IP，方便核对 DNS */
.ip.is-changed .ip__v { color: var(--accent); }
/* 竖排：IPv4 在上，原 IP、IPv6 各占一行 */
.ip__v { display: flex; flex-direction: column; min-width: 0; line-height: 1.3; overflow: hidden; }
.ip__v > * { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.ip__old { color: var(--text-tertiary); text-decoration: line-through; }
/* 地址可以被截断，但"+N"不能——它是唯一提示还有别的地址的地方 */
.ip__v6 { display: flex; gap: 4px; color: var(--text-tertiary); }
.ip__v6-addr { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.ip__v6-more { flex: none; }
.ip__copy {
  flex: 0 0 auto; width: 20px; height: 20px; padding: 0;
  border: 0; border-radius: var(--radius-sm); background: transparent;
  color: var(--text-tertiary); font-size: 12px; line-height: 1; cursor: pointer;
  /* 常驻会让这一列很吵，完全隐藏又没人知道它存在。默认压暗，悬停行时点亮。 */
  opacity: 0.35; transition: opacity var(--dur-fast) var(--ease-standard);
}
.table-row:hover .ip__copy { opacity: 1; }
.ip__copy:hover { background: var(--bg-hover); color: var(--text-primary); }
.ip__copy:focus-visible { opacity: 1; }

.toolbar { display: flex; align-items: center; gap: 8px; margin-bottom: 14px; flex-wrap: wrap; }
.toolbar__filters, .toolbar__tools { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.toolbar__spacer { flex: 1 1 auto; }
.head-actions { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.offline {
  font-size: 11px; padding: 3px 9px; border-radius: var(--radius-full);
  border: 1px solid var(--warning); background: var(--warning-soft); color: var(--warning);
}
.load-err {
  margin: 0 0 12px; padding: 10px 14px; border-radius: var(--radius-md);
  border: 1px solid var(--danger); background: var(--danger-soft);
  color: var(--danger); font-size: 12px; line-height: 18px;
}
.toolbar__count { font-size: 11px; opacity: 0.65; }

/* 列拖宽后总宽可能超出卡片，这时让表格内部横向滚动，而不是把操作列裁掉 */
.table { overflow-x: auto; overflow-y: hidden; }
.th { position: relative; min-width: 0; align-self: stretch; display: flex; align-items: center; }
.th.table__right { justify-content: flex-end; }
.th__resize {
  position: absolute; top: 0; bottom: 0; right: 0; width: 7px; z-index: 1;
  cursor: col-resize; touch-action: none;
}
.th__resize::after {
  content: ''; position: absolute; top: 25%; bottom: 25%; right: 3px; width: 1px;
  background: var(--border-default); opacity: 0; transition: opacity var(--dur-fast);
}
.table-head:hover .th__resize::after { opacity: 1; }
.th__resize:hover::after, .th__resize.is-active::after { opacity: 1; width: 2px; background: var(--accent); }
:global(body.is-col-resizing) { cursor: col-resize; user-select: none; }
/* grid-template-columns 由 cols.template 内联给出——列是可隐藏的，
   写死在这里就会和实际渲染的单元格数量对不上。 */
.cols { padding-left: 0; }
.table-head > span:first-child { padding-left: 14px; }
.table__right { text-align: right; padding-right: 14px; }

.cell { min-width: 0; padding-right: 12px; display: flex; align-items: center; gap: 8px; }
.cell--check { padding-left: 14px; justify-content: flex-start; }
.cell--check input { accent-color: var(--accent); width: 15px; height: 15px; cursor: pointer; }
.cell--name, .cell--shape, .cell--boot { flex-direction: column; align-items: flex-start; gap: 0; }
.cell--actions { justify-content: flex-end; padding-right: 12px; }

.name {
  border: 0; background: none; padding: 0; color: var(--text-primary);
  font-size: 13px; font-weight: 500; cursor: pointer; max-width: 100%;
  overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
}
.name:hover { color: var(--accent); }
.name-row { display: flex; align-items: center; gap: 4px; max-width: 100%; min-width: 0; }
/* 与复制 IP 按钮同一套：平时隐藏，悬停行时出现，避免一整列铅笔 */
.name__edit {
  flex: 0 0 auto; width: 18px; height: 18px; padding: 0;
  border: 0; border-radius: var(--radius-sm); background: transparent;
  color: var(--text-tertiary); font-size: 12px; line-height: 1; cursor: pointer;
  opacity: 0; transition: opacity var(--dur-fast) var(--ease-standard);
}
.table-row:hover .name__edit, .name__edit:focus-visible { opacity: 1; }
.name__edit:hover { background: var(--bg-hover); color: var(--text-primary); }
.name-edit {
  width: 100%; height: 26px; padding: 0 6px;
  border: 1px solid var(--accent); border-radius: var(--radius-sm);
  background: var(--bg-surface); color: var(--text-primary);
  font-size: 13px; font-weight: 500; font-family: inherit; outline: none;
}
.name.is-terminated { text-decoration: line-through; }

.is-selected { background: var(--accent-soft); }
.is-dimmed { opacity: 0.6; }
.sel-bar { position: absolute; left: 0; top: 0; bottom: 0; width: 3px; background: var(--accent); z-index: 2; }
.is-fresh { animation: fade-in var(--dur-slow) var(--ease-decelerate); }

.row-progress { position: absolute; left: 0; right: 0; bottom: 0; height: 2px; overflow: hidden; }
.row-wrap { display: flex; flex-direction: column; }
.table-row.has-err { border-bottom-color: transparent; }
.row-err, .m-card__err {
  display: flex; align-items: center; justify-content: space-between; gap: 10px;
  padding: 6px 16px 6px 44px; border-bottom: 1px solid var(--border-subtle);
  background: var(--danger-soft); color: var(--danger); font-size: 12px; line-height: 18px;
}
.m-card__err {
  padding: 7px 10px; border-radius: var(--radius-sm);
  border: 1px solid var(--danger);
}
.row-err__text { flex: 1 1 auto; min-width: 0; word-break: break-word; }
.row-err__close {
  flex: 0 0 auto; border: 0; background: transparent; color: inherit;
  opacity: 0.75; cursor: pointer; padding: 0 4px; font-size: 12px;
}
.row-err__close:hover { opacity: 1; }
.row-progress > span { display: block; height: 2px; width: 40%; background: var(--accent); animation: indeterminate 1.4s var(--ease-standard) infinite; }
.row-sweep { position: absolute; inset: 0; overflow: hidden; pointer-events: none; }
.row-sweep > span {
  position: absolute; top: 0; bottom: 0; width: 38%;
  background: linear-gradient(90deg, transparent, var(--success-soft), transparent);
  animation: sweep 600ms var(--ease-decelerate);
}

.group {
  display: flex; align-items: center; gap: 10px; width: 100%; height: 36px; padding: 0 20px 0 0;
  border: 0; border-bottom: 1px solid var(--border-subtle); background: var(--bg-inset);
  color: var(--text-primary); cursor: pointer; text-align: left;
}
.group__bar { width: 3px; height: 36px; flex: 0 0 auto; }
.group__caret { font-size: 9px; color: var(--text-tertiary); }
.group__code { font-size: 11px; font-weight: 600; }
.group__spacer { flex: 1 1 auto; }

.rows-enter-active { animation: fade-in var(--dur-normal) var(--ease-decelerate); }
.rows-leave-active { animation: fade-in var(--dur-fast) var(--ease-accelerate) reverse; }

.bulk {
  position: fixed; left: 50%; bottom: 28px; transform: translateX(-50%); z-index: 40;
  display: flex; align-items: center; gap: 10px; padding: 10px 14px;
  border-radius: var(--radius-lg); box-shadow: var(--shadow-4);
  animation: rise var(--dur-fast) var(--ease-decelerate);
}
.bulk__n { font-weight: 600; }
.bulk__sep { width: 1px; height: 20px; background: var(--border-default); }
.bulk__close { border: 0; background: none; color: var(--text-tertiary); cursor: pointer; }

/* §9 响应式 */
/* 窄屏隐藏哪些列由 columns.ts 的 minViewport 决定，不再走媒体查询。
   两套规则并存时，CSS 藏掉一列而 grid 模板里那一格还在，整行就会错位。 */

/* ---- 移动端专属实例卡片 ---- */
.m-insts { display: flex; flex-direction: column; gap: 10px; }
.m-group { border-radius: var(--radius-md); overflow: hidden; padding-right: 14px; }
.m-group__alias { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.m-cards { display: flex; flex-direction: column; gap: 10px; }

.m-card {
  position: relative; overflow: hidden;
  padding: 12px 14px 12px 17px;
  display: flex; flex-direction: column; gap: 10px;
}
.m-card__head { display: flex; align-items: flex-start; gap: 10px; }
.m-card__check { display: flex; align-items: center; padding-top: 2px; flex: 0 0 auto; }
.m-card__check input { accent-color: var(--accent); width: 18px; height: 18px; cursor: pointer; }
.m-card__title-wrap { flex: 1 1 auto; min-width: 0; display: flex; flex-direction: column; gap: 5px; }
.m-card__name-row { display: flex; align-items: center; gap: 6px; min-width: 0; }
.m-card__name { font-size: 14px; font-weight: 600; text-align: left; }
.m-card__edit {
  flex: 0 0 auto; width: 26px; height: 26px; padding: 0;
  border: 0; border-radius: var(--radius-sm); background: transparent;
  color: var(--text-tertiary); font-size: 12px; cursor: pointer;
}
.m-card__sub { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }

.m-card__ip {
  display: flex; align-items: center; justify-content: space-between; gap: 10px;
  padding: 8px 10px; border-radius: var(--radius-md);
  background: var(--bg-inset); border: 1px solid var(--border-subtle);
}
.m-card__ip.is-changed .ip__v { color: var(--accent); }
.m-card__copy { flex: 0 0 auto; }

.m-card__specs { display: flex; flex-wrap: wrap; gap: 4px 10px; line-height: 18px; }

.m-card__note-btn { opacity: 1; padding: 4px 8px; background: var(--bg-inset); border-radius: var(--radius-sm); }
.m-card__note-btn.is-empty { opacity: 0.65; }

.m-card__foot {
  display: flex; align-items: center; justify-content: space-between; gap: 8px;
  padding-top: 8px; border-top: 1px solid var(--border-subtle);
}
.m-card__detail { height: 34px; padding: 0 12px; }

/* 触屏设备去掉纯 hover 依赖 */
@media (hover: none) {
  .ip__copy, .name__edit, .note-view.is-empty { opacity: 0.8; }
}

@media (max-width: 767px) {
  .head-actions { justify-content: flex-end; }
  .head-actions .btn { flex: 1 1 auto; }
  .toolbar { flex-direction: column; align-items: stretch; gap: 8px; }
  .toolbar__filters {
    flex-wrap: nowrap; overflow-x: auto; -webkit-overflow-scrolling: touch;
    scrollbar-width: none; padding-bottom: 2px;
  }
  .toolbar__filters::-webkit-scrollbar { display: none; }
  .toolbar__filters .pill { flex: 0 0 auto; white-space: nowrap; }
  .toolbar__spacer { display: none; }
  .toolbar__tools { justify-content: flex-start; }

  .bulk {
    left: 12px; right: 12px; transform: none;
    bottom: calc(12px + env(safe-area-inset-bottom, 0px));
    flex-wrap: wrap; gap: 8px; padding: 10px 12px;
  }
  .bulk__sep { display: none; }
  .bulk__close { margin-left: auto; width: 30px; height: 30px; }
}
</style>
