<script setup lang="ts">
/**
 * 危险操作复核：设置里打开「危险操作需重新验证 TOTP」后，后端对 L2 / L3
 * 接口要求一次验证码。HTTP 层收到要求时经 store 打开这里，输完自动重发原请求。
 */
import { t } from '@/i18n'
import { computed, nextTick, ref, watch } from 'vue'
import { useStore } from '@/store'
import { useOverlayStack } from '@/composables/useOverlayStack'

const { state } = useStore()
const code = ref('')
const input = ref<HTMLInputElement | null>(null)
const dlgRef = ref<HTMLElement | null>(null)

const req = computed(() => state.dangerPrompt)
const valid = computed(() => /^\d{6}$/.test(code.value))

watch(req, async (r) => {
  code.value = ''
  if (r) {
    await nextTick()
    input.value?.focus()
  }
}, { immediate: true })

function cancel() { req.value?.resolve(null) }
function onPaste(e: ClipboardEvent) {
  code.value = (e.clipboardData?.getData('text') ?? '').replace(/\D/g, '').slice(0, 6)
}
function submit() {
  if (!req.value || !valid.value) return
  req.value.resolve(code.value)
}

useOverlayStack({
  active: () => !!req.value,
  getContainer: () => dlgRef.value,
  onEscape: cancel,
  trapFocus: true
})
</script>

<template>
  <Transition name="scrim">
    <div v-if="req" class="scrim" role="dialog" aria-modal="true" aria-labelledby="danger-totp-title"
         @click.self="cancel">
      <form ref="dlgRef" class="dlg" @submit.prevent="submit">
        <h2 id="danger-totp-title" class="dlg__title">{{ t.ui.totpTitle }}</h2>
        <p class="dlg__body">{{ t.ui.totpBody(req.message) }}</p>
        <label class="dlg__label" for="danger-totp-code">{{ t.ui.totpCode }}</label>
        <input id="danger-totp-code" ref="input" v-model="code" name="totp" type="text" class="input mono dlg__input"
               maxlength="6" inputmode="numeric" pattern="[0-9]*" autocomplete="one-time-code"
               spellcheck="false" autocapitalize="off" :placeholder="t.ui.totpPlaceholder"
               @paste.prevent="onPaste" />
        <footer class="dlg__foot">
          <button type="button" class="btn" @click="cancel">{{ t.common.cancel }}</button>
          <button type="submit" class="btn btn--primary" :disabled="!valid">{{ t.ui.confirm }}</button>
        </footer>
      </form>
    </div>
  </Transition>
</template>

<style scoped>
.scrim {
  position: fixed; inset: 0; z-index: 60; display: flex; align-items: center; justify-content: center;
  padding: 16px;
  background: var(--scrim); backdrop-filter: blur(3px);
}
.dlg {
  width: 400px; max-width: 100%; max-height: 90dvh; overflow-y: auto;
  padding: 24px; border-radius: var(--radius-xl);
  border: 1px solid var(--border-default); background: var(--bg-elevated);
  box-shadow: var(--shadow-4); animation: pop var(--dur-normal) var(--ease-spring);
}
.dlg__title { margin: 0; font-size: 20px; line-height: 28px; font-weight: 600; }
.dlg__body { margin: 10px 0 0; font-size: 13px; color: var(--text-secondary); }
.dlg__label { display: block; margin-top: 14px; font-size: 12px; color: var(--text-secondary); }
.dlg__input { width: 100%; margin-top: 6px; height: 38px; letter-spacing: 0.2em; }
.dlg__foot { margin-top: 20px; display: flex; justify-content: flex-end; gap: 10px; }

@media (max-width: 480px) {
  .dlg { padding: 20px 18px; border-radius: var(--radius-lg); }
  .dlg__foot { flex-direction: column-reverse; }
  .dlg__foot .btn { width: 100%; }
}
</style>
