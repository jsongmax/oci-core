<script setup lang="ts">
import { computed, onBeforeUnmount, watch } from 'vue'
import { useRoute } from 'vue-router'
import { useStore } from '@/store'
import BrandMark from '@/components/BrandMark.vue'
import { locale, setLocale, t } from '@/i18n'

const route = useRoute()
const { state, visibleInstances, activeJobCount } = useStore()

const items = computed(() => [
  { to: '/overview', icon: '▦', label: t.nav.side.overview },
  { to: '/accounts', icon: '⬡', label: t.nav.side.accounts, badge: state.accounts.length },
  { to: '/instances', icon: '▤', label: t.nav.side.instances, badge: visibleInstances.value.filter(i => i.state !== 'TERMINATED').length },
  { to: '/network', icon: '⌗', label: t.nav.side.network },
  { to: '/storage', icon: '◱', label: t.nav.side.storage },
  // 按账号盘点：网络、存储两页按资源类型跨账号聚合，这一页反过来按账号看。
  { to: '/resources', icon: '▣', label: t.nav.side.resources },
  // 徽标只数进行中的：已结束的任务不需要注意力。
  { to: '/jobs', icon: '◷', label: t.nav.side.jobs, badge: activeJobCount.value, live: activeJobCount.value > 0 },
  { to: '/capacity', icon: '◇', label: t.nav.side.capacity },
  { to: '/billing', icon: '¤', label: t.nav.side.billing },
  { to: '/hunt', icon: '◈', label: t.nav.side.hunt },
  { to: '/proxies', icon: '⇄', label: t.nav.side.proxies },
  { to: '/notifications', icon: '✎', label: t.nav.side.notifications },
  { to: '/settings', icon: '⚙', label: t.nav.side.settings }
])

/** 磁吸指示器（§7 Tier 2.11）：只动 transform */
const activeIndex = computed(() => Math.max(0, items.value.findIndex(i => route.path.startsWith(i.to))))

function closeMobileNav() {
  state.mobileNavOpen = false
}

// 路由切换自动收起移动端导航抽屉
watch(() => route.fullPath, () => { state.mobileNavOpen = false })

function onKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape' && state.mobileNavOpen) state.mobileNavOpen = false
}

watch(() => state.mobileNavOpen, open => {
  if (open) window.addEventListener('keydown', onKeydown)
  else window.removeEventListener('keydown', onKeydown)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKeydown)
})
</script>

<template>
  <Transition name="scrim">
    <div v-if="state.mobileNavOpen" class="side__scrim" aria-hidden="true" @click="closeMobileNav()" />
  </Transition>

  <nav class="side" :class="{ 'is-collapsed': state.sidebarCollapsed, 'is-mobile-open': state.mobileNavOpen }"
       :aria-label="t.nav.mainNav">
    <div class="side__brand">
      <BrandMark class="side__mark" :size="18" />
      <span class="side__name">OCI Core</span>
      <button type="button" class="side__close" :aria-label="t.nav.closeMenu" @click="closeMobileNav()">✕</button>
    </div>

    <div class="side__nav" :style="{ '--active-index': activeIndex }">
      <span class="side__indicator" />
      <RouterLink v-for="item in items" :key="item.to" :to="item.to" class="side__item" :title="item.label"
                  @click="closeMobileNav()">
        <span class="side__icon">{{ item.icon }}</span>
        <span class="side__label">{{ item.label }}</span>
        <span v-if="item.badge" class="side__badge mono" :class="{ 'is-live': item.live }">{{ item.badge }}</span>
      </RouterLink>
    </div>

    <div class="side__foot">
      <button class="side__item side__item--btn" :title="state.theme === 'dark' ? t.nav.toLight : t.nav.toDark"
              @click="state.theme = state.theme === 'dark' ? 'light' : 'dark'">
        <span class="side__icon">{{ state.theme === 'dark' ? '☾' : '☀' }}</span>
        <span class="side__label">{{ state.theme === 'dark' ? t.nav.toLight : t.nav.toDark }}</span>
      </button>
      <button class="side__item side__item--btn side__collapse-btn" :title="state.sidebarCollapsed ? t.nav.expand : t.nav.collapse"
              @click="state.sidebarCollapsed = !state.sidebarCollapsed">
        <span class="side__icon">{{ state.sidebarCollapsed ? '»' : '«' }}</span>
        <span class="side__label">{{ state.sidebarCollapsed ? t.nav.expand : t.nav.collapse }}</span>
      </button>
      <button class="side__item side__item--btn" :title="t.common.language"
              @click="setLocale(locale === 'zh-CN' ? 'en' : 'zh-CN')">
        <span class="side__icon">{{ locale === 'zh-CN' ? 'EN' : '中' }}</span>
        <span class="side__label">{{ t.nav.switchLanguage }}</span>
      </button>
    </div>
  </nav>
</template>

<style scoped>
.side__scrim { display: none; }

.side {
  width: var(--sidebar-w); flex: 0 0 auto; display: flex; flex-direction: column;
  background: var(--bg-surface); border-right: 1px solid var(--border-subtle);
  transition: width var(--dur-normal) var(--ease-standard);
}
.side.is-collapsed { width: var(--sidebar-w-collapsed); }
.side.is-collapsed .side__brand { padding: 0 22px; }
.side.is-collapsed .side__item { padding: 0 14px; }
.side.is-collapsed .side__indicator { left: 4px; }
.side.is-collapsed .side__label, .side.is-collapsed .side__badge, .side.is-collapsed .side__name { opacity: 0; }

.side__brand {
  height: var(--topbar-h); flex: 0 0 auto; display: flex; align-items: center; gap: 9px; padding: 0 18px;
  border-bottom: 1px solid var(--border-subtle); overflow: hidden;
  transition: padding var(--dur-normal) var(--ease-standard);
}
.side__mark { flex: 0 0 auto; color: var(--accent); }
.side__name { font-size: 14px; font-weight: 600; white-space: nowrap; transition: opacity var(--dur-fast); }
.side__close {
  display: none; margin-left: auto; width: 34px; height: 34px; flex: 0 0 auto;
  align-items: center; justify-content: center; border: 0; border-radius: var(--radius-md);
  background: transparent; color: var(--text-secondary); font-size: 14px; cursor: pointer;
}
.side__close:hover { background: var(--bg-hover); color: var(--text-primary); }

.side__nav {
  position: relative; flex: 1 1 auto; min-height: 0; padding: 10px 8px;
  overflow-y: auto; overflow-x: hidden; -webkit-overflow-scrolling: touch;
  --side-stride: 40px;
}
.side__indicator {
  position: absolute; left: 8px; top: 18px; width: 3px; height: 22px;
  border-radius: var(--radius-full); background: var(--accent);
  transform: translateY(calc(var(--active-index, 0) * var(--side-stride)));
  transition: transform 320ms var(--ease-spring), left var(--dur-normal) var(--ease-standard);
}
.side__item {
  display: flex; align-items: center; gap: 12px; height: 38px; padding: 0 12px; margin-bottom: 2px;
  border: 0; width: 100%; border-radius: var(--radius-md); background: transparent;
  color: var(--text-secondary); font-size: 13px; cursor: pointer; text-align: left;
  transition: background var(--dur-fast), color var(--dur-fast), padding var(--dur-normal) var(--ease-standard);
}
.side__item:hover { background: var(--bg-hover); color: var(--text-primary); }
.side__item:focus-visible { outline: 2px solid var(--accent); outline-offset: -2px; }
.side__item.router-link-active { background: var(--bg-hover); color: var(--text-primary); font-weight: 600; }
.side__icon { width: 18px; flex: 0 0 auto; text-align: center; font-size: 14px; }
.side__label { flex: 1 1 auto; white-space: nowrap; transition: opacity var(--dur-fast); }
.side__badge {
  min-width: 20px; height: 18px; padding: 0 6px; display: flex; align-items: center; justify-content: center;
  border-radius: var(--radius-full); background: var(--bg-inset); border: 1px solid var(--border-subtle);
  color: var(--text-secondary); font-size: 11px; font-weight: 500; transition: opacity var(--dur-fast);
}
.side__badge.is-live { border-color: var(--accent); color: var(--accent); }
.side__foot {
  flex: 0 0 auto; padding: 10px 8px; border-top: 1px solid var(--border-subtle);
  display: flex; flex-direction: column; gap: 2px;
}
.side__item--btn { height: 34px; }

/* 1024–1279：紧凑桌面端固定为居中 64px 图标条 */
@media (max-width: 1279px) and (min-width: 1024px) {
  .side { width: var(--sidebar-w-collapsed); }
  .side .side__brand { padding: 0 22px; }
  .side .side__item { padding: 0 14px; }
  .side .side__indicator { left: 4px; }
  .side .side__label, .side .side__badge, .side .side__name { opacity: 0; }
  .side__collapse-btn { display: none; }
}

/* ≤1023：平板与手机端侧边栏抽屉化（顶栏汉堡触发），恢复完整文字与触控高度 */
@media (max-width: 1023px) {
  .side__scrim {
    display: block; position: fixed; inset: 0; z-index: 44;
    background: var(--scrim); backdrop-filter: blur(2px);
  }
  .side,
  .side.is-collapsed {
    position: fixed; top: 0; bottom: 0; left: 0; z-index: 45;
    width: min(280px, 84vw);
    box-shadow: none;
    transform: translateX(-100%);
    transition: transform var(--dur-normal) var(--ease-decelerate);
  }
  .side.is-mobile-open {
    transform: translateX(0);
    box-shadow: var(--shadow-4);
  }
  .side .side__brand,
  .side.is-collapsed .side__brand { padding: 0 12px 0 18px; }
  .side .side__label,
  .side .side__badge,
  .side .side__name,
  .side.is-collapsed .side__label,
  .side.is-collapsed .side__badge,
  .side.is-collapsed .side__name { opacity: 1; }
  .side__close { display: inline-flex; }
  .side__collapse-btn { display: none; }
  .side__nav { --side-stride: 46px; padding: 10px 10px; }
  .side__indicator,
  .side.is-collapsed .side__indicator { left: 10px; top: 21px; }
  .side__item,
  .side.is-collapsed .side__item { height: 44px; padding: 0 12px; font-size: 14px; }
  .side__item--btn { height: 40px; }
  .side__foot { padding: 10px 10px calc(10px + env(safe-area-inset-bottom, 0px)); }
}
</style>
