<script setup lang="ts">
import { t } from '@/i18n'
import { acctColor } from '@/lib/format'
import { shortAd } from '@/lib/adapt'
import SectionCard from '@/components/SectionCard.vue'
import EmptyState from '@/components/EmptyState.vue'
import SkeletonRows from '@/components/SkeletonRows.vue'
import type { LaunchDraft } from './useLaunchDraft'

defineProps<{ d: LaunchDraft }>()
</script>

<template>
  <SectionCard v-if="d.step.value === 0" :title="t.createInst.pickAccount" :note="t.createInst.pickAccountNote">
    <EmptyState v-if="d.state.accounts.length === 0" :title="t.createInst.noAccounts" />
    <button v-for="a in d.state.accounts" :key="a.id" class="opt"
            :class="{ 'is-picked': d.form.accountId === a.id }"
            :disabled="a.status === 'error' || a.status === 'disabled'"
            @click="d.form.accountId = a.id">
      <span class="opt__radio" />
      <span class="mono opt__code" :style="{ color: acctColor(a.colorIndex) }">{{ a.code }}</span>
      <span class="opt__text">
        <span class="opt__title">{{ a.alias }}</span>
        <span class="opt__sub">
          {{ a.status === 'error' ? t.createInst.credInvalid
            : a.status === 'disabled' ? t.createInst.disabled
            : a.quota.ocpuLimit
              ? t.createInst.remaining(a.quota.ocpuLimit - a.quota.ocpuUsed, a.quota.memLimit - a.quota.memUsed)
              : t.createInst.quotaUnknown }}
        </span>
      </span>
      <span class="mono opt__tag">{{ t.createInst.nRegions(a.regions.length) }}</span>
    </button>
  </SectionCard>

  <div v-else class="step-stack">
    <SectionCard :title="t.createInst.region" :note="t.createInst.regionNote">
      <button v-for="r in d.account.value.regions" :key="r" class="opt" :class="{ 'is-picked': d.region.value === r }"
              @click="d.form.region = r">
        <span class="opt__radio" />
        <span class="opt__text"><span class="opt__title mono">{{ r }}</span></span>
        <span class="mono opt__tag">
          {{ t.createInst.nInstances(d.state.instances.filter(i => i.accountId === d.account.value.id && i.region === r).length) }}
        </span>
      </button>
    </SectionCard>

    <SectionCard :title="t.createInst.ad" :note="t.createInst.adNote">
      <SkeletonRows v-if="d.loadingAds.value" :rows="3" />
      <EmptyState v-else-if="d.ads.value.length === 0" :title="t.createInst.noAds" />
      <button v-for="ad in d.ads.value" :key="ad.id" class="opt" :class="{ 'is-picked': d.form.ad === ad.name }"
              @click="d.form.ad = ad.name">
        <span class="opt__radio" />
        <span class="opt__text">
          <span class="opt__title mono">{{ shortAd(ad.name) }}</span>
          <span class="opt__sub mono">{{ ad.name }}</span>
        </span>
      </button>
    </SectionCard>
  </div>
</template>

<style scoped src="./launch.css"></style>
