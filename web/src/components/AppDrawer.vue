<script setup lang="ts">
/** §5.5 抽屉宽度：窄 520 / 宽 720；1024–1279 收至 480（§9） */
import { ref } from 'vue'
import { useOverlayStack } from '@/composables/useOverlayStack'

const props = withDefaults(defineProps<{ width?: 'narrow' | 'wide' }>(), { width: 'wide' })
const emit = defineEmits<{ close: [] }>()
const root = ref<HTMLElement | null>(null)

/** 焦点陷阱 + Esc 关闭（§10.2）：经全局浮层栈协调，避免被上层确认框误触发 */
useOverlayStack({
  active: () => true,
  getContainer: () => root.value,
  onEscape: () => emit('close'),
  trapFocus: true
})
</script>

<template>
  <Transition name="scrim" appear>
    <div class="drawer__scrim" @click="emit('close')" />
  </Transition>
  <Transition name="drawer" appear>
    <aside ref="root" class="drawer" :class="`drawer--${props.width}`" role="dialog" aria-modal="true">
      <slot />
    </aside>
  </Transition>
</template>

<style scoped>
.drawer__scrim { position: fixed; inset: 0; z-index: 46; background: var(--scrim); }
.drawer {
  position: fixed; z-index: 47; top: 0; right: 0; bottom: 0; width: var(--drawer-wide);
  display: flex; flex-direction: column;
  background: var(--bg-elevated); border-left: 1px solid var(--glass-border); box-shadow: var(--shadow-4);
}
.drawer--narrow { width: var(--drawer-narrow); }
@media (max-width: 1279px) {
  .drawer, .drawer--narrow { width: 480px; }
}
@media (max-width: 767px) {
  .drawer, .drawer--narrow { width: 100%; }
}
</style>
