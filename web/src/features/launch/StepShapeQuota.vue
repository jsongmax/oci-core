<script setup lang="ts">
import { t } from '@/i18n'
import { shortAd } from '@/lib/adapt'
import SectionCard from '@/components/SectionCard.vue'
import SelectMenu from '@/components/SelectMenu.vue'
import CheckList from '@/components/CheckList.vue'
import QuotaMeter from '@/components/QuotaMeter.vue'
import type { LaunchDraft } from './useLaunchDraft'

defineProps<{ d: LaunchDraft }>()
</script>

<template>
  <div class="step-stack">
    <SectionCard :title="t.createInst.presets"
                 :note="d.form.ad ? t.createInst.presetsNote(shortAd(d.form.ad)) : ''">
      <button v-for="p in d.presets.value" :key="p.key" class="opt"
              :class="{ 'is-picked': d.form.shape === p.shape && d.form.ocpu === p.ocpus && d.form.memGb === p.memoryInGbs }"
              :disabled="d.presetUnavailable(p)"
              :title="d.presetUnavailable(p) ? t.createInst.notOffered(p.shape, d.form.ad) : ''"
              @click="d.pickPreset(p)">
        <span class="opt__radio" />
        <span class="opt__text">
          <span class="opt__title">{{ p.label }}</span>
          <span class="opt__sub">{{ p.description }}</span>
        </span>
        <span v-if="d.presetUnavailable(p)" class="opt__tag" style="color: var(--warning)">
          {{ t.createInst.adNotOffered }}
        </span>
        <span v-else-if="p.freeTier" class="opt__tag" style="color: var(--accent)">{{ t.createInst.free }}</span>
      </button>

      <p v-if="d.shapeUnavailable.value" class="shape-warn t-xs">
        <b>{{ d.form.shape }}</b> {{ t.createInst.shapeNotOfferedA }} <span class="mono">{{ d.form.ad }}</span>{{ t.createInst.shapeNotOfferedB }}
        {{ t.createInst.shapeNotOfferedBody }}
      </p>
    </SectionCard>

    <SectionCard :title="t.createInst.allShapes" :note="t.createInst.allShapesNote">
      <div class="pad">
        <SelectMenu :model-value="d.form.shape" :groups="d.shapeGroups.value"
                    :placeholder="d.shapes.value.length ? t.createInst.pickShape : t.createInst.loadingShapes"
                    :disabled="!d.shapes.value.length" :min-width="320" :aria-label="t.createInst.pickShape"
                    @update:model-value="d.pickShape($event)" />
        <CheckList v-if="!d.isFreeShape.value" :items="[{ tone: 'warn', text: t.createInst.paidShape(d.form.shape) }]" />
      </div>
    </SectionCard>

    <SectionCard v-if="d.isFlexible.value" :title="t.createInst.compute"
                 :note="t.createInst.computeNote(d.maxPerOcpu.value)">
      <div class="pad">
        <label class="slider">
          <span class="slider__head"><span>OCPU</span><span class="mono">{{ d.form.ocpu }}</span></span>
          <input type="range" :min="d.minOcpu.value" :max="d.maxOcpu.value" step="1" :value="d.form.ocpu"
                 @input="d.onOcpu(Number(($event.target as HTMLInputElement).value))" />
        </label>
        <label class="slider">
          <span class="slider__head"><span>{{ t.createInst.memory }}</span><span class="mono">{{ d.form.memGb }} GB</span></span>
          <input type="range" :min="d.minMem.value" :max="d.maxMem.value" step="1" v-model.number="d.form.memGb" />
        </label>
        <label class="slider">
          <span class="slider__head"><span>{{ t.createInst.bootVolume }}</span><span class="mono">{{ d.form.bootGb }} GB</span></span>
          <input type="range" min="50" :max="d.maxBootGb.value" step="10" v-model.number="d.form.bootGb" />
          <span class="hint">
            {{ d.quota.blockLimit
              ? t.createInst.blockLeft(Math.max(0, d.quota.blockLimit - d.quota.blockUsed))
              : t.createInst.blockUnknown }}
          </span>
        </label>

        <div v-if="d.canBurst.value" class="burst">
          <span class="burst__label">{{ t.createInst.cpuBaseline }}</span>
          <SelectMenu v-model="d.form.baseline" :groups="d.burstOptions.value" :min-width="240"
                      :aria-label="t.createInst.cpuBaseline" />
          <span class="hint">{{ t.createInst.burstHint }}</span>
        </div>

        <div v-if="d.isArm.value && d.quota.ocpuLimit" class="quota-box">
          <QuotaMeter label="ARM OCPU" :used="d.quota.ocpuUsed + d.form.ocpu" :limit="d.quota.ocpuLimit" />
          <QuotaMeter :label="t.createInst.memory" :used="d.quota.memUsed + d.form.memGb" :limit="d.quota.memLimit" unit=" GB" />
        </div>
        <p v-else-if="d.isArm.value" class="hint">{{ t.createInst.armQuotaUnknown }}</p>
        <p v-else class="hint">{{ t.createInst.noPrecheck }}</p>

        <p v-if="d.overQuota.value" class="over">
          {{ t.createInst.overQuota(d.remainingOcpu.value, d.remainingMem.value) }}
        </p>
      </div>
    </SectionCard>

    <SectionCard v-else :title="t.createInst.compute" :note="t.createInst.fixedShape">
      <div class="pad">
        <p class="hint mono">{{ d.form.shape }} · {{ d.form.ocpu }} OCPU · {{ d.form.memGb }} GB</p>
      </div>
    </SectionCard>
  </div>
</template>

<style scoped src="./launch.css"></style>
<style scoped>
.shape-warn {
  margin: 0; padding: 12px 16px; line-height: 1.8;
  color: var(--warning); border-top: 1px solid var(--border-subtle);
}
.slider { display: flex; flex-direction: column; gap: 8px; }
.slider__head { display: flex; justify-content: space-between; font-size: 12px; color: var(--text-secondary); }
.slider__head .mono { color: var(--text-primary); }
input[type='range'] { width: 100%; accent-color: var(--accent); }
.quota-box { display: flex; flex-direction: column; gap: 8px; padding: 14px; border-radius: var(--radius-md); background: var(--bg-inset); }
.over { margin: 0; font-size: 12px; color: var(--danger); }
.burst { display: flex; flex-direction: column; gap: 6px; }
.burst__label { font-size: 12px; color: var(--text-secondary); }
</style>
