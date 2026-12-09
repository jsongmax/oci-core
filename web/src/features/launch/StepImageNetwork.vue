<script setup lang="ts">
import { t } from '@/i18n'
import { shortAd } from '@/lib/adapt'
import SectionCard from '@/components/SectionCard.vue'
import SwitchRow from '@/components/SwitchRow.vue'
import EmptyState from '@/components/EmptyState.vue'
import SkeletonRows from '@/components/SkeletonRows.vue'
import type { LaunchDraft } from './useLaunchDraft'

defineProps<{ d: LaunchDraft }>()
</script>

<template>
  <SectionCard v-if="d.step.value === 3" :title="t.createInst.image" :note="t.createInst.imageNote(d.form.shape)">
    <SkeletonRows v-if="d.loadingImages.value" :rows="4" />
    <EmptyState v-else-if="d.images.value.length === 0" :title="t.createInst.noImages"
                :sub="t.createInst.noImagesBody" />
    <template v-else>
      <div class="imgbar">
        <div class="imgbar__chips">
          <button class="chip" :class="{ 'is-on': d.osFilter.value === '' }" @click="d.osFilter.value = ''">
            {{ t.common.all }} <span class="chip__n">{{ d.images.value.length }}</span>
          </button>
          <button v-for="f in d.osFamilies.value" :key="f.os" class="chip"
                  :class="{ 'is-on': d.osFilter.value === f.os }"
                  @click="d.osFilter.value = d.osFilter.value === f.os ? '' : f.os">
            {{ f.os }} <span class="chip__n">{{ f.n }}</span>
          </button>
        </div>
        <label class="imgbar__latest">
          <input type="checkbox" v-model="d.latestOnly.value" />
          {{ t.createInst.latestOnly }}
          <span v-if="d.latestOnly.value && d.hiddenBuilds.value > 0" class="dim-3">
            {{ t.createInst.folded(d.hiddenBuilds.value) }}
          </span>
        </label>
      </div>
      <EmptyState v-if="d.visibleImages.value.length === 0" :title="t.createInst.noFamilyImages"
                  :sub="t.createInst.noFamilyImagesBody" />
      <button v-for="im in d.visibleImages.value" :key="im.id" class="opt"
              :class="{ 'is-picked': d.form.imageId === im.id }" @click="d.form.imageId = im.id">
        <span class="opt__radio" />
        <span class="opt__text">
          <span class="opt__title">{{ d.imageLabel(im) }}</span>
          <span class="opt__sub">{{ im.operatingSystem }} {{ im.operatingSystemVersion }}</span>
        </span>
      </button>
    </template>
  </SectionCard>

  <div v-else class="step-stack">
    <SectionCard :title="t.createInst.subnet" :note="t.createInst.subnetNote">
      <SkeletonRows v-if="d.loadingSubnets.value" :rows="2" />
      <template v-else>
        <button class="opt" :class="{ 'is-picked': d.form.subnetId === '' }" @click="d.pickSubnet('')">
          <span class="opt__radio" />
          <span class="opt__text">
            <span class="opt__title">{{ t.createInst.auto }}</span>
            <span class="opt__sub">{{ t.createInst.autoSub }}</span>
          </span>
        </button>
        <button v-for="sn in d.subnets.value" :key="sn.id" class="opt"
                :class="{ 'is-picked': d.form.subnetId === sn.id }" @click="d.pickSubnet(sn.id)">
          <span class="opt__radio" />
          <span class="opt__text">
            <span class="opt__title">{{ sn.displayName }}</span>
            <span class="opt__sub mono">
              {{ sn.cidrBlock }} ·
              {{ sn.availabilityDomain ? shortAd(sn.availabilityDomain) : t.createInst.regional }} ·
              {{ sn.prohibitPublicIpOnVnic ? t.createInst.noPublicIp : t.createInst.allowPublicIp }}
            </span>
          </span>
        </button>
        <p v-if="d.subnets.value.length === 0" class="pad t-xs dim-3">
          {{ t.createInst.noSubnets }}
        </p>
      </template>
    </SectionCard>

    <SectionCard :title="t.createInst.address">
      <SwitchRow v-model="d.form.publicIp" :title="t.createInst.assignV4" :sub="t.createInst.assignV4Sub" />
      <SwitchRow v-model="d.form.ipv6" :title="t.createInst.enableV6" :sub="t.createInst.enableV6Sub" />
      <p v-if="d.subnetConflict.value" class="pad t-xs" style="color: var(--warning); line-height: 1.7">
        {{ d.subnetConflict.value }}
      </p>
    </SectionCard>
  </div>
</template>

<style scoped src="./launch.css"></style>
<style scoped>
.imgbar {
  display: flex; flex-direction: column; gap: 10px;
  padding: 12px 16px; border-bottom: 1px solid var(--border-subtle);
}
.imgbar__chips { display: flex; flex-wrap: wrap; gap: 6px; }
.imgbar__latest {
  display: flex; align-items: center; gap: 8px;
  font-size: 11px; color: var(--text-secondary); cursor: pointer;
}
</style>
