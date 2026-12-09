<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { t } from '@/i18n'
import { useStore } from '@/store'
import { acctColor } from '@/lib/format'
import { groupByAccount } from '@/lib/grouping'
import { isMobile } from '@/lib/columns'
import {
  network,
  instances as instancesApi,
  accounts as accountsApi,
  type BindReservedIpDTO,
  type VnicInfoDTO
} from '@/api'
import SectionCard from '@/components/SectionCard.vue'
import AccountChip from '@/components/AccountChip.vue'
import AccountGroupRow from '@/components/AccountGroupRow.vue'
import MaskedText from '@/components/MaskedText.vue'
import EmptyState from '@/components/EmptyState.vue'
import SkeletonRows from '@/components/SkeletonRows.vue'
import SelectMenu, { type SelectGroup } from '@/components/SelectMenu.vue'
import type { NetworkWorkspace } from './useNetworkWorkspace'

interface ReservedIpRow {
  id: string
  accountId: string
  region: string
  ipAddress: string
  displayName: string
  lifecycleState: string
  assigned: boolean
  instanceId?: string
  instanceName?: string
  instanceState?: string
  vnicId?: string
  vnicName?: string
  isPrimaryVnic: boolean
  privateIp?: string
  isPrimaryPrivateIp: boolean
}

interface PrivateSlotOption {
  key: string
  kind: 'primary' | 'secondaryPrivate' | 'secondaryVnicPrimary' | 'secondaryVnicPrivate'
  vnicName: string
  privateIp: string
  vnicId?: string
  privateIpId?: string
  currentIp: string
  currentPublicIpId: string
  currentType: string
}

const props = defineProps<{ ws: NetworkWorkspace }>()
const { state, accountById, ask, toast, toastError, trackJob, refreshInstances } = useStore()
const shownIp = props.ws.shownIp

const reservedIps = computed<ReservedIpRow[]>(() => {
  const instMap = new Map(state.instances.map(i => [i.id, i]))
  return props.ws.reservedPublicIps.value.map(({ accountId, region, item }) => {
    const live = item.instanceId ? instMap.get(item.instanceId) : undefined
    const assigned = !!(item.privateIpId || item.assignedEntityId)
    return {
      id: item.id,
      accountId,
      region,
      ipAddress: item.ipAddress,
      displayName: item.displayName || '',
      lifecycleState: item.lifecycleState || '',
      assigned,
      instanceId: item.instanceId,
      instanceName: live?.name ?? item.instanceName,
      instanceState: live?.state ?? item.instanceState,
      vnicId: item.vnicId,
      vnicName: item.vnicName,
      isPrimaryVnic: item.isPrimaryVnic !== false,
      privateIp: item.privateIp,
      isPrimaryPrivateIp: item.isPrimaryPrivateIp !== false
    }
  })
})

const reservedGroups = computed(() =>
  groupByAccount(reservedIps.value, state.groupByAccount, accountById)
)

const createReservedOpen = ref(false)
const creatingReserved = ref(false)
const createReservedForm = reactive({ targetKey: '', displayName: '' })

const targetMenuGroups = computed<SelectGroup[]>(() => {
  const byAcct = new Map<string, string[]>()
  for (const trg of props.ws.targets.value) {
    const list = byAcct.get(trg.accountId)
    if (list) list.push(trg.region)
    else byAcct.set(trg.accountId, [trg.region])
  }
  return [...byAcct.entries()].map(([accountId, regions]) => {
    const a = accountById(accountId)
    return {
      label: `${a.code} · ${a.alias}`,
      options: regions.map(region => ({
        value: `${accountId}|${region}`,
        label: `${a.alias} · ${region}`,
        dot: acctColor(a.colorIndex)
      }))
    }
  })
})

function openCreateReserved() {
  createReservedOpen.value = !createReservedOpen.value
  if (createReservedOpen.value) {
    if (!createReservedForm.targetKey || !props.ws.targets.value.some(x => `${x.accountId}|${x.region}` === createReservedForm.targetKey)) {
      const first = props.ws.targets.value[0]
      createReservedForm.targetKey = first ? `${first.accountId}|${first.region}` : ''
    }
    createReservedForm.displayName = ''
  }
}

async function submitCreateReserved() {
  const [accountId, region] = createReservedForm.targetKey.split('|')
  if (!accountId || !region) return
  creatingReserved.value = true
  try {
    const created = await network.createReservedIp(accountId, region, createReservedForm.displayName.trim())
    createReservedOpen.value = false
    toast({ tone: 'success', title: t.networkPage.createReservedDone(shownIp(created.ipAddress)) })
    await props.ws.reloadIpLists()
  } catch (err) {
    toastError(t.networkPage.createReservedFailed, err)
  } finally {
    creatingReserved.value = false
  }
}

const reservedBusyId = ref('')

function unbindReserved(row: ReservedIpRow) {
  const target = row.instanceName
    ? `${row.instanceName}${row.privateIp ? ` (${shownIp(row.privateIp)})` : ''}`
    : t.networkPage.reservedBoundOther
  ask({
    level: 2,
    title: t.networkPage.unbindTitle(shownIp(row.ipAddress)),
    body: t.networkPage.unbindBody(target),
    okLabel: t.networkPage.unbind,
    onConfirm: async () => {
      reservedBusyId.value = row.id
      try {
        await network.unbindReservedIp(row.id, row.accountId, row.region)
        toast({ tone: 'success', title: t.networkPage.unbindDone(shownIp(row.ipAddress)) })
        await Promise.all([props.ws.reloadIpLists(), refreshInstances()])
      } catch (err) {
        toastError(t.networkPage.unbindFailed, err)
      } finally {
        reservedBusyId.value = ''
      }
    }
  })
}

function releaseReserved(row: ReservedIpRow) {
  const ipText = shownIp(row.ipAddress)
  ask({
    level: 3,
    title: t.networkPage.releaseTitle(ipText),
    body: t.networkPage.releaseBody,
    noun: row.ipAddress,
    nounLabel: t.networkPage.ipAddressLabel,
    losses: [t.networkPage.reservedIpLoss(ipText, row.displayName)],
    okLabel: t.networkPage.release,
    onConfirm: async () => {
      reservedBusyId.value = row.id
      try {
        await accountsApi.releaseReservedIp(row.accountId, row.id, row.region, row.ipAddress)
        toast({ tone: 'success', title: t.networkPage.releaseDone(ipText) })
        await props.ws.reloadIpLists()
      } catch (err) {
        toastError(t.networkPage.releaseFailed, err)
      } finally {
        reservedBusyId.value = ''
      }
    }
  })
}

const bindingReserved = ref<ReservedIpRow | null>(null)
const bindInstId = ref('')
const bindSlotKey = ref('')
const bindSlotsLoading = ref(false)
const bindSlots = ref<PrivateSlotOption[]>([])
const submittingBind = ref(false)
let bindDetailSeq = 0

const bindInstOptions = computed<SelectGroup[]>(() => {
  const target = bindingReserved.value
  if (!target) return []
  const candidates = state.instances.filter(i =>
    i.accountId === target.accountId && i.region === target.region && i.state !== 'TERMINATED'
  )
  return [{
    label: '',
    options: candidates.map(i => ({
      value: i.id,
      label: `${i.name} (${i.publicIp !== '—' ? shownIp(i.publicIp) : shownIp(i.privateIp)})`
    }))
  }]
})

const bindSlotGroups = computed<SelectGroup[]>(() => [{
  label: '',
  options: bindSlots.value.map(s => {
    const priv = shownIp(s.privateIp)
    const base = s.kind === 'primary'
      ? t.networkPage.slotPrimary(priv)
      : s.kind === 'secondaryPrivate'
        ? t.networkPage.slotSecondaryPrivate(priv)
        : s.kind === 'secondaryVnicPrimary'
          ? t.networkPage.slotSecondaryVnicPrimary(s.vnicName, priv)
          : t.networkPage.slotSecondaryVnicPrivate(s.vnicName, priv)
    const cur = !s.currentIp
      ? t.networkPage.slotCurrentNone
      : s.currentType === 'RESERVED'
        ? t.networkPage.slotCurrentReserved(shownIp(s.currentIp))
        : t.networkPage.slotCurrentEphemeral(shownIp(s.currentIp))
    return { value: s.key, label: base + cur }
  })
}])

function buildSlotOptions(vnics: VnicInfoDTO[]): PrivateSlotOption[] {
  const out: PrivateSlotOption[] = []
  for (const v of vnics) {
    const vnicName = v.displayName || v.vnicId.slice(-6)
    if (!v.publicIpUnknown) {
      out.push({
        key: `vnic:${v.vnicId}:primary`,
        kind: v.isPrimary ? 'primary' : 'secondaryVnicPrimary',
        vnicName,
        privateIp: v.privateIp,
        vnicId: v.isPrimary ? undefined : v.vnicId,
        privateIpId: undefined,
        currentIp: v.publicIp || '',
        currentPublicIpId: v.publicIpId || '',
        currentType: v.publicIpType || (v.publicIp ? 'EPHEMERAL' : '')
      })
    }
    for (const sip of v.secondaryIps ?? []) {
      if (sip.publicIpUnknown) continue
      out.push({
        key: `priv:${sip.privateIpId}`,
        kind: v.isPrimary ? 'secondaryPrivate' : 'secondaryVnicPrivate',
        vnicName,
        privateIp: sip.privateIp,
        vnicId: v.isPrimary ? undefined : v.vnicId,
        privateIpId: sip.privateIpId,
        currentIp: sip.publicIp || '',
        currentPublicIpId: sip.publicIpId || '',
        currentType: sip.publicIpType || (sip.publicIp ? 'RESERVED' : '')
      })
    }
  }
  return out
}

async function loadBindSlots(instanceId: string) {
  const seq = ++bindDetailSeq
  bindSlots.value = []
  bindSlotKey.value = ''
  if (!instanceId) return
  bindSlotsLoading.value = true
  try {
    const detail = await instancesApi.detail(instanceId)
    if (seq !== bindDetailSeq) return
    bindSlots.value = buildSlotOptions(detail.vnics ?? [])
    bindSlotKey.value = bindSlots.value[0]?.key ?? ''
  } catch (err) {
    if (seq === bindDetailSeq) toastError(t.networkPage.bindFailed, err)
  } finally {
    if (seq === bindDetailSeq) bindSlotsLoading.value = false
  }
}

function openBindPanel(row: ReservedIpRow) {
  if (bindingReserved.value?.id === row.id) {
    bindingReserved.value = null
    return
  }
  bindingReserved.value = row
  const first = state.instances.find(i =>
    i.accountId === row.accountId && i.region === row.region && i.state !== 'TERMINATED'
  )
  bindInstId.value = first?.id ?? ''
  void loadBindSlots(bindInstId.value)
}

watch(bindInstId, id => {
  if (bindingReserved.value) void loadBindSlots(id)
})

function submitBindReserved() {
  const row = bindingReserved.value
  const inst = state.instances.find(i => i.id === bindInstId.value)
  const slot = bindSlots.value.find(s => s.key === bindSlotKey.value)
  if (!row || !inst || !slot) return
  const body = !slot.currentIp
    ? t.networkPage.bindConfirmEmpty
    : slot.currentType === 'RESERVED'
      ? t.networkPage.bindConfirmReserved(shownIp(slot.currentIp))
      : t.networkPage.bindConfirmEphemeral(shownIp(slot.currentIp))
  ask({
    level: 2,
    title: t.networkPage.bindConfirmTitle(shownIp(row.ipAddress), inst.name),
    body,
    okLabel: t.networkPage.confirmBind,
    onConfirm: async () => {
      submittingBind.value = true
      try {
        const { job } = await instancesApi.bindReservedIp(inst.id, {
          reservedIpId: row.id,
          vnicId: slot.vnicId,
          privateIpId: slot.privateIpId,
          expectPublicIpId: slot.currentPublicIpId,
          expectPublicIp: slot.currentIp
        })
        bindingReserved.value = null
        trackJob(job, {
          onSuccess: (finished) => {
            const res = finished.result as BindReservedIpDTO | undefined
            toast({ tone: 'success', title: t.networkPage.bindDone(shownIp(res?.newIp || row.ipAddress), inst.name) })
            void Promise.all([props.ws.reloadIpLists(), refreshInstances()])
          }
        })
      } catch (err) {
        toastError(t.networkPage.bindFailed, err)
      } finally {
        submittingBind.value = false
      }
    }
  })
}
</script>

<template>
  <SectionCard :title="t.networkPage.reservedTitle" :note="t.networkPage.reservedNote">
    <template #action>
      <button class="btn btn--sm btn--primary" :disabled="ws.targets.value.length === 0" @click="openCreateReserved">
        {{ t.networkPage.createReserved }}
      </button>
    </template>

    <div v-if="createReservedOpen" class="inline-form">
      <label class="field">
        <span class="lbl">{{ t.networkPage.createReservedTarget }}</span>
        <SelectMenu v-model="createReservedForm.targetKey" :groups="targetMenuGroups" :aria-label="t.networkPage.createReservedTarget" />
      </label>
      <label class="field">
        <span class="lbl">{{ t.networkPage.createReservedName }}</span>
        <input v-model="createReservedForm.displayName" class="input" :placeholder="t.networkPage.createReservedNamePlaceholder" />
      </label>
      <div class="inline-form__actions">
        <button class="btn btn--sm btn--primary" :disabled="creatingReserved || !createReservedForm.targetKey" @click="submitCreateReserved">
          {{ creatingReserved ? t.networkPage.creating : t.networkPage.createAction }}
        </button>
        <button class="btn btn--sm" @click="createReservedOpen = false">{{ t.common.cancel }}</button>
      </div>
    </div>

    <div v-if="bindingReserved" class="inline-form inline-form--bind">
      <div class="inline-form__head t-xs">{{ t.networkPage.bindPanelTitle(shownIp(bindingReserved.ipAddress)) }}</div>
      <p v-if="(bindInstOptions[0]?.options.length ?? 0) === 0" class="t-xs dim">{{ t.networkPage.noInstancesInRegion }}</p>
      <template v-else>
        <label class="field">
          <span class="lbl">{{ t.networkPage.pickInstance }}</span>
          <SelectMenu v-model="bindInstId" :groups="bindInstOptions" :aria-label="t.networkPage.pickInstance" />
        </label>
        <label class="field field--wide">
          <span class="lbl">{{ t.networkPage.pickPrivateSlot }}</span>
          <span v-if="bindSlotsLoading" class="t-xs dim">{{ t.networkPage.loadingSlots }}</span>
          <SelectMenu v-else v-model="bindSlotKey" :groups="bindSlotGroups" :aria-label="t.networkPage.pickPrivateSlot" />
        </label>
      </template>
      <div class="inline-form__actions">
        <button class="btn btn--sm btn--primary" :disabled="submittingBind || bindSlotsLoading || !bindSlotKey" @click="submitBindReserved">
          {{ t.networkPage.confirmBind }}
        </button>
        <button class="btn btn--sm" @click="bindingReserved = null">{{ t.common.cancel }}</button>
      </div>
    </div>

    <SkeletonRows v-if="(ws.loading.value && !ws.hasNet.value) || (ws.reservedIpsLoading.value && !ws.reservedIpLoaded.value)" :rows="2" />
    <EmptyState v-else-if="reservedIps.length === 0" :title="t.networkPage.noReservedIps"
                :sub="t.networkPage.noReservedIpsBody" />
    <template v-else-if="!isMobile">
      <div class="head cols-reserved">
        <span>IP</span>
        <span>{{ t.networkPage.colName }}</span>
        <span>{{ t.networkPage.colAccount }}</span>
        <span>{{ t.networkPage.colRegion }}</span>
        <span>{{ t.networkPage.colBindTarget }}</span>
        <span>{{ t.networkPage.colState }}</span>
        <span />
      </div>
      <template v-for="g in reservedGroups" :key="g.key">
        <AccountGroupRow v-if="g.account" :account="g.account" :count="g.rows.length" unit="publicIp" />
        <div v-for="r in g.rows" :key="r.accountId + r.id" class="row cols-reserved">
          <span class="acct-bar" :style="{ background: acctColor(accountById(r.accountId).colorIndex) }" />
          <span class="mono t-xs"><MaskedText :value="r.ipAddress" kind="ip" copyable /></span>
          <span class="t-xs dim" :title="r.displayName || ''">{{ r.displayName || '—' }}</span>
          <AccountChip :account="accountById(r.accountId)" />
          <span class="mono t-xs dim">{{ r.region }}</span>
          <span v-if="r.instanceId" class="res-target t-xs" :title="r.privateIp ? `${r.instanceName} · ${shownIp(r.privateIp)}` : r.instanceName">
            <span class="res-target__name">{{ r.instanceName }}</span>
            <span class="ip-tag t-2xs" :class="!r.isPrimaryPrivateIp ? 'ip-tag--sec-reserved' : 'ip-tag--reserved'">
              {{ !r.isPrimaryPrivateIp ? t.networkPage.reservedTagSecondary : !r.isPrimaryVnic ? t.networkPage.reservedTagSecondaryVnic : t.networkPage.reservedTagPrimary }}
            </span>
            <span v-if="r.privateIp" class="mono dim"><MaskedText :value="r.privateIp" kind="ip" /></span>
          </span>
          <span v-else-if="r.assigned" class="t-xs dim">{{ t.networkPage.reservedBoundOther }}</span>
          <span v-else class="t-xs dim">{{ t.networkPage.reservedUnbound }}</span>
          <span class="t-xs" :style="{ color: r.assigned ? 'var(--text-secondary)' : (!r.lifecycleState || r.lifecycleState === 'AVAILABLE') ? 'var(--success)' : 'var(--warning)' }">
            {{ r.assigned ? t.networkPage.bound : (!r.lifecycleState || r.lifecycleState === 'AVAILABLE') ? t.networkPage.reservedAvailable : t.networkPage.reservedTransitioning }}
          </span>
          <span class="res-acts">
            <button v-if="r.assigned" class="btn btn--sm btn--warning" :disabled="reservedBusyId === r.id" @click="unbindReserved(r)">
              {{ t.networkPage.unbind }}
            </button>
            <template v-else>
              <button class="btn btn--sm" :disabled="reservedBusyId === r.id || (!!r.lifecycleState && r.lifecycleState !== 'AVAILABLE')" @click="openBindPanel(r)">
                {{ t.networkPage.bind }}
              </button>
              <button class="btn btn--sm btn--warning" :disabled="reservedBusyId === r.id || (!!r.lifecycleState && r.lifecycleState !== 'AVAILABLE')" @click="releaseReserved(r)">
                {{ t.networkPage.release }}
              </button>
            </template>
          </span>
        </div>
      </template>
    </template>
    <template v-else>
      <template v-for="g in reservedGroups" :key="g.key">
        <AccountGroupRow v-if="g.account" :account="g.account" :count="g.rows.length" unit="publicIp" />
        <div v-for="r in g.rows" :key="r.accountId + r.id" class="m-ip">
          <span class="acct-bar" :style="{ background: acctColor(accountById(r.accountId).colorIndex) }" />
          <div class="m-ip__top">
            <span class="mono t-sm m-ip__addr"><MaskedText :value="r.ipAddress" kind="ip" copyable /></span>
            <span class="t-2xs m-ip__state" :style="{ color: r.assigned ? 'var(--text-secondary)' : (!r.lifecycleState || r.lifecycleState === 'AVAILABLE') ? 'var(--success)' : 'var(--warning)' }">
              {{ r.assigned ? t.networkPage.bound : (!r.lifecycleState || r.lifecycleState === 'AVAILABLE') ? t.networkPage.reservedAvailable : t.networkPage.reservedTransitioning }}
            </span>
          </div>
          <div class="m-ip__meta">
            <AccountChip :account="accountById(r.accountId)" />
            <span class="mono t-2xs dim">{{ r.region }}</span>
            <span v-if="r.displayName" class="t-2xs dim">{{ r.displayName }}</span>
          </div>
          <div class="m-ip__target t-xs">
            <template v-if="r.instanceId">
              <span>{{ r.instanceName }}</span>
              <span class="ip-tag t-2xs" :class="!r.isPrimaryPrivateIp ? 'ip-tag--sec-reserved' : 'ip-tag--reserved'">
                {{ !r.isPrimaryPrivateIp ? t.networkPage.reservedTagSecondary : !r.isPrimaryVnic ? t.networkPage.reservedTagSecondaryVnic : t.networkPage.reservedTagPrimary }}
              </span>
              <span v-if="r.privateIp" class="mono dim"><MaskedText :value="r.privateIp" kind="ip" /></span>
            </template>
            <span v-else-if="r.assigned" class="dim">{{ t.networkPage.reservedBoundOther }}</span>
            <span v-else class="dim">{{ t.networkPage.reservedUnbound }}</span>
          </div>
          <div class="m-ip__acts">
            <button v-if="r.assigned" class="btn btn--sm btn--warning" :disabled="reservedBusyId === r.id" @click="unbindReserved(r)">
              {{ t.networkPage.unbind }}
            </button>
            <template v-else>
              <button class="btn btn--sm" :disabled="reservedBusyId === r.id || (!!r.lifecycleState && r.lifecycleState !== 'AVAILABLE')" @click="openBindPanel(r)">
                {{ t.networkPage.bind }}
              </button>
              <button class="btn btn--sm btn--warning" :disabled="reservedBusyId === r.id || (!!r.lifecycleState && r.lifecycleState !== 'AVAILABLE')" @click="releaseReserved(r)">
                {{ t.networkPage.release }}
              </button>
            </template>
          </div>
        </div>
      </template>
    </template>
  </SectionCard>
</template>

<style scoped src="./network.css"></style>
<style scoped>
.res-target { display: inline-flex !important; align-items: center; gap: 6px; overflow: hidden; }
.res-target__name { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.res-acts { display: flex; align-items: center; justify-content: flex-end; gap: 6px; overflow: visible !important; }
</style>
