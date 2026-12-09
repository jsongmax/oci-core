<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { t } from '@/i18n'
import { useStore } from '@/store'
import { acctColor } from '@/lib/format'
import {
  PROTO_NAME,
  PROTOCOL_GROUPS,
  buildEgress,
  buildIngress,
  cidrError,
  flattenSecurityRules,
  isWideOpenIngress,
  parsePorts,
  type RuleRow
} from '@/lib/securityRules'
import {
  ApiError,
  network,
  type EgressRuleDTO,
  type IngressRuleDTO,
  type RuleDirection,
  type RuleTemplateDTO,
  type SecurityListDTO
} from '@/api'
import SectionCard from '@/components/SectionCard.vue'
import SelectMenu, { type SelectGroup } from '@/components/SelectMenu.vue'
import EmptyState from '@/components/EmptyState.vue'
import SkeletonRows from '@/components/SkeletonRows.vue'
import { listKey, type Located, type NetworkWorkspace } from './useNetworkWorkspace'

const props = defineProps<{ ws: NetworkWorkspace }>()
const { accountById, ask, toast, toastError } = useStore()

const savingRules = ref(false)

const selectedList = computed(() =>
  props.ws.securityLists.value.find(l => listKey(l) === props.ws.selectedListKey.value)
)

const listGroups = computed<SelectGroup[]>(() => {
  const byId = new Map<string, Located<SecurityListDTO>[]>()
  for (const l of props.ws.securityLists.value) {
    const list = byId.get(l.accountId)
    if (list) list.push(l)
    else byId.set(l.accountId, [l])
  }
  return [...byId.entries()].map(([id, rows]) => {
    const a = accountById(id)
    return {
      label: `${a.code} · ${a.alias}`,
      options: rows.map(l => ({
        value: listKey(l),
        label: `${l.region} · ${l.item.displayName}`,
        dot: acctColor(a.colorIndex)
      }))
    }
  })
})

const templateTargetNote = computed(() => {
  const l = selectedList.value
  if (!l) return t.networkPage.pickListFirst
  return t.networkPage.appendTo(accountById(l.accountId).alias, l.region, l.item.displayName)
})

const ruleRows = computed<RuleRow[]>(() => flattenSecurityRules(selectedList.value?.item))

async function saveRules(
  ingress: IngressRuleDTO[],
  egress: EgressRuleDTO[],
  successText: string,
  confirmed = false
): Promise<boolean> {
  const target = selectedList.value
  if (!target) return false

  savingRules.value = true
  try {
    const updated = await network.updateSecurityList(
      target.item.id, target.accountId, target.region, ingress, egress, confirmed
    )
    target.item = { ...updated, allowAllRules: updated.allowAllRules ?? null }
    toast({ tone: 'success', title: successText })
    return true
  } catch (err) {
    if (!confirmed && err instanceof ApiError && err.needsConfirm) {
      ask({
        level: 2,
        title: egress.length === 0 ? t.networkPage.noInternet : t.networkPage.allowAllTitle,
        body: err.message || t.networkPage.allowAllBody,
        okLabel: t.common.ok,
        onConfirm: () => { void saveRules(ingress, egress, successText, true) }
      })
      return false
    }
    toastError(t.networkPage.saveFailed, err)
    await props.ws.loadNetwork()
    return false
  } finally {
    savingRules.value = false
  }
}

function addTemplate(tpl: RuleTemplateDTO) {
  const list = selectedList.value?.item
  if (!list) {
    toast({ tone: 'warning', title: t.networkPage.selectListFirst })
    return
  }

  const commit = (confirmed: boolean) => {
    const ingress = [...(list.ingressSecurityRules ?? [])]
    const egress = [...(list.egressSecurityRules ?? [])]
    const range = tpl.port > 0 ? { min: tpl.port, max: tpl.port } : undefined
    if (tpl.direction === 'egress') {
      egress.push(buildEgress(tpl.protocol, '0.0.0.0/0', tpl.description, range))
    } else {
      ingress.push(buildIngress(tpl.protocol, '0.0.0.0/0', tpl.description, range))
    }
    void saveRules(ingress, egress, t.networkPage.templateAdded(tpl.label), confirmed)
  }

  if (tpl.dangerous) {
    ask({
      level: 2,
      title: t.networkPage.allowAllTitle,
      body: t.networkPage.allowAllBody,
      okLabel: t.networkPage.addAnyway,
      onConfirm: () => commit(true)
    })
    return
  }
  commit(false)
}

function restoreEgress() {
  const list = selectedList.value?.item
  if (!list) return
  const egress = [
    ...(list.egressSecurityRules ?? []),
    buildEgress('all', '0.0.0.0/0', t.networkPage.defaultEgressDesc)
  ]
  void saveRules(list.ingressSecurityRules ?? [], egress, t.networkPage.egressRestored)
}

const manual = reactive({
  direction: 'ingress' as RuleDirection,
  protocol: '6',
  cidr: '0.0.0.0/0',
  ports: '',
  description: ''
})

const DIRECTION_GROUPS = computed<SelectGroup[]>(() => [{
  label: '',
  options: [
    { value: 'ingress', label: t.networkPage.dir.ingress },
    { value: 'egress', label: t.networkPage.dir.egress }
  ]
}])

const manualHasPorts = computed(() => manual.protocol === '6' || manual.protocol === '17')

const manualError = computed(() => {
  const bad = cidrError(manual.cidr)
  if (bad) return bad
  if (!manualHasPorts.value) return ''
  const ports = parsePorts(manual.ports)
  return typeof ports === 'string' ? ports : ''
})

const manualPreview = computed(() => {
  const dir = t.networkPage.dir[manual.direction]
  const proto = PROTO_NAME[manual.protocol] ?? manual.protocol
  const ports = manualHasPorts.value ? (manual.ports.trim() || t.networkPage.allPorts) : t.networkPage.allPorts
  const side = manual.direction === 'egress' ? t.networkPage.target : t.networkPage.source
  return `${dir} · ${proto} · ${side} ${manual.cidr.trim() || '?'} · ${ports}`
})

function addManualRule() {
  const list = selectedList.value?.item
  if (!list) {
    toast({ tone: 'warning', title: t.networkPage.selectListFirst })
    return
  }
  if (manualError.value) {
    toast({ tone: 'warning', title: manualError.value })
    return
  }

  const cidr = manual.cidr.trim()
  const parsed = manualHasPorts.value ? parsePorts(manual.ports) : null
  const range = typeof parsed === 'string' ? null : parsed
  const desc = manual.description.trim()

  const commit = (confirmed: boolean) => {
    const ingress = [...(list.ingressSecurityRules ?? [])]
    const egress = [...(list.egressSecurityRules ?? [])]
    if (manual.direction === 'egress') {
      egress.push(buildEgress(manual.protocol, cidr, desc, range ?? undefined))
    } else {
      ingress.push(buildIngress(manual.protocol, cidr, desc, range ?? undefined))
    }
    void saveRules(ingress, egress, t.networkPage.customAdded, confirmed).then(ok => {
      if (ok) manual.description = ''
    })
  }

  if (isWideOpenIngress(manual.direction, manual.protocol, cidr, range)) {
    ask({
      level: 2,
      title: t.networkPage.wideOpenTitle,
      body: t.networkPage.wideOpenBody(manualPreview.value, cidr),
      okLabel: t.networkPage.addAnyway,
      onConfirm: () => commit(true)
    })
    return
  }
  commit(false)
}

function removeRule(row: RuleRow) {
  const list = selectedList.value?.item
  if (!list) return

  const lastEgress = row.dir === 'egress' && (list.egressSecurityRules?.length ?? 0) <= 1
  const ruleLabel = `${t.networkPage.dir[row.dir]} ${row.proto} ${row.cidr} ${row.ports}`
  const body = lastEgress
    ? `${t.networkPage.deleteRuleBody(ruleLabel)}\n\n${t.networkPage.noEgressWarn}${t.networkPage.noInternet}${t.networkPage.noEgressTail}`
    : t.networkPage.deleteRuleBody(ruleLabel)

  ask({
    level: 2,
    title: t.networkPage.deleteRuleTitle,
    body,
    okLabel: t.networkPage.deleteRule,
    onConfirm: () => {
      const ingress = [...(list.ingressSecurityRules ?? [])]
      const egress = [...(list.egressSecurityRules ?? [])]
      if (row.dir === 'ingress') ingress.splice(row.index, 1)
      else egress.splice(row.index, 1)
      void saveRules(ingress, egress, t.networkPage.ruleDeleted, true)
    }
  })
}
</script>

<template>
  <div>
    <div v-if="selectedList?.item.noEgress" class="warn-bar">
      <span class="t-xs">
        {{ t.networkPage.noEgressWarn }}
        <strong>{{ t.networkPage.noInternet }}</strong>{{ t.networkPage.noEgressTail }}
      </span>
      <button class="btn btn--sm btn--primary" :disabled="savingRules" @click="restoreEgress">
        {{ t.networkPage.restoreEgress }}
      </button>
    </div>

    <SectionCard :title="t.networkPage.templatesTitle" :note="templateTargetNote">
      <div class="table-scroll"><div class="table-scroll__inner" style="min-width: 680px">
        <div v-for="tpl in ws.templates.value" :key="tpl.key" class="row cols-tpl">
          <span class="acct-bar" :style="{ background: tpl.dangerous ? 'var(--danger)' : 'var(--success)' }" />
          <span class="t-xs" :style="{ color: tpl.dangerous ? 'var(--danger)' : 'var(--success)', fontWeight: 600 }">
            {{ tpl.dangerous ? '⚠ ' : '' }}{{ tpl.label }}
          </span>
          <span class="t-xs dim">{{ tpl.description }}</span>
          <span class="mono t-xs dim">
            {{ t.networkPage.dir[tpl.direction === 'egress' ? 'egress' : 'ingress'] }}
            {{ PROTO_NAME[tpl.protocol] ?? tpl.protocol }} 0.0.0.0/0{{ tpl.port ? ' : ' + tpl.port : '' }}
          </span>
          <button class="btn btn--sm" :class="tpl.dangerous ? 'btn--danger' : ''"
                  :disabled="savingRules || !selectedList" @click="addTemplate(tpl)">{{ t.networkPage.add }}</button>
        </div>
      </div></div>
    </SectionCard>

    <SectionCard :title="t.networkPage.customTitle" class="mt" :note="templateTargetNote">
      <div class="manual">
        <div class="field">
          <span class="lbl">{{ t.networkPage.direction }}</span>
          <SelectMenu :model-value="manual.direction" :groups="DIRECTION_GROUPS" :min-width="120"
                      :aria-label="t.networkPage.ruleDirection"
                      @update:model-value="manual.direction = $event as RuleDirection" />
        </div>
        <div class="field">
          <span class="lbl">{{ t.networkPage.protocol }}</span>
          <SelectMenu v-model="manual.protocol" :groups="PROTOCOL_GROUPS" :min-width="120"
                      :aria-label="t.networkPage.ruleProtocol" />
        </div>
        <div class="field">
          <label for="rule-cidr">{{ manual.direction === 'egress' ? t.networkPage.targetCidr : t.networkPage.sourceCidr }}</label>
          <input id="rule-cidr" v-model="manual.cidr" class="input mono" placeholder="0.0.0.0/0" />
        </div>
        <div class="field">
          <label for="rule-ports">{{ t.networkPage.ports }}</label>
          <input id="rule-ports" v-model="manual.ports" class="input mono"
                 :disabled="!manualHasPorts"
                 :placeholder="manualHasPorts ? t.networkPage.portsPlaceholder : t.networkPage.noPorts" />
        </div>
        <div class="field manual-desc">
          <label for="rule-desc">{{ t.networkPage.description }}</label>
          <input id="rule-desc" v-model="manual.description" class="input" :placeholder="t.networkPage.descPlaceholder" />
        </div>
      </div>

      <div class="manual-foot">
        <span class="t-xs" :style="{ color: manualError ? 'var(--danger)' : 'var(--text-secondary)' }">
          {{ manualError || manualPreview }}
        </span>
        <button class="btn btn--sm btn--primary"
                :disabled="savingRules || !selectedList || !!manualError" @click="addManualRule">
          {{ t.networkPage.addRule }}
        </button>
      </div>
    </SectionCard>

    <SectionCard :title="t.networkPage.listTitle" class="mt"
                 :note="selectedList ? `${accountById(selectedList.accountId).code} · ${selectedList.region}` : ''">
      <div class="picker">
        <span class="t-xs dim">{{ t.networkPage.editTarget }}</span>
        <SelectMenu :model-value="ws.selectedListKey.value" :groups="listGroups" :min-width="360"
                    :aria-label="t.networkPage.editTargetLabel" :placeholder="t.networkPage.noEditable"
                    @update:model-value="ws.selectedListKey.value = $event" />
      </div>

      <SkeletonRows v-if="ws.loading.value && !ws.hasNet.value" :rows="4" />
      <EmptyState v-else-if="!selectedList" :title="t.networkPage.noLists" />
      <template v-else>
        <div class="table-scroll"><div class="table-scroll__inner" style="min-width: 690px">
          <div class="head cols-rule">
            <span>{{ t.networkPage.colDir }}</span>
            <span>{{ t.networkPage.colProto }}</span>
            <span>{{ t.networkPage.colCidr }}</span>
            <span>{{ t.networkPage.colPorts }}</span>
            <span>{{ t.networkPage.colDesc }}</span>
            <span />
          </div>
          <div v-for="r in ruleRows" :key="r.dir + r.index" class="row cols-rule">
            <span class="acct-bar" :style="{ background: r.danger ? 'var(--danger)' : 'var(--success)' }" />
            <span class="t-xs" :style="{ color: r.danger ? 'var(--danger)' : 'var(--text-primary)' }">{{ t.networkPage.dir[r.dir] }}</span>
            <span class="mono t-xs">{{ r.proto }}</span>
            <span class="mono t-xs">{{ r.cidr }}</span>
            <span class="mono t-xs">{{ r.ports }}</span>
            <span class="t-xs" :style="{ color: r.danger ? 'var(--danger)' : 'var(--text-secondary)' }">
              {{ r.danger ? t.networkPage.openWarn : r.desc }}
            </span>
            <button class="btn btn--sm btn--danger" :disabled="savingRules" @click="removeRule(r)">{{ t.common.delete }}</button>
          </div>
        </div></div>
      </template>
    </SectionCard>
  </div>
</template>

<style scoped src="./network.css"></style>
<style scoped>
.picker { display: flex; align-items: center; gap: 10px; padding: 12px 20px; border-bottom: 1px solid var(--border-subtle); }
.picker .input { max-width: 420px; height: 32px; }
.manual {
  display: grid; gap: 12px; padding: 16px 20px;
  grid-template-columns: repeat(auto-fit, minmax(160px, 1fr));
}
.manual-desc { grid-column: 1 / -1; }
.manual .lbl { font-size: 12px; color: var(--text-secondary); }
.manual :deep(.sm__trigger) { width: 100%; }
.manual .input { height: 32px; }
.manual-foot {
  display: flex; align-items: center; justify-content: space-between; gap: 12px;
  padding: 0 20px 16px;
}
.warn-bar {
  display: flex; align-items: center; justify-content: space-between; gap: 16px;
  margin-bottom: 16px; padding: 12px 16px;
  border: 1px solid var(--warning); border-radius: var(--radius-md);
  background: var(--warning-soft); color: var(--warning); line-height: 18px;
}
.warn-bar .btn { flex-shrink: 0; }

@media (max-width: 767px) {
  .picker { flex-direction: column; align-items: stretch; padding: 12px 14px; }
  .picker :deep(.sm__trigger) { width: 100%; }
  .warn-bar { flex-direction: column; align-items: stretch; gap: 10px; }
  .manual { padding: 14px; grid-template-columns: 1fr; }
  .manual-foot { flex-direction: column; align-items: stretch; padding: 0 14px 14px; }
}
</style>
