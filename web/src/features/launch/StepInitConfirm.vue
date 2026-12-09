<script setup lang="ts">
import { t } from '@/i18n'
import { acctColor } from '@/lib/format'
import { baselineText, shortAd } from '@/lib/adapt'
import SectionCard from '@/components/SectionCard.vue'
import SwitchRow from '@/components/SwitchRow.vue'
import CheckList from '@/components/CheckList.vue'
import KeyValueList from '@/components/KeyValueList.vue'
import type { LaunchDraft } from './useLaunchDraft'

defineProps<{ d: LaunchDraft }>()
</script>

<template>
  <div class="step-stack">
    <SectionCard :title="t.createInst.init">
      <div class="pad">
        <div class="field">
          <label for="iname">{{ t.createInst.name }}</label>
          <input id="iname" v-model="d.form.name" class="input mono" />
        </div>
        <div class="field">
          <label for="sshkey">{{ t.createInst.sshKey }}</label>
          <textarea id="sshkey" v-model="d.form.sshKey" class="textarea" style="height: 68px"
                    spellcheck="false" placeholder="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5…" />
          <p class="hint">{{ t.createInst.sshHint }}</p>
        </div>
        <div class="field">
          <label for="ci">{{ t.createInst.cloudInit }}</label>
          <textarea id="ci" v-model="d.form.cloudInit" class="textarea" style="height: 140px"
                    spellcheck="false" placeholder="#cloud-config" />
        </div>
      </div>
    </SectionCard>

    <SectionCard :title="t.createInst.mode">
      <div class="pad">
        <div class="modes">
          <button class="mode" :class="{ 'is-on': d.mode.value === 'now' }" @click="d.mode.value = 'now'">
            <span class="mode__t">{{ t.createInst.now }}</span>
            <span class="mode__s">{{ t.createInst.nowSub }}</span>
          </button>
          <button class="mode" :class="{ 'is-on': d.mode.value === 'hunt' }" @click="d.mode.value = 'hunt'">
            <span class="mode__t">{{ t.createInst.hunt }}</span>
            <span class="mode__s">{{ t.createInst.huntSub }}</span>
          </button>
        </div>
      </div>
    </SectionCard>

    <SectionCard v-if="d.mode.value === 'hunt'" :title="t.createInst.huntParams" :note="t.createInst.huntParamsNote">
      <div class="pad">
        <div class="field">
          <label for="hi">{{ t.createInst.interval }}</label>
          <input id="hi" v-model.number="d.huntForm.intervalSeconds" class="input mono"
                 type="number" :min="d.minInterval.value" max="3600" step="10" />
          <p class="hint" :style="{ color: d.intervalTooFast.value ? 'var(--warning)' : undefined }">
            {{ d.intervalHint.value }}
          </p>
        </div>

        <CheckList v-if="d.intervalTooFast.value" :items="[
          { tone: 'warn', text: t.createInst.intervalWarn(d.huntForm.intervalSeconds) },
          { tone: 'info', text: t.createInst.intervalWindow }
        ]" />

        <SwitchRow :model-value="d.huntForm.precheckCapacity"
                   :title="t.createInst.precheck"
                   :sub="t.createInst.precheckSub"
                   @update:model-value="v => d.huntForm.precheckCapacity = v" />

        <CheckList v-if="!d.huntForm.precheckCapacity" :items="[
          { tone: 'warn', text: t.createInst.precheckOff }
        ]" />

        <div class="field">
          <label>{{ t.createInst.duration }}</label>
          <div class="chips">
            <button v-for="dur in d.DURATION_PRESETS.value" :key="dur.hours" class="chip"
                    :class="{ 'is-on': !d.customDuration.value && d.huntForm.expiresInHours === dur.hours }"
                    @click="d.pickDuration(dur.hours)">{{ dur.label }}</button>
            <button class="chip" :class="{ 'is-on': d.customDuration.value }"
                    @click="d.customDuration.value = true">{{ t.createInst.custom }}</button>
          </div>
          <input v-if="d.customDuration.value" v-model.number="d.huntForm.expiresInHours"
                 class="input mono chips__custom" type="number" min="1" max="8760" step="24"
                 :aria-label="t.createInst.customLabel" />
          <p class="hint">
            {{ d.customDuration.value ? t.createInst.customEcho(d.huntForm.expiresInHours, d.durationText(d.huntForm.expiresInHours)) : '' }}
            {{ t.createInst.durationHint }}
          </p>
        </div>

        <div class="field">
          <label for="hm">{{ t.createInst.maxAttempts }}</label>
          <input id="hm" v-model.number="d.huntForm.maxAttempts" class="input mono"
                 type="number" min="0" max="100000" step="100" />
        </div>
      </div>
    </SectionCard>

    <SectionCard :title="t.createInst.confirm">
      <KeyValueList :items="[
        { k: t.createInst.kAccount, v: `${d.account.value.alias} · ${d.account.value.code}`, tone: acctColor(d.account.value.colorIndex) },
        { k: t.createInst.kRegion, v: `${d.region.value} · ${shortAd(d.form.ad)}`, mono: true },
        { k: t.createInst.kShape, v: d.form.shape, mono: true },
        { k: t.createInst.kCompute, v: `${d.form.ocpu} OCPU · ${d.form.memGb} GB`
          + (d.canBurst.value && d.form.baseline ? ` · ${baselineText(d.form.baseline)}` : ''), mono: true },
        { k: t.createInst.kImage, v: d.selectedImage.value ? d.imageLabel(d.selectedImage.value) : '—' },
        { k: t.createInst.kBoot, v: `${d.form.bootGb} GB`, mono: true },
        { k: t.createInst.kNetwork, v: `${d.form.autoVcn ? t.createInst.netAuto : t.createInst.netExisting}${d.form.publicIp ? t.createInst.netV4 : ''}${d.form.ipv6 ? ' · IPv6' : ''}` },
        { k: t.createInst.kName, v: d.form.name, mono: true },
        { k: t.createInst.kMode, v: d.mode.value === 'hunt'
          ? t.createInst.modeHunt(d.huntForm.intervalSeconds, d.durationText(d.huntForm.expiresInHours))
            + (d.huntForm.precheckCapacity ? t.createInst.modePrecheck : t.createInst.modeNoPrecheck)
          : t.createInst.now }
      ]" />
      <p v-if="d.isFreeShape.value" class="free">{{ t.createInst.freeCost }}</p>
      <p v-else class="free is-paid">{{ t.createInst.paidCost(d.form.shape) }}</p>
    </SectionCard>
  </div>
</template>

<style scoped src="./launch.css"></style>
<style scoped>
.free {
  margin: 14px 16px; padding: 12px 14px; border-radius: var(--radius-md);
  background: var(--success-soft); color: var(--success); font-size: 13px; font-weight: 600;
}
.free.is-paid { background: var(--warning-soft); color: var(--warning); }
.modes { display: flex; gap: 10px; flex-wrap: wrap; }
.mode {
  flex: 1 1 200px; min-width: 0; display: flex; flex-direction: column; gap: 4px;
  align-items: flex-start; text-align: left; padding: 11px 13px;
  border: 1px solid var(--border-default); border-radius: var(--radius-md);
  background: var(--bg-inset); cursor: pointer;
  transition: border-color var(--dur-fast), background var(--dur-fast);
}
.mode:hover { border-color: var(--border-strong); }
.mode.is-on { border-color: var(--accent); background: var(--bg-elevated); }
.mode__t { font-size: 13px; font-weight: 600; }
.mode__s { font-size: 11px; color: var(--text-tertiary); line-height: 1.6; }
.chips { display: flex; flex-wrap: wrap; gap: 6px; }
.chips .chip { padding: 5px 11px; background: var(--bg-inset); }
.chips__custom { margin-top: 8px; }
</style>
