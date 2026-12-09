<script setup lang="ts">
/** §4.4.4 创建实例向导（520）：账号 → 区域·AD → 规格 → 镜像 → 网络 → 初始化 */
import { t } from '@/i18n'
import AppDrawer from '@/components/AppDrawer.vue'
import DrawerBody from '@/components/DrawerBody.vue'
import { useLaunchDraft } from '@/features/launch/useLaunchDraft'
import StepAccountRegion from '@/features/launch/StepAccountRegion.vue'
import StepShapeQuota from '@/features/launch/StepShapeQuota.vue'
import StepImageNetwork from '@/features/launch/StepImageNetwork.vue'
import StepInitConfirm from '@/features/launch/StepInitConfirm.vue'

const d = useLaunchDraft()
const { STEPS, step, submitting, mode, optionError, maxPerOcpu, canNext, closeDrawer, next } = d
</script>

<template>
  <AppDrawer width="narrow" @close="closeDrawer()">
    <header class="head">
      <div class="head__row">
        <h2 class="head__title">{{ t.createInst.title }}</h2>
        <button class="head__close" :aria-label="t.common.close" @click="closeDrawer()">✕</button>
      </div>
      <ol class="steps">
        <li v-for="(s, n) in STEPS" :key="s" :class="{ 'is-done': n <= step, 'is-current': n === step }">
          <span class="steps__bar" /><span class="steps__label">{{ s }}</span>
        </li>
      </ol>
    </header>

    <DrawerBody>
      <p v-if="optionError" class="err">{{ optionError }}</p>

      <StepAccountRegion v-if="step === 0 || step === 1" :d="d" />
      <StepShapeQuota v-else-if="step === 2" :d="d" />
      <StepImageNetwork v-else-if="step === 3 || step === 4" :d="d" />
      <StepInitConfirm v-else :d="d" />
    </DrawerBody>

    <footer class="foot">
      <button class="btn" :disabled="step === 0 || submitting" @click="step--">{{ t.common.prev }}</button>
      <span class="t-2xs dim-3">
        {{ step === 2 ? t.createInst.sliderHint(maxPerOcpu)
          : step === 5 ? (mode === 'hunt'
            ? t.createInst.huntFirst
            : t.createInst.nowFirst)
          : '' }}
      </span>
      <button class="btn btn--primary" :disabled="!canNext || submitting" @click="next()">
        {{ submitting ? t.common.submitting
          : step === STEPS.length - 1 ? (mode === 'hunt' ? t.createInst.huntTitle : t.createInst.title)
          : t.common.next }}
      </button>
    </footer>
  </AppDrawer>
</template>

<style scoped>
.head { flex: 0 0 auto; padding: 18px 20px 14px; border-bottom: 1px solid var(--border-subtle); }
.head__row { display: flex; align-items: center; gap: 10px; }
.head__title { margin: 0; flex: 1 1 auto; font-size: 20px; line-height: 28px; font-weight: 600; }
.head__close { border: 0; background: none; color: var(--text-secondary); cursor: pointer; font-size: 14px; }
.steps { margin: 14px 0 0; padding: 0; list-style: none; display: flex; gap: 6px; }
.steps li { flex: 1 1 auto; display: flex; flex-direction: column; gap: 6px; }
.steps__bar { height: 3px; border-radius: var(--radius-full); background: var(--border-default); transition: background var(--dur-normal); }
.steps li.is-done .steps__bar { background: var(--accent); }
.steps__label { font-size: 11px; color: var(--text-tertiary); white-space: nowrap; }
.steps li.is-current .steps__label { color: var(--text-primary); }

.err {
  margin: 12px 16px 0; padding: 10px 12px; border-radius: var(--radius-md);
  border: 1px solid var(--danger); background: var(--danger-soft);
  color: var(--danger); font-size: 12px; line-height: 18px;
}

.foot {
  flex: 0 0 auto; padding: 14px 20px; border-top: 1px solid var(--border-subtle);
  background: var(--bg-surface); display: flex; align-items: center; gap: 10px;
}
.foot > span { flex: 1 1 auto; }

@media (max-width: 767px) {
  .head { padding: 14px 14px 12px 16px; }
  .head__title { font-size: 17px; line-height: 24px; }
  .head__close {
    width: 34px; height: 34px; display: inline-flex; align-items: center; justify-content: center;
    border-radius: var(--radius-md); font-size: 15px;
  }
  .steps { overflow-x: auto; -webkit-overflow-scrolling: touch; scrollbar-width: none; padding-bottom: 2px; }
  .steps::-webkit-scrollbar { display: none; }
  .steps li { flex: 1 0 auto; min-width: 54px; }
  .foot {
    padding: 12px 14px calc(12px + env(safe-area-inset-bottom, 0px));
    flex-wrap: wrap; justify-content: flex-end;
  }
}
</style>
