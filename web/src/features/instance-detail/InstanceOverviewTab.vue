<script setup lang="ts">
import { t } from '@/i18n'
import SectionCard from '@/components/SectionCard.vue'
import KeyValueList from '@/components/KeyValueList.vue'
import CodeBlock from '@/components/CodeBlock.vue'
import type { InstanceDetailWorkspace } from './useInstanceDetail'

defineProps<{ ctx: InstanceDetailWorkspace }>()
</script>

<template>
  <div v-if="ctx.inst.value && ctx.account.value" class="tab-stack">
    <SectionCard :title="t.instDrawer.basicInfo">
      <KeyValueList :items="[
        { k: 'OCID', v: ctx.inst.value.id, mono: true, copyable: true, secret: 'ocid' },
        { k: t.instDrawer.kState, v: t.enums.lifecycle[ctx.inst.value.state] ?? ctx.inst.value.state, mono: true },
        { k: t.instDrawer.kRegionAd, v: `${ctx.inst.value.region} · ${ctx.inst.value.ad}`, mono: true },
        { k: t.instDrawer.kUptime, v: ctx.uptimeDetail.value, mono: true },
        { k: t.instDrawer.kAccount, v: `${ctx.account.value.alias} · ${ctx.account.value.code}`, tone: ctx.color.value }
      ]" />
    </SectionCard>

    <SectionCard :title="t.instDrawer.computeConfig">
      <KeyValueList :items="[
        { k: 'Shape', v: ctx.inst.value.shape, mono: true },
        { k: 'OCPU', v: String(ctx.inst.value.ocpu), mono: true },
        { k: t.instDrawer.kMemory, v: `${ctx.inst.value.memGb} GB`, mono: true },
        { k: t.instDrawer.kBoot, v: `${ctx.inst.value.bootGb} GB · VPU ${ctx.inst.value.vpu}`, mono: true }
      ]" />
    </SectionCard>

    <SectionCard v-if="ctx.sshKeys.value" :title="t.instDrawer.sshKeys" :note="t.instDrawer.injected">
      <CodeBlock :code="ctx.sshKeys.value" />
    </SectionCard>

    <SectionCard v-if="ctx.cloudInit.value" :title="t.instDrawer.cloudInitMeta" :note="t.instDrawer.injectedReadonly">
      <CodeBlock :code="ctx.cloudInit.value" />
    </SectionCard>
  </div>
</template>

<style scoped>
.tab-stack { display: flex; flex-direction: column; gap: 12px; }
</style>
