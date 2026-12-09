<script setup lang="ts">
import { t } from '@/i18n'
import { computed, nextTick, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useStore } from '@/store'
import { acctColor } from '@/lib/format'
import { pageTitle } from '@/router'
import AccountChip from './AccountChip.vue'

const route = useRoute()
const router = useRouter()
const {
  state, transitioning, allRegions,
  toggleAccountFilter, selectAllAccounts,
  toggleRegionFilter, clearRegionFilter, logout
} = useStore()

type PopKind = 'account' | 'region' | 'user'
const openPop = ref<PopKind | null>(null)
const accountBtn = ref<HTMLButtonElement | null>(null)
const regionBtn = ref<HTMLButtonElement | null>(null)
const userBtn = ref<HTMLButtonElement | null>(null)
const popPos = reactive({ top: 62, right: 12 })

function triggerOf(kind: PopKind): HTMLButtonElement | null {
  if (kind === 'account') return accountBtn.value
  if (kind === 'region') return regionBtn.value
  return userBtn.value
}

function placePop() {
  if (!openPop.value) return
  const btn = triggerOf(openPop.value)
  if (!btn) return
  const r = btn.getBoundingClientRect()
  popPos.top = Math.round(r.bottom + 6)
  popPos.right = Math.max(12, Math.round(window.innerWidth - r.right))
}

function closePop() { openPop.value = null }

async function togglePop(which: PopKind) {
  if (openPop.value === which) {
    openPop.value = null
    return
  }
  openPop.value = which
  await nextTick()
  placePop()
}

function onKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape' && openPop.value) openPop.value = null
}

function onViewportChange() {
  if (openPop.value) placePop()
}

watch(openPop, v => {
  const fn = v ? window.addEventListener : window.removeEventListener
  fn('keydown', onKeydown)
  fn('resize', onViewportChange)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKeydown)
  window.removeEventListener('resize', onViewportChange)
})

const crumb = computed(() => pageTitle(route.name))
const allSelected = computed(() => state.accountFilter.size === state.accounts.length)
const filterLabel = computed(() =>
  allSelected.value ? t.ui.allAccounts : t.ui.nAccounts(state.accountFilter.size)
)
const dots = computed(() =>
  state.accounts.filter(a => state.accountFilter.has(a.id)).map(a => acctColor(a.colorIndex))
)

/** 区域筛选：空集即"全部区域"。 */
const regionLabel = computed(() =>
  state.regionFilter.size === 0 ? t.ui.allRegions : t.ui.nRegions(state.regionFilter.size)
)

const initial = computed(() => (state.username || 'A').charAt(0).toUpperCase())

async function doLogout() {
  closePop()
  await logout()
  router.push('/login')
}
</script>

<template>
  <header class="top glass">
    <button type="button" class="top__menu" :aria-label="t.nav.openMenu"
            :aria-expanded="state.mobileNavOpen" @click="state.mobileNavOpen = !state.mobileNavOpen">
      <svg width="18" height="18" viewBox="0 0 18 18" fill="none" aria-hidden="true">
        <path d="M2.5 4.5h13M2.5 9h13M2.5 13.5h13" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
      </svg>
    </button>

    <nav class="top__crumbs" :aria-label="t.ui.breadcrumb">
      <span class="dim top__crumb-root">OCI Core</span>
      <span class="dim-3 top__crumb-sep">/</span>
      <span class="top__here">{{ crumb }}</span>
    </nav>

    <button class="top__search" :aria-label="t.ui.paletteLabel" @click="state.paletteOpen = true">
      <span>⌕</span>
      <span class="top__search-label">{{ t.ui.searchHint }}</span>
      <span class="top__kbd mono">⌘K</span>
    </button>

    <span class="top__spacer" />

    <div class="top__filter-wrap">
      <button ref="accountBtn" class="top__control" :class="{ 'is-active': !allSelected }" @click="togglePop('account')"
              aria-haspopup="listbox" :aria-expanded="openPop === 'account'">
        <span class="top__dots">
          <span v-for="c in dots" :key="c" class="top__dot" :style="{ background: c }" />
        </span>
        <span class="top__control-label">{{ filterLabel }}</span>
        <span class="dim-3">▾</span>
      </button>
    </div>

    <div class="top__filter-wrap">
      <button ref="regionBtn" class="top__control" :class="{ 'is-active': state.regionFilter.size > 0 }"
              @click="togglePop('region')" aria-haspopup="listbox" :aria-expanded="openPop === 'region'">
        <span class="top__control-label">{{ regionLabel }}</span><span class="dim-3">▾</span>
      </button>
    </div>

    <button v-if="transitioning.length" class="top__transitions"
            @click="state.stateFilter = 'transition'; router.push('/instances')">
      <span class="top__pulse"><span /></span>
      <span class="mono">{{ transitioning.length }}</span>
      <span class="top__trans-label">{{ t.ui.transitioning }}</span>
    </button>

    <span class="top__sep" />

    <div class="top__filter-wrap">
      <button ref="userBtn" class="top__avatar" :title="state.username" @click="togglePop('user')">
        {{ initial }}
      </button>
    </div>
  </header>

  <!-- Teleport 到 body：.top.glass 带 backdrop-filter，会截获后代 fixed 定位的包含块，
       不脱离出来的话遮罩层只覆盖 56px 顶栏，点击页面主体关不掉弹层。 -->
  <Teleport to="body">
    <div v-if="openPop" class="top__scrim" @click="closePop()" />

    <div v-if="openPop === 'account'" class="top__pop" role="listbox"
         :style="{ '--pop-top': `${popPos.top}px`, '--pop-right': `${popPos.right}px` }">
      <button class="top__pop-all" @click="selectAllAccounts()">{{ t.ui.selectAll }} <span class="mono">{{ state.accounts.length }}</span></button>
      <hr />
      <button v-for="a in state.accounts" :key="a.id" class="top__pop-row"
              role="option" :aria-selected="state.accountFilter.has(a.id)"
              @click="toggleAccountFilter(a.id)">
        <span class="top__check" :class="{ 'is-on': state.accountFilter.has(a.id) }">✓</span>
        <AccountChip :account="a" variant="full" />
      </button>
    </div>

    <div v-if="openPop === 'region'" class="top__pop" role="listbox"
         :style="{ '--pop-top': `${popPos.top}px`, '--pop-right': `${popPos.right}px` }">
      <button class="top__pop-all" @click="clearRegionFilter()">
        {{ t.ui.allRegions }} <span class="mono">{{ allRegions.length }}</span>
      </button>
      <hr />
      <button v-for="r in allRegions" :key="r" class="top__pop-row"
              role="option" :aria-selected="state.regionFilter.has(r)"
              @click="toggleRegionFilter(r)">
        <span class="top__check" :class="{ 'is-on': state.regionFilter.has(r) }">✓</span>
        <span class="mono t-xs">{{ r }}</span>
      </button>
    </div>

    <div v-if="openPop === 'user'" class="top__pop top__pop--user"
         :style="{ '--pop-top': `${popPos.top}px`, '--pop-right': `${popPos.right}px` }">
      <p class="top__user">{{ state.username || t.ui.notSignedIn }}</p>
      <hr />
      <button class="top__pop-row" @click="closePop(); router.push('/settings')">{{ t.ui.settings }}</button>
      <button class="top__pop-row" @click="doLogout()">{{ t.ui.signOut }}</button>
    </div>
  </Teleport>
</template>

<style scoped>
.top {
  height: var(--topbar-h); flex: 0 0 auto; display: flex; align-items: center; gap: 12px;
  padding: 0 20px; border: 0; border-bottom: 1px solid var(--border-subtle);
  position: sticky; top: 0; z-index: 20; min-width: 0;
}
.top__menu {
  display: none; width: 36px; height: 36px; flex: 0 0 auto; align-items: center; justify-content: center;
  border: 1px solid var(--border-default); border-radius: var(--radius-md);
  background: var(--bg-inset); color: var(--text-primary); cursor: pointer; padding: 0;
}
.top__menu:hover { border-color: var(--border-strong); background: var(--bg-hover); }
.top__crumbs { display: flex; align-items: center; gap: 8px; font-size: 13px; min-width: 0; }
.top__here { color: var(--text-primary); font-weight: 500; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.top__spacer { flex: 1 1 auto; }

.top__search {
  display: flex; align-items: center; gap: 10px; width: 250px; height: 32px; padding: 0 10px;
  border-radius: var(--radius-md); border: 1px solid var(--border-default);
  background: var(--bg-inset); color: var(--text-tertiary); font-size: 12px; cursor: pointer;
}
.top__search:hover { border-color: var(--border-strong); }
.top__search-label { flex: 1 1 auto; text-align: left; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.top__kbd { font-size: 11px; padding: 1px 5px; border-radius: var(--radius-sm); border: 1px solid var(--border-default); }

.top__control {
  display: flex; align-items: center; gap: 8px; height: 32px; padding: 0 10px; max-width: 100%;
  border-radius: var(--radius-md); border: 1px solid var(--border-default);
  background: var(--bg-inset); color: var(--text-primary); font-size: 12px; cursor: pointer; white-space: nowrap;
}
.top__control:hover { border-color: var(--border-strong); }
.top__control.is-active { border-color: var(--accent); }
.top__control-label { min-width: 0; overflow: hidden; text-overflow: ellipsis; }
.top__dots { display: flex; gap: 3px; }
.top__dot { width: 6px; height: 6px; border-radius: var(--radius-full); }

.top__filter-wrap { position: relative; min-width: 0; }
.top__scrim { position: fixed; inset: 0; z-index: 42; }
.top__pop {
  position: fixed; z-index: 43; top: var(--pop-top); right: var(--pop-right);
  width: 268px; max-width: calc(100vw - 24px); max-height: 70vh; overflow-y: auto; padding: 6px;
  border-radius: var(--radius-md); border: 1px solid var(--border-default);
  background: var(--bg-elevated); box-shadow: var(--shadow-3);
  animation: rise var(--dur-fast) var(--ease-decelerate);
}
.top__pop hr { border: 0; border-top: 1px solid var(--border-subtle); margin: 4px 0; }
.top__pop-all, .top__pop-row {
  display: flex; align-items: center; gap: 9px; width: 100%; min-height: 34px; padding: 0 10px;
  border: 0; border-radius: var(--radius-sm); background: transparent; color: var(--text-primary);
  font-size: 12px; cursor: pointer; text-align: left;
}
.top__pop-all { min-height: 30px; color: var(--accent); justify-content: space-between; }
.top__pop-row:hover, .top__pop-all:hover { background: var(--bg-hover); }
.top__check {
  width: 14px; height: 14px; flex: 0 0 auto; display: flex; align-items: center; justify-content: center;
  border-radius: 4px; border: 1px solid var(--border-strong); color: transparent; font-size: 9px;
}
.top__check.is-on { background: var(--accent); border-color: var(--accent); color: var(--bg-base); }

.top__transitions {
  display: flex; align-items: center; gap: 8px; height: 32px; padding: 0 11px; flex: 0 0 auto;
  border-radius: var(--radius-full); border: 1px solid var(--accent);
  background: var(--accent-soft); color: var(--accent);
  font-size: 12px; font-weight: 500; cursor: pointer; white-space: nowrap;
}
.top__pulse { position: relative; width: 6px; height: 6px; flex: 0 0 auto; }
.top__pulse::before, .top__pulse > span {
  content: ''; position: absolute; inset: 0; border-radius: var(--radius-full); background: var(--accent);
}
.top__pulse::before { animation: pulse 2s ease-in-out infinite; }
.top__pulse > span { animation: ring 2s ease-out infinite; }

.top__sep { width: 1px; height: 22px; flex: 0 0 auto; background: var(--border-subtle); }
.top__pop--user { min-width: 168px; width: 188px; }
.top__user { margin: 0; padding: 8px 12px; font-size: 12px; color: var(--text-secondary); }
.top__avatar {
  width: 28px; height: 28px; flex: 0 0 auto; border: 0; border-radius: var(--radius-full);
  background: var(--acct-5); color: #fff; font-size: 11px; font-weight: 600;
  display: flex; align-items: center; justify-content: center; cursor: pointer;
  padding: 0;
}

@media (max-width: 1023px) {
  .top { padding: 0 14px; gap: 8px; }
  .top__menu { display: inline-flex; }
  .top__crumb-root, .top__crumb-sep { display: none; }
  .top__here { font-size: 14px; font-weight: 600; }
  .top__search { width: 180px; }
  .top__kbd { display: none; }
}

@media (max-width: 767px) {
  .top { padding: 0 10px; gap: 6px; }
  .top__crumbs { flex: 1 1 auto; }
  .top__spacer { display: none; }
  .top__search { width: 34px; height: 34px; padding: 0; justify-content: center; flex: 0 0 auto; font-size: 15px; }
  .top__search-label { display: none; }
  .top__control { height: 34px; padding: 0 8px; gap: 5px; font-size: 11px; }
  .top__control-label { max-width: 66px; }
  .top__dots { display: none; }
  .top__transitions { height: 34px; padding: 0 8px; gap: 5px; }
  .top__trans-label { display: none; }
  .top__sep { display: none; }
  .top__avatar { width: 32px; height: 32px; font-size: 12px; }
  .top__pop { left: 12px; right: 12px; width: auto; max-width: none; max-height: 65dvh; }
  .top__pop--user { left: auto; right: 10px; width: 196px; }
  .top__pop-row, .top__pop-all { min-height: 40px; font-size: 13px; }
}
</style>
