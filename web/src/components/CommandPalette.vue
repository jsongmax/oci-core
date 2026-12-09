<script setup lang="ts">
/** §3.3 全局搜索：跨账号搜实例名 / OCID / IP / 账号别名，结果带身份色条 */
import { t } from '@/i18n'
import { computed, nextTick, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { useStore } from '@/store'
import { useOverlayStack } from '@/composables/useOverlayStack'
import MaskedText from '@/components/MaskedText.vue'
import { acctColor } from '@/lib/format'

const router = useRouter()
const { state, accountById, openDrawer } = useStore()
const query = ref('')
const input = ref<HTMLInputElement | null>(null)
const palRef = ref<HTMLElement | null>(null)
const bodyRef = ref<HTMLElement | null>(null)
const activeIndex = ref(0)

useOverlayStack({
  active: () => state.paletteOpen,
  getContainer: () => palRef.value,
  onEscape: () => { state.paletteOpen = false },
  trapFocus: true
})

watch(() => state.paletteOpen, open => {
  activeIndex.value = 0
  if (open) requestAnimationFrame(() => input.value?.focus())
  else query.value = ''
}, { immediate: true })

const q = computed(() => query.value.trim().toLowerCase())
watch(q, () => { activeIndex.value = 0 })

const instanceHits = computed(() => {
  const list = state.instances.filter(i =>
    // 用完整 OCID 而不是 ocidTail：搜索框上写着"OCID"，粘贴一整条
    // ocid1.instance.oc1... 却搜不到——尾巴装不下整条 OCID。
    !q.value || `${i.name}${i.publicIp}${i.privateIp}${i.ipv6.join(' ')}${i.id}`.toLowerCase().includes(q.value))
  return list.slice(0, 6)
})
const accountHits = computed(() => {
  const list = state.accounts.filter(a =>
    !q.value || `${a.alias}${a.code}${a.email}${a.tenancyOcid}${a.tenancyTail}`.toLowerCase().includes(q.value))
  return list.slice(0, 4)
})

const flatHits = computed(() => [
  ...instanceHits.value.map(i => ({ kind: 'instance' as const, id: i.id })),
  ...accountHits.value.map(a => ({ kind: 'account' as const, id: a.id }))
])

function scrollActiveIntoView() {
  void nextTick(() => {
    const activeEl = bodyRef.value?.querySelector<HTMLElement>('.pal__row.is-active')
    activeEl?.scrollIntoView({ block: 'nearest' })
  })
}

function onPaletteKeydown(e: KeyboardEvent) {
  const total = flatHits.value.length
  if (e.key === 'ArrowDown') {
    e.preventDefault()
    if (total > 0) {
      activeIndex.value = (activeIndex.value + 1) % total
      scrollActiveIntoView()
    }
    return
  }
  if (e.key === 'ArrowUp') {
    e.preventDefault()
    if (total > 0) {
      activeIndex.value = (activeIndex.value - 1 + total) % total
      scrollActiveIntoView()
    }
    return
  }
  if (e.key === 'Enter' && document.activeElement === input.value) {
    const hit = flatHits.value[activeIndex.value]
    if (!hit) return
    e.preventDefault()
    if (hit.kind === 'instance') goInstance(hit.id)
    else goAccount(hit.id)
  }
}

function goInstance(id: string) {
  state.paletteOpen = false
  router.push('/instances').then(() => openDrawer({ kind: 'instance', id }))
}
function goAccount(id: string) {
  state.paletteOpen = false
  router.push('/accounts').then(() => openDrawer({ kind: 'account', id }))
}
</script>

<template>
  <Transition name="scrim">
    <div v-if="state.paletteOpen" class="scrim" @click.self="state.paletteOpen = false">
      <div ref="palRef" class="pal" role="dialog" aria-modal="true" :aria-label="t.ui.paletteLabel"
           @keydown="onPaletteKeydown">
        <div class="pal__head">
          <span class="dim-3">⌕</span>
          <input ref="input" v-model="query" class="pal__input" :placeholder="t.ui.palettePlaceholder" />
          <span class="pal__kbd mono">ESC</span>
          <button type="button" class="pal__close" :aria-label="t.common.close" @click="state.paletteOpen = false">✕</button>
        </div>
        <div ref="bodyRef" class="pal__body" role="listbox">
          <template v-if="instanceHits.length">
            <p class="pal__group">{{ t.ui.paletteInstances }}</p>
            <button v-for="(i, idx) in instanceHits" :key="i.id" type="button" role="option"
                    class="pal__row" :class="{ 'is-active': activeIndex === idx }"
                    :aria-selected="activeIndex === idx"
                    @mouseenter="activeIndex = idx" @click="goInstance(i.id)">
              <span class="pal__bar" :style="{ background: acctColor(accountById(i.accountId).colorIndex) }" />
              <span class="pal__title">{{ i.name }}</span>
              <span class="pal__sub mono"><MaskedText :value="i.publicIp" kind="ip" /></span>
              <span class="pal__code mono" :style="{ color: acctColor(accountById(i.accountId).colorIndex) }">
                {{ accountById(i.accountId).code }}
              </span>
            </button>
          </template>
          <template v-if="accountHits.length">
            <p class="pal__group">{{ t.ui.paletteAccounts }}</p>
            <button v-for="(a, idx) in accountHits" :key="a.id" type="button" role="option"
                    class="pal__row" :class="{ 'is-active': activeIndex === instanceHits.length + idx }"
                    :aria-selected="activeIndex === instanceHits.length + idx"
                    @mouseenter="activeIndex = instanceHits.length + idx" @click="goAccount(a.id)">
              <span class="pal__bar" :style="{ background: acctColor(a.colorIndex) }" />
              <span class="pal__title">{{ a.alias }}</span>
              <span class="pal__sub mono"><MaskedText :value="a.tenancyOcid || `ocid1…${a.tenancyTail}`" kind="ocid" /></span>
              <span class="pal__code mono" :style="{ color: acctColor(a.colorIndex) }">{{ a.code }}</span>
            </button>
          </template>
          <p v-if="!instanceHits.length && !accountHits.length" class="pal__empty">
            {{ t.ui.paletteEmpty }}
          </p>
        </div>
      </div>
    </div>
  </Transition>
</template>

<style scoped>
.scrim {
  position: fixed; inset: 0; z-index: 52; display: flex; align-items: flex-start; justify-content: center;
  padding: 13vh 16px 16px; background: var(--scrim); backdrop-filter: blur(3px);
}
.pal {
  width: 620px; max-width: 100%; border-radius: var(--radius-xl); border: 1px solid var(--glass-border);
  background: var(--bg-elevated); box-shadow: var(--shadow-4); overflow: hidden;
  animation: rise 200ms var(--ease-decelerate);
}
.pal__head { display: flex; align-items: center; gap: 10px; padding: 0 16px; height: 52px; border-bottom: 1px solid var(--border-subtle); }
.pal__input { flex: 1 1 auto; min-width: 0; height: 32px; border: 0; background: transparent; color: var(--text-primary); font-size: 14px; outline: none; }
.pal__kbd { font-size: 11px; color: var(--text-tertiary); padding: 1px 5px; border: 1px solid var(--border-default); border-radius: var(--radius-sm); }
.pal__close {
  display: none; width: 32px; height: 32px; flex: 0 0 auto; align-items: center; justify-content: center;
  border: 0; border-radius: var(--radius-md); background: transparent; color: var(--text-secondary);
  font-size: 14px; cursor: pointer;
}
.pal__body { max-height: 52vh; overflow-y: auto; padding: 8px; }
.pal__group { margin: 8px 10px 4px; font-size: 11px; color: var(--text-tertiary); font-weight: 500; }
.pal__row {
  display: flex; align-items: center; gap: 12px; width: 100%; min-height: 40px; padding: 6px 10px;
  border: 0; border-radius: var(--radius-sm); background: transparent; color: var(--text-primary); cursor: pointer; text-align: left;
}
.pal__row:hover, .pal__row.is-active { background: var(--bg-hover); }
.pal__bar { width: 3px; height: 22px; border-radius: var(--radius-full); flex: 0 0 auto; }
.pal__title { font-size: 13px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.pal__sub { font-size: 11px; color: var(--text-tertiary); flex: 1 1 auto; min-width: 0; text-align: left; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.pal__code { font-size: 11px; font-weight: 600; flex: 0 0 auto; }
.pal__empty { padding: 24px 10px; text-align: center; font-size: 12px; color: var(--text-tertiary); }

@media (max-width: 767px) {
  .scrim { padding: 16px 12px; }
  .pal { border-radius: var(--radius-lg); }
  .pal__head { padding: 0 10px 0 14px; }
  .pal__input { font-size: 16px; }
  .pal__kbd { display: none; }
  .pal__close { display: inline-flex; }
  .pal__body { max-height: 68dvh; }
  .pal__row { min-height: 44px; gap: 10px; }
}
</style>
