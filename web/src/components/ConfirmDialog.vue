<script setup lang="ts">
/** §6.5 危险操作三级门槛：L2 确认（取消为主按钮），L3 输名确认 */
import { t } from '@/i18n'
import { computed, nextTick, ref, watch } from 'vue'
import { useStore } from '@/store'
import { useOverlayStack } from '@/composables/useOverlayStack'

const { state } = useStore()
const typed = ref('')
const dlgRef = ref<HTMLElement | null>(null)
const cancelBtn = ref<HTMLButtonElement | null>(null)
const nounInput = ref<HTMLInputElement | null>(null)

const req = computed(() => state.confirm)
const isL3 = computed(() => req.value?.level === 3)
const canConfirm = computed(() => {
  if (!req.value) return false
  if (req.value.level === 2) return true
  return typed.value.trim() === req.value.noun
})

function close() { state.confirm = null }
function commit() {
  if (!req.value || !canConfirm.value) return
  const fn = req.value.onConfirm
  close()
  fn()
}

watch(req, async (r) => {
  typed.value = ''
  if (r) {
    await nextTick()
    ;(r.level === 3 ? nounInput.value : cancelBtn.value)?.focus()
  }
}, { immediate: true })

useOverlayStack({
  active: () => !!req.value,
  getContainer: () => dlgRef.value,
  onEscape: close,
  trapFocus: true
})
</script>

<template>
  <Transition name="scrim">
    <div v-if="req" class="scrim" role="dialog" aria-modal="true" @click.self="close">
      <div ref="dlgRef" class="dlg" :class="{ 'dlg--l3': isL3 }">
        <h2 class="dlg__title">{{ req.title }}</h2>
        <p class="dlg__body">{{ req.body }}</p>

        <template v-if="req.level === 3">
          <div class="dlg__losses">
            <p class="dlg__losses-head">{{ t.ui.losses }}</p>
            <ul>
              <li v-for="l in req.losses" :key="l"><span>·</span><span class="mono">{{ l }}</span></li>
            </ul>
          </div>
          <label class="dlg__label" for="confirm-noun">
            {{ t.ui.typeToConfirmBefore }}{{ req.nounLabel }} <span class="mono dlg__noun">{{ req.noun }}</span> {{ t.ui.typeToConfirmAfter }}
          </label>
          <input id="confirm-noun" ref="nounInput" v-model="typed" class="input mono dlg__input"
                 :class="{ 'is-match': canConfirm }" :placeholder="req.noun" autocomplete="off"
                 @keydown.enter.prevent="commit" />
        </template>

        <footer class="dlg__foot">
          <!-- L2：取消是主按钮；L3 确认按钮不得是默认焦点（§10.2） -->
          <button ref="cancelBtn" class="btn" :class="{ 'btn--primary': req.level === 2 }" @click="close">{{ t.common.cancel }}</button>
          <button class="btn" :class="isL3 ? 'btn--danger-solid' : 'btn--warning'"
                  :disabled="!canConfirm" @click="commit">{{ req.okLabel }}</button>
        </footer>
      </div>
    </div>
  </Transition>
</template>

<style scoped>
.scrim {
  position: fixed; inset: 0; z-index: 50; display: flex; align-items: center; justify-content: center;
  padding: 16px;
  background: var(--scrim); backdrop-filter: blur(3px);
}
.dlg {
  width: 480px; max-width: 100%; max-height: 90dvh; overflow-y: auto;
  padding: 24px; border-radius: var(--radius-xl);
  border: 1px solid var(--border-default); background: var(--bg-elevated);
  box-shadow: var(--shadow-4); animation: pop var(--dur-normal) var(--ease-spring);
}
.dlg--l3 { border-color: var(--danger); box-shadow: var(--shadow-4), var(--glow-danger); }
.dlg__title { margin: 0; font-size: 20px; line-height: 28px; font-weight: 600; word-break: break-word; }
.dlg--l3 .dlg__title { color: var(--danger); }
.dlg__body { margin: 10px 0 0; font-size: 13px; color: var(--text-secondary); word-break: break-word; }
.dlg__losses {
  margin-top: 14px; padding: 14px; border-radius: var(--radius-md);
  background: var(--bg-inset); border: 1px solid var(--border-subtle);
}
.dlg__losses-head { margin: 0 0 8px; font-size: 12px; color: var(--text-secondary); }
.dlg__losses ul { margin: 0; padding: 0; list-style: none; display: flex; flex-direction: column; gap: 5px; }
.dlg__losses li { display: flex; gap: 8px; font-size: 12px; word-break: break-all; }
.dlg__losses li > span:first-child { color: var(--danger); }
.dlg__label { display: block; margin-top: 14px; font-size: 12px; color: var(--text-secondary); word-break: break-word; }
.dlg__noun { color: var(--text-primary); }
.dlg__input { width: 100%; margin-top: 6px; height: 38px; }
.dlg__input.is-match { border-color: var(--success); }
.dlg__foot { margin-top: 20px; display: flex; justify-content: flex-end; gap: 10px; flex-wrap: wrap; }

@media (max-width: 480px) {
  .dlg { padding: 20px 18px; border-radius: var(--radius-lg); }
  .dlg__title { font-size: 18px; line-height: 24px; }
  .dlg__foot { flex-direction: column-reverse; }
  .dlg__foot .btn { width: 100%; }
}
</style>
