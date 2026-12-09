<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { t } from '@/i18n'
import { useStore } from '@/store'
import { acctColor, copy } from '@/lib/format'
import { groupByAccount } from '@/lib/grouping'
import { isMobile } from '@/lib/columns'
import {
  network,
  instances as instancesApi,
  errorText,
  type BindReservedIpDTO,
  type ChangeIpDTO,
  type SwitchEphemeralIpDTO
} from '@/api'
import SectionCard from '@/components/SectionCard.vue'
import AccountChip from '@/components/AccountChip.vue'
import AccountGroupRow from '@/components/AccountGroupRow.vue'
import MaskedText from '@/components/MaskedText.vue'
import EmptyState from '@/components/EmptyState.vue'
import SkeletonRows from '@/components/SkeletonRows.vue'
import SelectMenu, { type SelectGroup } from '@/components/SelectMenu.vue'
import type { NetworkWorkspace } from './useNetworkWorkspace'

interface PublicIpRow {
  key: string
  publicIpId?: string
  accountId: string
  region: string
  ipAddress: string
  lifetime: string
  instanceId: string
  instanceName: string
  instanceState: string
  vnicId?: string
  vnicName?: string
  isPrimaryVnic: boolean
  privateIpId?: string
  privateIp?: string
  isPrimaryPrivateIp: boolean
}

const props = defineProps<{ ws: NetworkWorkspace }>()
const { state, accountById, ask, toast, toastError, visibleInstances, trackJob, refreshInstances } = useStore()
const shownIp = props.ws.shownIp

const changingIpKey = ref('')
const unassigningIpKey = ref('')
const switchingEphemeralKey = ref('')
const switchingReservedRow = ref<PublicIpRow | null>(null)
const switchReservedId = ref('')
const quickCreatingSwitchReserved = ref(false)
const submittingSwitchReserved = ref(false)
const ipBatchMode = ref(false)
const selectedIpKeys = ref<Set<string>>(new Set())
const batchChangingIp = ref(false)
let batchReloadTimer = 0

onBeforeUnmount(() => {
  window.clearTimeout(batchReloadTimer)
})

const publicIps = computed<PublicIpRow[]>(() => {
  const instMap = new Map(state.instances.map(i => [i.id, i]))
  const rows: PublicIpRow[] = []

  for (const entry of props.ws.boundPublicIps.value) {
    const item = entry.item
    if (!item.ipAddress || !item.instanceId) continue
    const live = instMap.get(item.instanceId)
    const instState = live?.state ?? item.instanceState ?? 'RUNNING'
    if (instState === 'TERMINATED') continue
    rows.push({
      key: `${entry.accountId}|${entry.region}|${item.id || item.ipAddress}`,
      publicIpId: item.lifetime === 'RESERVED' && item.id?.startsWith('ocid1.') ? item.id : undefined,
      accountId: entry.accountId,
      region: entry.region,
      ipAddress: item.ipAddress,
      lifetime: item.lifetime || 'EPHEMERAL',
      instanceId: item.instanceId,
      instanceName: live?.name ?? item.instanceName ?? '—',
      instanceState: instState,
      vnicId: item.vnicId,
      vnicName: item.vnicName,
      isPrimaryVnic: item.isPrimaryVnic !== false,
      privateIpId: item.privateIpId || undefined,
      privateIp: item.privateIp || undefined,
      isPrimaryPrivateIp: item.isPrimaryPrivateIp !== false
    })
  }

  for (const i of visibleInstances.value) {
    if (i.state === 'TERMINATED' || i.publicIp === '—') continue
    if (props.ws.loadedPublicIpTargets.value.has(`${i.accountId}|${i.region}`)) continue
    rows.push({
      key: `${i.accountId}|${i.region}|primary:${i.id}`,
      accountId: i.accountId,
      region: i.region,
      ipAddress: i.publicIp,
      lifetime: 'EPHEMERAL',
      instanceId: i.id,
      instanceName: i.name,
      instanceState: i.state,
      isPrimaryVnic: true,
      privateIp: i.privateIp !== '—' ? i.privateIp : undefined,
      isPrimaryPrivateIp: true
    })
  }

  return rows
})

const ipGroups = computed(() =>
  groupByAccount(publicIps.value, state.groupByAccount, accountById)
)

const orderedPublicIps = computed(() => ipGroups.value.flatMap(g => g.rows))
const selectedPublicIps = computed(() =>
  orderedPublicIps.value.filter(r => selectedIpKeys.value.has(r.key))
)
const allPublicIpsSelected = computed(() =>
  publicIps.value.length > 0 && selectedPublicIps.value.length === publicIps.value.length
)
const somePublicIpsSelected = computed(() =>
  selectedPublicIps.value.length > 0 && selectedPublicIps.value.length < publicIps.value.length
)

watch(publicIps, rows => {
  if (!ipBatchMode.value) return
  const valid = new Set(rows.map(r => r.key))
  const next = new Set<string>()
  for (const k of selectedIpKeys.value) {
    if (valid.has(k)) next.add(k)
  }
  selectedIpKeys.value = next
  if (rows.length === 0) ipBatchMode.value = false
})

function toggleIpBatchMode() {
  if (ipBatchMode.value) {
    ipBatchMode.value = false
    selectedIpKeys.value = new Set()
    return
  }
  if (publicIps.value.length === 0) return
  switchingReservedRow.value = null
  ipBatchMode.value = true
  selectedIpKeys.value = new Set(publicIps.value.map(r => r.key))
}

function toggleSelectAllIps() {
  if (allPublicIpsSelected.value) {
    selectedIpKeys.value = new Set()
  } else {
    selectedIpKeys.value = new Set(publicIps.value.map(r => r.key))
  }
}

function toggleSelectIpRow(key: string) {
  const next = new Set(selectedIpKeys.value)
  if (next.has(key)) next.delete(key)
  else next.add(key)
  selectedIpKeys.value = next
}

async function copySelectedPublicIps() {
  const rows = selectedPublicIps.value
  if (rows.length === 0) return
  await copy(rows.map(r => r.ipAddress).join('\n'))
  toast({ tone: 'success', title: t.networkPage.batchCopyDone(rows.length) })
}

function scheduleBatchIpReload() {
  window.clearTimeout(batchReloadTimer)
  batchReloadTimer = window.setTimeout(() => {
    void Promise.all([props.ws.reloadIpLists(), refreshInstances()])
  }, 400)
}

function batchChangeSelectedIps() {
  const rows = [...selectedPublicIps.value]
  if (rows.length === 0 || batchChangingIp.value) return
  const reservedRows = rows.filter(r => r.lifetime === 'RESERVED' || !r.isPrimaryPrivateIp)
  const ephemeralCount = rows.length - reservedRows.length

  const run = async () => {
    batchChangingIp.value = true
    let ok = 0
    let fail = 0
    let lastErr: unknown = null
    try {
      for (const row of rows) {
        const reserved = row.lifetime === 'RESERVED' || !row.isPrimaryPrivateIp
        const isSecondaryPrivate = !row.isPrimaryPrivateIp
        try {
          const { job } = await instancesApi.changeIp(row.instanceId, {
            vnicId: row.isPrimaryVnic ? undefined : row.vnicId,
            privateIpId: isSecondaryPrivate ? row.privateIpId : undefined,
            allowReserved: reserved,
            confirm: reserved ? row.ipAddress : 'true',
            expectPublicIpId: row.publicIpId,
            expectPublicIp: row.ipAddress
          })
          ok++
          trackJob(job, {
            quiet: true,
            onSuccess: () => { scheduleBatchIpReload() }
          })
        } catch (err) {
          fail++
          lastErr = err
        }
      }
      if (ok > 0 && fail === 0) {
        toast({
          tone: 'accent',
          title: t.networkPage.batchSubmitted(ok),
          link: { label: t.common.viewJob, to: '/jobs' }
        })
      } else if (ok > 0) {
        toast({
          tone: 'warning',
          title: t.networkPage.batchSubmittedPartial(ok, fail),
          body: lastErr ? errorText(lastErr) : undefined,
          link: { label: t.common.viewJob, to: '/jobs' }
        })
      } else if (lastErr) {
        toastError(t.networkPage.batchSubmitFailed, lastErr)
      }
    } finally {
      batchChangingIp.value = false
    }
  }

  if (reservedRows.length > 0) {
    const losses = reservedRows.slice(0, 8).map(r => t.networkPage.reservedIpLoss(shownIp(r.ipAddress), r.instanceName))
    if (reservedRows.length > 8) losses.push(`… +${reservedRows.length - 8}`)
    ask({
      level: 3,
      title: t.networkPage.batchChangeTitle(rows.length),
      body: t.networkPage.batchChangeReservedBody(rows.length, reservedRows.length, ephemeralCount),
      noun: t.networkPage.batchConfirmNoun(rows.length),
      nounLabel: t.networkPage.batchConfirmLabel,
      losses,
      okLabel: t.networkPage.batchChangeIps,
      onConfirm: run
    })
    return
  }

  ask({
    level: 2,
    title: t.networkPage.batchChangeTitle(rows.length),
    body: t.networkPage.batchChangeBody(rows.length),
    okLabel: t.networkPage.batchChangeIps,
    onConfirm: run
  })
}

function ipTagInfo(row: PublicIpRow): { label: string; tone: 'sec-reserved' | 'reserved' | 'secondary' | 'ephemeral'; title?: string } {
  const reserved = row.lifetime === 'RESERVED'
  if (!row.isPrimaryPrivateIp) {
    const parts = [row.privateIp ? shownIp(row.privateIp) : '', !row.isPrimaryVnic && row.vnicName ? row.vnicName : ''].filter(Boolean)
    return {
      label: t.networkPage.ipTagSecondaryReserved,
      tone: 'sec-reserved',
      title: parts.length ? parts.join(' · ') : undefined
    }
  }
  if (!row.isPrimaryVnic) {
    return {
      label: reserved ? t.networkPage.ipTagSecondaryVnicReserved : t.networkPage.ipTagSecondaryVnic,
      tone: reserved ? 'reserved' : 'secondary',
      title: row.vnicName || undefined
    }
  }
  if (reserved) return { label: t.networkPage.ipTagReserved, tone: 'reserved' }
  return { label: t.networkPage.ipTagEphemeral, tone: 'ephemeral' }
}

function changeIp(row: PublicIpRow) {
  const reserved = row.lifetime === 'RESERVED' || !row.isPrimaryPrivateIp
  const isSecondaryPrivate = !row.isPrimaryPrivateIp
  const ipText = shownIp(row.ipAddress)
  const privText = row.privateIp ? shownIp(row.privateIp) : ''
  const title = isSecondaryPrivate
    ? t.networkPage.changeSecondaryReservedTitle(ipText)
    : reserved
      ? t.networkPage.changeReservedTitle(ipText)
      : t.networkPage.changeIpTitle(ipText)
  const body = isSecondaryPrivate
    ? t.networkPage.changeSecondaryReservedBody(row.instanceName, privText)
    : reserved
      ? t.networkPage.changeReservedBody(row.instanceName)
      : t.networkPage.changeIpBody(row.instanceName)

  const run = async () => {
    changingIpKey.value = row.key
    try {
      const { job } = await instancesApi.changeIp(row.instanceId, {
        vnicId: row.isPrimaryVnic ? undefined : row.vnicId,
        privateIpId: isSecondaryPrivate ? row.privateIpId : undefined,
        allowReserved: reserved,
        confirm: reserved ? row.ipAddress : 'true',
        expectPublicIpId: row.publicIpId,
        expectPublicIp: row.ipAddress
      })
      trackJob(job, {
        onSuccess: (finished) => {
          const res = finished.result as ChangeIpDTO | undefined
          if (res?.newIp) {
            toast({
              tone: 'success',
              title: t.networkPage.ipChangedTitle(row.instanceName),
              body: res.oldIp ? t.networkPage.ipChangedBody(shownIp(res.oldIp), shownIp(res.newIp)) : shownIp(res.newIp)
            })
          }
          void Promise.all([props.ws.reloadIpLists(), refreshInstances()])
        }
      })
    } catch (err) {
      toastError(t.networkPage.changeIpFailed, err)
    } finally {
      changingIpKey.value = ''
    }
  }

  if (reserved) {
    ask({
      level: 3,
      title,
      body,
      noun: row.ipAddress,
      nounLabel: t.networkPage.ipAddressLabel,
      losses: [t.networkPage.reservedIpLoss(ipText)],
      okLabel: t.networkPage.changeIp,
      onConfirm: run
    })
    return
  }

  ask({
    level: 2,
    title,
    body,
    okLabel: t.networkPage.changeIp,
    onConfirm: run
  })
}

function rowIpBusy(row: PublicIpRow): boolean {
  return changingIpKey.value === row.key
    || unassigningIpKey.value === row.key
    || switchingEphemeralKey.value === row.key
    || submittingSwitchReserved.value
    || batchChangingIp.value
}

function publicRowTargetLabel(row: PublicIpRow): string {
  const parts = [row.instanceName]
  if (!row.isPrimaryVnic && row.vnicName) parts.push(row.vnicName)
  if (row.privateIp) parts.push(shownIp(row.privateIp))
  return parts.join(' · ')
}

const freeReservedForSwitch = computed(() => {
  const row = switchingReservedRow.value
  if (!row) return []
  return props.ws.reservedPublicIps.value
    .filter(e =>
      e.accountId === row.accountId &&
      e.region === row.region &&
      !e.item.privateIpId &&
      !e.item.assignedEntityId &&
      (!e.item.lifecycleState || e.item.lifecycleState === 'AVAILABLE')
    )
    .map(e => e.item)
})

const freeReservedSwitchGroups = computed<SelectGroup[]>(() => [{
  label: '',
  options: freeReservedForSwitch.value.map(ip => ({
    value: ip.id,
    label: ip.displayName ? `${shownIp(ip.ipAddress)} · ${ip.displayName}` : shownIp(ip.ipAddress)
  }))
}])

function openSwitchReserved(row: PublicIpRow) {
  if (switchingReservedRow.value?.key === row.key) {
    switchingReservedRow.value = null
    return
  }
  switchingReservedRow.value = row
  switchReservedId.value = freeReservedForSwitch.value[0]?.id ?? ''
  if (!props.ws.reservedIpLoaded.value) {
    void props.ws.loadReservedIps().then(() => {
      if (switchingReservedRow.value?.key === row.key && !switchReservedId.value) {
        switchReservedId.value = freeReservedForSwitch.value[0]?.id ?? ''
      }
    })
  }
}

async function quickCreateSwitchReserved() {
  const row = switchingReservedRow.value
  if (!row) return
  quickCreatingSwitchReserved.value = true
  try {
    const created = await network.createReservedIp(row.accountId, row.region)
    toast({ tone: 'success', title: t.networkPage.createReservedDone(shownIp(created.ipAddress)) })
    props.ws.reservedPublicIps.value = [{ accountId: row.accountId, region: row.region, item: created }, ...props.ws.reservedPublicIps.value]
    switchReservedId.value = created.id
  } catch (err) {
    toastError(t.networkPage.createReservedFailed, err)
  } finally {
    quickCreatingSwitchReserved.value = false
  }
}

function submitSwitchReserved() {
  const row = switchingReservedRow.value
  const chosen = freeReservedForSwitch.value.find(ip => ip.id === switchReservedId.value)
  if (!row || !chosen) return
  const body = row.lifetime === 'RESERVED'
    ? t.networkPage.bindConfirmReserved(shownIp(row.ipAddress))
    : t.networkPage.bindConfirmEphemeral(shownIp(row.ipAddress))
  ask({
    level: 2,
    title: t.networkPage.bindConfirmTitle(shownIp(chosen.ipAddress), row.instanceName),
    body,
    okLabel: t.networkPage.confirmBind,
    onConfirm: async () => {
      submittingSwitchReserved.value = true
      try {
        const { job } = await instancesApi.bindReservedIp(row.instanceId, {
          reservedIpId: chosen.id,
          vnicId: row.isPrimaryVnic ? undefined : row.vnicId,
          privateIpId: !row.isPrimaryPrivateIp ? row.privateIpId : undefined,
          expectPublicIpId: row.publicIpId,
          expectPublicIp: row.ipAddress
        })
        switchingReservedRow.value = null
        trackJob(job, {
          onSuccess: (finished) => {
            const res = finished.result as BindReservedIpDTO | undefined
            toast({ tone: 'success', title: t.networkPage.bindDone(shownIp(res?.newIp || chosen.ipAddress), row.instanceName) })
            void Promise.all([props.ws.reloadIpLists(), refreshInstances()])
          }
        })
      } catch (err) {
        toastError(t.networkPage.bindFailed, err)
      } finally {
        submittingSwitchReserved.value = false
      }
    }
  })
}

function switchToEphemeral(row: PublicIpRow) {
  if (row.lifetime !== 'RESERVED' || !row.isPrimaryPrivateIp) return
  ask({
    level: 2,
    title: t.networkPage.switchEphemeralTitle(shownIp(row.ipAddress)),
    body: t.networkPage.switchEphemeralBody(publicRowTargetLabel(row), shownIp(row.ipAddress)),
    okLabel: t.networkPage.switchEphemeral,
    onConfirm: async () => {
      switchingEphemeralKey.value = row.key
      try {
        const { job } = await instancesApi.switchEphemeralIp(row.instanceId, {
          vnicId: row.isPrimaryVnic ? undefined : row.vnicId,
          expectPublicIpId: row.publicIpId,
          expectPublicIp: row.ipAddress
        })
        if (switchingReservedRow.value?.key === row.key) switchingReservedRow.value = null
        trackJob(job, {
          onSuccess: (finished) => {
            const res = finished.result as SwitchEphemeralIpDTO | undefined
            toast({ tone: 'success', title: t.networkPage.switchEphemeralDone(row.instanceName, shownIp(res?.newIp || '')) })
            void Promise.all([props.ws.reloadIpLists(), refreshInstances()])
          }
        })
      } catch (err) {
        toastError(t.networkPage.switchEphemeralFailed, err)
      } finally {
        switchingEphemeralKey.value = ''
      }
    }
  })
}

function unassignPublicIp(row: PublicIpRow) {
  const reserved = row.lifetime === 'RESERVED'
  const target = publicRowTargetLabel(row)
  ask({
    level: 2,
    title: reserved ? t.networkPage.unbindTitle(shownIp(row.ipAddress)) : t.networkPage.unassignEphemeralTitle(shownIp(row.ipAddress)),
    body: reserved ? t.networkPage.unbindBody(target) : t.networkPage.unassignEphemeralBody(target),
    okLabel: reserved ? t.networkPage.unbindIp : t.networkPage.releaseIp,
    onConfirm: async () => {
      unassigningIpKey.value = row.key
      try {
        const res = await instancesApi.unassignIp(row.instanceId, {
          vnicId: row.isPrimaryVnic ? undefined : row.vnicId,
          privateIpId: !row.isPrimaryPrivateIp ? row.privateIpId : undefined,
          expectPublicIpId: row.publicIpId,
          expectPublicIp: row.ipAddress
        })
        toast({
          tone: 'success',
          title: res.lifetime === 'RESERVED'
            ? t.networkPage.unbindDone(shownIp(res.oldIp))
            : t.networkPage.unassignEphemeralDone(shownIp(res.oldIp))
        })
        if (switchingReservedRow.value?.key === row.key) switchingReservedRow.value = null
        await Promise.all([props.ws.reloadIpLists(), refreshInstances()])
      } catch (err) {
        toastError(t.networkPage.unassignFailed, err)
      } finally {
        unassigningIpKey.value = ''
      }
    }
  })
}
</script>

<template>
  <SectionCard :title="t.networkPage.ipTitle" :note="t.networkPage.ipNote">
    <template #action>
      <div class="ip-batch-head">
        <template v-if="ipBatchMode">
          <span class="t-xs dim mono">{{ t.networkPage.batchSelected(selectedPublicIps.length, publicIps.length) }}</span>
          <button class="btn btn--sm" :disabled="batchChangingIp" @click="toggleSelectAllIps">
            {{ allPublicIpsSelected ? t.networkPage.deselectAll : t.networkPage.selectAll }}
          </button>
          <button class="btn btn--sm" :disabled="selectedPublicIps.length === 0" @click="copySelectedPublicIps">
            {{ t.networkPage.batchCopyIps }}
          </button>
          <button class="btn btn--sm btn--warning"
                  :disabled="selectedPublicIps.length === 0 || batchChangingIp"
                  @click="batchChangeSelectedIps">
            {{ batchChangingIp ? t.networkPage.batchChanging : t.networkPage.batchChangeIps }}
          </button>
          <button class="btn btn--sm" :disabled="batchChangingIp" @click="toggleIpBatchMode">
            {{ t.networkPage.exitBatch }}
          </button>
        </template>
        <button v-else class="btn btn--sm" :disabled="publicIps.length === 0" @click="toggleIpBatchMode">
          {{ t.networkPage.batchMode }}
        </button>
      </div>
    </template>

    <div v-if="switchingReservedRow" class="inline-form inline-form--switch">
      <div class="inline-form__head t-xs">{{ t.networkPage.switchReservedPanelTitle(publicRowTargetLabel(switchingReservedRow)) }}</div>
      <p class="inline-form__warn t-2xs">
        {{ switchingReservedRow.lifetime === 'RESERVED'
          ? t.networkPage.bindConfirmReserved(shownIp(switchingReservedRow.ipAddress))
          : t.networkPage.bindConfirmEphemeral(shownIp(switchingReservedRow.ipAddress)) }}
      </p>
      <label class="field">
        <span class="lbl">{{ t.networkPage.pickFreeReservedIp }}</span>
        <SelectMenu v-if="freeReservedForSwitch.length > 0" v-model="switchReservedId"
                    :groups="freeReservedSwitchGroups" :aria-label="t.networkPage.pickFreeReservedIp" />
        <span v-else class="t-xs dim">{{ t.networkPage.noFreeReservedInRegion }}</span>
      </label>
      <button class="btn btn--sm" :disabled="quickCreatingSwitchReserved" @click="quickCreateSwitchReserved">
        {{ quickCreatingSwitchReserved ? t.networkPage.creatingReserved : t.networkPage.quickCreateReserved }}
      </button>
      <div class="inline-form__actions">
        <button class="btn btn--sm btn--primary" :disabled="submittingSwitchReserved || !switchReservedId" @click="submitSwitchReserved">
          {{ t.networkPage.confirmBind }}
        </button>
        <button class="btn btn--sm" @click="switchingReservedRow = null">{{ t.common.cancel }}</button>
      </div>
    </div>

    <SkeletonRows v-if="ws.publicIpsLoading.value && !ws.publicIpLoaded.value" :rows="2" />
    <EmptyState v-else-if="publicIps.length === 0" :title="t.networkPage.noIps" />
    <template v-else-if="!isMobile">
      <div class="head" :class="ipBatchMode ? 'cols-ip cols-ip--batch' : 'cols-ip'">
        <label v-if="ipBatchMode" class="ip-check">
          <input type="checkbox" :checked="allPublicIpsSelected" :indeterminate="somePublicIpsSelected"
                 :aria-label="t.networkPage.selectAll" @change="toggleSelectAllIps" />
        </label>
        <span>IP</span>
        <span>{{ t.networkPage.colType }}</span>
        <span>{{ t.networkPage.colAccount }}</span>
        <span>{{ t.networkPage.colRegion }}</span>
        <span>{{ t.networkPage.colBoundInstance }}</span>
        <span>{{ t.networkPage.colState }}</span>
        <span />
      </div>
      <template v-for="g in ipGroups" :key="g.key">
        <AccountGroupRow v-if="g.account" :account="g.account" :count="g.rows.length" unit="publicIp" />
        <div v-for="r in g.rows" :key="r.key" class="row"
             :class="[ipBatchMode ? 'cols-ip cols-ip--batch' : 'cols-ip', { 'is-selected': ipBatchMode && selectedIpKeys.has(r.key) }]">
          <span class="acct-bar" :style="{ background: acctColor(accountById(r.accountId).colorIndex) }" />
          <span v-if="ipBatchMode && selectedIpKeys.has(r.key)" class="sel-bar" />
          <label v-if="ipBatchMode" class="ip-check">
            <input type="checkbox" :checked="selectedIpKeys.has(r.key)"
                   :aria-label="t.networkPage.selectIp(shownIp(r.ipAddress))"
                   @change="toggleSelectIpRow(r.key)" />
          </label>
          <span class="mono t-xs"><MaskedText :value="r.ipAddress" kind="ip" copyable /></span>
          <span class="ip-tag-cell">
            <span class="ip-tag t-2xs" :class="`ip-tag--${ipTagInfo(r).tone}`" :title="ipTagInfo(r).title">
              {{ ipTagInfo(r).label }}
            </span>
          </span>
          <AccountChip :account="accountById(r.accountId)" />
          <span class="mono t-xs dim">{{ r.region }}</span>
          <span class="t-xs" :title="!r.isPrimaryPrivateIp && r.privateIp ? `${r.instanceName} · ${shownIp(r.privateIp)}` : r.instanceName">
            {{ r.instanceName }}<span v-if="!r.isPrimaryPrivateIp && r.privateIp" class="mono dim"> · <MaskedText :value="r.privateIp" kind="ip" /></span>
          </span>
          <span class="t-xs" :style="{ color: r.instanceState === 'STOPPED' ? 'var(--warning)' : 'var(--text-secondary)' }">
            {{ r.instanceState === 'STOPPED' ? t.networkPage.instanceStopped : t.networkPage.bound }}
          </span>
          <span class="ip-acts">
            <button v-if="r.lifetime !== 'RESERVED'" class="btn btn--sm" :disabled="rowIpBusy(r)" :title="t.networkPage.switchReservedHint" @click="openSwitchReserved(r)">
              {{ t.networkPage.switchReserved }}
            </button>
            <button v-if="r.lifetime === 'RESERVED' && r.isPrimaryPrivateIp" class="btn btn--sm"
                    :disabled="rowIpBusy(r)" :title="t.networkPage.switchEphemeralHint" @click="switchToEphemeral(r)">
              {{ t.networkPage.switchEphemeral }}
            </button>
            <button class="btn btn--sm btn--warning" :disabled="rowIpBusy(r)" @click="changeIp(r)">
              {{ t.networkPage.change }}
            </button>
            <button class="btn btn--sm" :class="{ 'btn--warning': r.lifetime !== 'RESERVED' }"
                    :disabled="rowIpBusy(r)"
                    :title="r.lifetime === 'RESERVED' ? t.networkPage.unassignReservedHint : t.networkPage.unassignEphemeralHint"
                    @click="unassignPublicIp(r)">
              {{ r.lifetime === 'RESERVED' ? t.networkPage.unbindIp : t.networkPage.releaseIp }}
            </button>
          </span>
        </div>
      </template>
    </template>
    <template v-else>
      <template v-for="g in ipGroups" :key="g.key">
        <AccountGroupRow v-if="g.account" :account="g.account" :count="g.rows.length" unit="publicIp" />
        <div v-for="r in g.rows" :key="r.key" class="m-ip"
             :class="{ 'is-selected': ipBatchMode && selectedIpKeys.has(r.key) }">
          <span class="acct-bar" :style="{ background: acctColor(accountById(r.accountId).colorIndex) }" />
          <span v-if="ipBatchMode && selectedIpKeys.has(r.key)" class="sel-bar" />
          <div class="m-ip__top">
            <label v-if="ipBatchMode" class="ip-check m-ip__check">
              <input type="checkbox" :checked="selectedIpKeys.has(r.key)"
                     :aria-label="t.networkPage.selectIp(shownIp(r.ipAddress))"
                     @change="toggleSelectIpRow(r.key)" />
            </label>
            <span class="mono t-sm m-ip__addr"><MaskedText :value="r.ipAddress" kind="ip" copyable /></span>
            <span class="ip-tag t-2xs" :class="`ip-tag--${ipTagInfo(r).tone}`">{{ ipTagInfo(r).label }}</span>
          </div>
          <div class="m-ip__meta">
            <AccountChip :account="accountById(r.accountId)" />
            <span class="mono t-2xs dim">{{ r.region }}</span>
            <span class="t-2xs m-ip__state" :style="{ color: r.instanceState === 'STOPPED' ? 'var(--warning)' : 'var(--text-secondary)' }">
              {{ r.instanceState === 'STOPPED' ? t.networkPage.instanceStopped : t.networkPage.bound }}
            </span>
          </div>
          <div class="m-ip__target t-xs">
            <span>{{ r.instanceName }}</span>
            <span v-if="!r.isPrimaryPrivateIp && r.privateIp" class="mono dim"> · <MaskedText :value="r.privateIp" kind="ip" /></span>
          </div>
          <div class="m-ip__acts">
            <button v-if="r.lifetime !== 'RESERVED'" class="btn btn--sm" :disabled="rowIpBusy(r)" @click="openSwitchReserved(r)">
              {{ t.networkPage.switchReserved }}
            </button>
            <button v-if="r.lifetime === 'RESERVED' && r.isPrimaryPrivateIp" class="btn btn--sm"
                    :disabled="rowIpBusy(r)" @click="switchToEphemeral(r)">
              {{ t.networkPage.switchEphemeral }}
            </button>
            <button class="btn btn--sm btn--warning" :disabled="rowIpBusy(r)" @click="changeIp(r)">
              {{ t.networkPage.change }}
            </button>
            <button class="btn btn--sm" :class="{ 'btn--warning': r.lifetime !== 'RESERVED' }"
                    :disabled="rowIpBusy(r)" @click="unassignPublicIp(r)">
              {{ r.lifetime === 'RESERVED' ? t.networkPage.unbindIp : t.networkPage.releaseIp }}
            </button>
          </div>
        </div>
      </template>
    </template>
  </SectionCard>
</template>

<style scoped src="./network.css"></style>
<style scoped>
.ip-batch-head { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
.ip-check { display: inline-flex; align-items: center; justify-content: center; cursor: pointer; }
.ip-check input { width: 14px; height: 14px; accent-color: var(--accent); cursor: pointer; }
</style>
