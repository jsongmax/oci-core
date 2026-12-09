<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import { t } from '@/i18n'
import { relativeTime } from '@/lib/adapt'
import { insights, type AuditEntryDTO } from '@/api'
import SectionCard from '@/components/SectionCard.vue'
import CheckList from '@/components/CheckList.vue'
import type { InstanceDetailWorkspace } from './useInstanceDetail'

const props = defineProps<{ ctx: InstanceDetailWorkspace }>()

const auditRows = ref<AuditEntryDTO[]>([])

async function loadAudit() {
  const inst = props.ctx.inst.value
  if (!inst) return
  try {
    const { entries } = await insights.audit({ accountId: inst.accountId, limit: 200 })
    auditRows.value = entries.filter(e => e.target === inst.name)
  } catch {
    auditRows.value = []
  }
}

onMounted(() => { void loadAudit() })
watch(() => props.ctx.getId(), () => { void loadAudit() })
</script>

<template>
  <SectionCard :title="t.instDrawer.instanceAudit" :note="t.instDrawer.nRecords(auditRows.length)">
    <div v-for="r in auditRows" :key="r.id" class="rule">
      <span class="rule__bar"
            :style="{ background: r.result === 'ok' ? 'var(--success)' : 'var(--danger)' }" />
      <span class="t-xs">{{ r.action }}{{ r.detail ? ` · ${r.detail}` : '' }}</span>
      <span class="rule__desc mono t-2xs dim-3">{{ relativeTime(r.createdAt) }}</span>
    </div>
    <CheckList v-if="auditRows.length === 0"
               :items="[{ tone: 'info', text: t.instDrawer.noRecords }]" />
  </SectionCard>
</template>

<style scoped>
.rule { display: flex; align-items: center; gap: 12px; padding: 10px 16px; border-bottom: 1px solid var(--border-subtle); }
.rule__bar { width: 3px; height: 22px; flex: 0 0 auto; border-radius: var(--radius-full); }
.rule__desc { margin-left: auto; text-align: right; white-space: nowrap; }
@media (max-width: 767px) {
  .rule { flex-wrap: wrap; padding: 10px 14px; gap: 8px 10px; }
  .rule__desc { white-space: normal; text-align: left; }
}
</style>
