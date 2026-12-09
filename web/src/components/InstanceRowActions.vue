<script setup lang="ts">
/** §4.4.2 行内操作安全分级：L1 直接 / L2 确认 / L3 输名确认（藏在 ⋯ 底部） */
import { t } from '@/i18n'
import { computed, nextTick, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { useStore } from '@/store'
import { isTransitional } from '@/lib/lifecycle'
import type { Instance } from '@/types'
import { copy } from '@/lib/format'
import { mask } from '@/lib/mask'
import ActionIcon from '@/components/ActionIcon.vue'

const props = defineProps<{ instance: Instance }>()
const {
  state, ask, toast, toastError, openDrawer, trackJob,
  start, stop, restart, requestForceRestart, terminate
} = useStore()

const menuOpen = ref(false)
const menuEl = ref<HTMLElement>()
const dotsEl = ref<HTMLButtonElement>()

/**
 * 菜单挂到 body 上，用 fixed 定位。
 *
 * 原来是 absolute 定位在行内。表格卡片 .card.table 为了裁圆角用了
 * overflow: hidden，于是菜单被切掉一半——实测 6 项只露出 2 项，
 * 下面的强制重启、更换 IP、分离引导卷、终止实例全部看不见。而且切得
 * 干干净净，看起来像"这个菜单本来就只有两项"，不像出了问题。
 *
 * 任何祖先加一句 overflow 都会重现这个 bug，所以不去改卡片的 overflow，
 * 而是让菜单彻底离开那棵子树。
 */
const pos = reactive({ top: 0, right: 0 })
const MENU_GAP = 6
const VIEWPORT_MARGIN = 8

function place() {
  const btn = dotsEl.value
  const menu = menuEl.value
  if (!btn || !menu) return
  const r = btn.getBoundingClientRect()
  const h = menu.offsetHeight

  let top = r.bottom + MENU_GAP
  // 列表末尾的行，菜单往下放会掉出视口，翻到按钮上方。
  if (top + h > window.innerHeight - VIEWPORT_MARGIN) {
    top = Math.max(VIEWPORT_MARGIN, r.top - MENU_GAP - h)
  }
  pos.top = top
  pos.right = Math.max(VIEWPORT_MARGIN, window.innerWidth - r.right)
}

async function toggleMenu() {
  if (menuOpen.value) {
    menuOpen.value = false
    return
  }
  menuOpen.value = true
  // 要等菜单渲染出来才量得到高度，否则翻转判断永远用 0。
  await nextTick()
  place()
}

// 脱离了文档流就不会跟着行走了，滚动和缩放时得自己跟上。
// capture 是必须的：真正滚动的是 .shell__content，不是 window。
function onViewportChange() {
  if (menuOpen.value) place()
}

function onKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape') menuOpen.value = false
}

watch(menuOpen, open => {
  if (open) {
    window.addEventListener('scroll', onViewportChange, true)
    window.addEventListener('resize', onViewportChange)
    window.addEventListener('keydown', onKeydown)
  } else {
    window.removeEventListener('scroll', onViewportChange, true)
    window.removeEventListener('resize', onViewportChange)
    window.removeEventListener('keydown', onKeydown)
  }
})

onBeforeUnmount(() => {
  window.removeEventListener('scroll', onViewportChange, true)
  window.removeEventListener('resize', onViewportChange)
  window.removeEventListener('keydown', onKeydown)
})
const busy = computed(() => !!props.instance.busy)
/** 过渡期间或请求在途时禁用该行所有操作按钮（§6.3 硬规则 2） */
const locked = computed(() => isTransitional(props.instance.state) || busy.value)

function forceRestart() {
  requestForceRestart(props.instance.id)
}

const hasPublicIp = computed(() => !!props.instance.publicIp && props.instance.publicIp !== '—')

const shownIp = (ip: string) => (ip && ip !== '—' && state.privacyMode ? mask(ip, 'ip') : ip)

function copySsh() {
  const cmd = `ssh ${props.instance.sshUser}@${props.instance.publicIp}`
  const shown = `ssh ${props.instance.sshUser}@${shownIp(props.instance.publicIp)}`
  copy(cmd).then(() => toast({ tone: 'accent', title: t.rowActions.sshCopied, body: shown }))
}

function changeIp() {
  const i = props.instance
  ask({
    level: 2, title: t.rowActions.changeIpTitle(i.name),
    body: t.rowActions.changeIpBody(shownIp(i.publicIp)),
    okLabel: t.rowActions.changeIp,
    onConfirm: async () => {
      try {
        const { instances } = await import('@/api')
        // 换 IP 要删旧地址、等释放、申请新地址，在后台任务里跑；
        // 新 IP 由任务收尾时的提示给出。
        const { job } = await instances.changeIp(i.id)
        trackJob(job)
      } catch (err) {
        toastError(t.rowActions.changeIpFailed, err)
      }
    }
  })
}

/**
 * 分离引导卷需要挂载关系的 OCID，行内拿不到——那是详情接口才返回的。
 * 因此这里只负责把用户送到详情抽屉的存储页，真正的操作在那里执行。
 */
function detachBoot() {
  menuOpen.value = false
  openDrawer({ kind: 'instance', id: props.instance.id, tab: 'storage' })
}

function askTerminate() {
  const i = props.instance
  ask({
    level: 3, title: t.rowActions.terminateTitle(i.name),
    body: t.rowActions.terminateBody,
    noun: i.name, nounLabel: t.rowActions.instanceName,
    losses: [
      t.rowActions.lossInstance,
      t.rowActions.lossBoot(i.name, i.bootGb),
      t.rowActions.lossIp(shownIp(i.publicIp))
    ],
    okLabel: t.rowActions.terminatePermanently,
    onConfirm: () => terminate(i.id)
  })
}
</script>

<template>
  <div class="acts">
    <!-- 开机与关机共用电源图标，靠颜色和 title / aria-label 区分：
         颜色不能是唯一的信息载体 -->
    <button v-if="instance.state === 'STOPPED'" class="icon-btn" :disabled="locked"
            :title="t.rowActions.start" :aria-label="t.rowActions.start" style="color: var(--success)" @click="start(instance.id)">
      <span :class="{ 'is-spinning': busy }"><ActionIcon name="power" /></span>
    </button>
    <button v-else class="icon-btn" :disabled="locked" :title="t.rowActions.stop" :aria-label="t.rowActions.stop" @click="stop(instance.id)">
      <span :class="{ 'is-spinning': busy }"><ActionIcon name="power" /></span>
    </button>
    <button class="icon-btn" :disabled="locked || instance.state !== 'RUNNING'"
            :title="t.rowActions.softReboot" :aria-label="t.rowActions.softReboot" @click="restart(instance.id)">
      <ActionIcon name="restart" />
    </button>
    <button class="icon-btn" :disabled="!hasPublicIp"
            :title="hasPublicIp ? t.rowActions.copySsh(instance.sshUser) : t.rowActions.noPublicIp"
            :aria-label="t.rowActions.copySshLabel" @click="copySsh()">
      <ActionIcon name="terminal" />
    </button>

    <button ref="dotsEl" class="icon-btn" aria-haspopup="menu" :aria-label="t.rowActions.moreActions"
            :aria-expanded="menuOpen" @click="toggleMenu()">⋯</button>

    <Teleport to="body">
    <div v-if="menuOpen" class="acts__scrim" @click="menuOpen = false" />
    <div v-if="menuOpen" ref="menuEl" class="acts__menu" role="menu"
         :style="{ top: `${pos.top}px`, right: `${pos.right}px` }">
      <button role="menuitem" @click="menuOpen = false; openDrawer({ kind: 'instance', id: instance.id, tab: 'overview' })">
        {{ t.rowActions.viewDetails }}
      </button>
      <button role="menuitem" @click="menuOpen = false; openDrawer({ kind: 'instance', id: instance.id, tab: 'storage' })">
        {{ t.rowActions.changeShape }}<span v-if="instance.state === 'RUNNING'" class="acts__hint">{{ t.rowActions.willReboot }}</span>
      </button>
      <hr />
      <button role="menuitem" class="is-warning" :disabled="locked || instance.state !== 'RUNNING'" @click="menuOpen = false; forceRestart()">
        {{ t.rowActions.forceReboot }}<span class="acts__hint">L2</span>
      </button>
      <button role="menuitem" class="is-warning" :disabled="locked" @click="menuOpen = false; changeIp()">
        {{ t.rowActions.changePublicIp }}<span class="acts__hint">L2</span>
      </button>
      <button role="menuitem" class="is-warning" :disabled="locked" @click="menuOpen = false; detachBoot()">
        {{ t.rowActions.detachBoot }}<span class="acts__hint">L2</span>
      </button>
      <hr />
      <!-- L3：红色文字，菜单最底部，可在设置中全局禁用 -->
      <button v-if="state.options.allowTerminate" role="menuitem" class="is-danger"
              :disabled="locked" @click="menuOpen = false; askTerminate()">
        {{ t.rowActions.terminate }}<span class="acts__hint">L3</span>
      </button>
      <button v-else role="menuitem" class="is-disabled" disabled>
        {{ t.rowActions.terminate }}<span class="acts__hint">{{ t.rowActions.disabledInSettings }}</span>
      </button>
    </div>
    </Teleport>
  </div>
</template>

<style scoped>
.acts { position: relative; display: flex; align-items: center; gap: 4px; }
.is-spinning { display: inline-block; animation: spin 700ms linear infinite; }

.acts__scrim { position: fixed; inset: 0; z-index: 44; }
.acts__menu {
  /* fixed + teleport：绝对定位会被表格卡片的 overflow: hidden 裁掉。 */
  position: fixed; z-index: 45; width: 228px; max-width: calc(100vw - 16px); padding: 6px;
  border-radius: var(--radius-md); border: 1px solid var(--border-default);
  background: var(--bg-elevated); box-shadow: var(--shadow-3);
  animation: rise var(--dur-fast) var(--ease-decelerate);
}
.acts__menu button {
  display: flex; align-items: center; justify-content: space-between; gap: 10px;
  width: 100%; height: 32px; padding: 0 10px; border: 0; border-radius: var(--radius-sm);
  background: transparent; color: var(--text-primary); font-size: 13px; cursor: pointer; text-align: left;
}
.acts__menu button:hover:not([disabled]) { background: var(--bg-hover); }
.acts__menu button[disabled] { opacity: 0.5; cursor: not-allowed; }
.acts__menu hr { border: 0; border-top: 1px solid var(--border-subtle); margin: 4px 0; }
.acts__menu .is-warning { color: var(--warning); }
.acts__menu .is-danger { color: var(--danger); }
.acts__hint { font-size: 11px; color: var(--text-tertiary); }

@media (max-width: 767px) {
  .acts { gap: 6px; }
  .acts__menu { width: 248px; }
  .acts__menu button { height: 40px; font-size: 14px; }
}
</style>
