<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { fmtDateTime, t } from '@/i18n'
import { useStore } from '@/store'
import { ipv6LeaseHint } from '@/lib/adapt'
import { mask } from '@/lib/mask'
import { instances as instancesApi, network } from '@/api'
import type * as D from '@/api/types'
import type { KvItem } from '@/types'
import SectionCard from '@/components/SectionCard.vue'
import KeyValueList from '@/components/KeyValueList.vue'
import MaskedText from '@/components/MaskedText.vue'
import CheckList from '@/components/CheckList.vue'
import SelectMenu from '@/components/SelectMenu.vue'
import SwitchRow from '@/components/SwitchRow.vue'
import SkeletonRows from '@/components/SkeletonRows.vue'
import type { InstanceDetailWorkspace } from './useInstanceDetail'

const props = defineProps<{ ctx: InstanceDetailWorkspace }>()
const { state, ask, toast, toastError, trackJob, refreshInstances } = useStore()

const removingIpv6 = ref('')
const addingIpv6Vnic = ref('')
const changingIpKey = ref('')

const shortDate = (d: Date) =>
  `${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`

function ipv6Items(v: D.VnicInfoDTO): KvItem[] {
  const ipv6 = v.ipv6
  if (!ipv6?.length) return [{ k: 'IPv6', v: t.instDrawer.notEnabled, tone: 'var(--text-secondary)' }]
  const created = new Map((v.ipv6Info ?? []).map(e => [e.address, e.timeCreated]))
  return ipv6.map((ip, n) => {
    const at = created.get(ip)
    const date = at ? new Date(at) : null
    const base = ipv6.length > 1 ? `IPv6 #${n + 1}` : 'IPv6'
    return {
      k: date ? `${base} · ${shortDate(date)}` : base,
      title: date ? t.instDrawer.createdAt(fmtDateTime(date)) : undefined,
      v: ip,
      mono: true,
      copyable: true,
      secret: 'ip' as const,
      action: {
        label: removingIpv6.value === ip ? t.instDrawer.removing : t.instDrawer.remove,
        tone: 'warning' as const,
        disabled: props.ctx.locked.value || !!removingIpv6.value,
        onClick: () => removeIpv6(ip, v.isPrimary)
      }
    }
  })
}

function vnicItems(v: D.VnicInfoDTO): KvItem[] {
  return [
    ...ipv6Items(v),
    { k: 'VCN', v: v.vcnName || '—', mono: true },
    { k: t.instDrawer.subnet, v: v.subnetName || '—', mono: true },
    { k: 'MAC', v: v.macAddress || '—', mono: true }
  ]
}

function removeIpv6(address: string, primary: boolean) {
  const i = props.ctx.inst.value
  if (!i) return
  const shown = state.privacyMode ? mask(address, 'ip') : address
  ask({
    level: 2,
    title: t.instDrawer.removeV6Title(i.name),
    body: t.instDrawer.removeV6Body(shown),
    okLabel: t.instDrawer.removeV6,
    onConfirm: async () => {
      removingIpv6.value = address
      try {
        const { job } = await instancesApi.removeIpv6(i.id, address)
        const id = i.id
        const hint = ipv6LeaseHint(i.osFamily, false, primary)
        trackJob(job, {
          onSuccess: done => {
            toast(
              { tone: 'success', title: done.summary || t.instDrawer.v6Removed, body: hint.note, command: hint.command },
              hint.command ? 0 : 10000
            )
            if (props.ctx.getId() === id) void props.ctx.loadDetail()
          }
        })
      } catch (err) {
        toastError(t.instDrawer.removeV6Failed, err)
      } finally {
        removingIpv6.value = ''
      }
    }
  })
}

function addIpv6(v: D.VnicInfoDTO) {
  const i = props.ctx.inst.value
  if (!i) return
  const first = !v.ipv6?.length
  const where = v.isPrimary ? t.instDrawer.primaryVnic : t.instDrawer.secondaryVnic(v.displayName || '')
  ask({
    level: 2,
    title: t.instDrawer.addV6Title(i.name, where),
    body: first ? t.instDrawer.addV6First : t.instDrawer.addV6More(v.ipv6?.length ?? 0),
    okLabel: t.instDrawer.addV6,
    onConfirm: async () => {
      addingIpv6Vnic.value = v.vnicId
      try {
        const { job } = await instancesApi.addIpv6(i.id, v.vnicId)
        const id = i.id
        const name = i.name
        const hint = ipv6LeaseHint(i.osFamily, true, v.isPrimary)
        trackJob(job, {
          onSuccess: done => {
            const result = done.result as D.EnableIpv6DTO | undefined
            const shownAddr = result?.address && state.privacyMode ? mask(result.address, 'ip') : result?.address
            toast({
              tone: 'success',
              title: t.instDrawer.v6Assigned(name),
              body: [shownAddr, ...(result?.steps ?? []), hint.note].filter(Boolean).join('\n'),
              command: hint.command
            }, 0)
            if (props.ctx.getId() === id) void props.ctx.loadDetail()
          }
        })
      } catch (err) {
        toastError(t.instDrawer.addV6Failed, err)
      } finally {
        addingIpv6Vnic.value = ''
      }
    }
  })
}

function changeIp(v: D.VnicInfoDTO) {
  const i = props.ctx.inst.value
  if (!i || v.publicIpUnknown) return
  const assign = !v.publicIp
  const reserved = !assign && v.publicIpType === 'RESERVED'
  const where = v.isPrimary ? t.instDrawer.primaryVnic : t.instDrawer.secondaryVnic(v.displayName || '')
  const ip = v.publicIp && state.privacyMode ? mask(v.publicIp, 'ip') : v.publicIp
  const run = async () => {
    changingIpKey.value = v.vnicId
    try {
      const { job } = await instancesApi.changeIp(i.id, {
        vnicId: v.isPrimary ? undefined : v.vnicId,
        allowReserved: reserved,
        confirm: reserved ? v.publicIp : 'true',
        expectPublicIpId: v.publicIpId ?? '',
        expectPublicIp: v.publicIp || ''
      })
      const id = i.id
      trackJob(job, { onSuccess: () => { if (props.ctx.getId() === id) void props.ctx.loadDetail() } })
    } catch (err) {
      toastError(assign ? t.instDrawer.assignIpFailed : t.instDrawer.changeIpFailed, err)
    } finally {
      changingIpKey.value = ''
    }
  }
  if (reserved) {
    ask({
      level: 3,
      title: t.instDrawer.changeIpTitle(i.name, where),
      body: t.instDrawer.changeReservedIpBody(ip),
      noun: v.publicIp,
      nounLabel: t.instDrawer.reservedIpAddressLabel,
      losses: [t.instDrawer.reservedIpLoss(ip)],
      okLabel: t.instDrawer.changeIp,
      onConfirm: run
    })
    return
  }
  ask({
    level: 2,
    title: assign ? t.instDrawer.assignIpTitle(i.name, where) : t.instDrawer.changeIpTitle(i.name, where),
    body: assign ? t.instDrawer.assignIpBody : t.instDrawer.changeIpBody(ip),
    okLabel: assign ? t.instDrawer.assignIp : t.instDrawer.changeIp,
    onConfirm: run
  })
}

function changeSecondaryIp(v: D.VnicInfoDTO, sip: D.SecondaryIPInfoDTO) {
  const i = props.ctx.inst.value
  if (!i || sip.publicIpUnknown) return
  const assign = !sip.publicIp
  const privShown = state.privacyMode ? mask(sip.privateIp, 'ip') : sip.privateIp
  const pubShown = sip.publicIp && state.privacyMode ? mask(sip.publicIp, 'ip') : (sip.publicIp || '')
  const where = t.instDrawer.secondaryPrivateIp(privShown)
  const run = async () => {
    changingIpKey.value = sip.privateIpId
    try {
      const { job } = await instancesApi.changeIp(i.id, {
        vnicId: v.isPrimary ? undefined : v.vnicId,
        privateIpId: sip.privateIpId,
        allowReserved: !assign,
        confirm: assign ? 'true' : (sip.publicIp || ''),
        expectPublicIpId: sip.publicIpId ?? '',
        expectPublicIp: sip.publicIp || ''
      })
      const id = i.id
      trackJob(job, { onSuccess: () => { if (props.ctx.getId() === id) void props.ctx.loadDetail() } })
    } catch (err) {
      toastError(assign ? t.instDrawer.assignIpFailed : t.instDrawer.changeIpFailed, err)
    } finally {
      changingIpKey.value = ''
    }
  }
  if (!assign && sip.publicIp) {
    ask({
      level: 3,
      title: t.instDrawer.changeIpTitle(i.name, where),
      body: t.instDrawer.changeReservedIpBody(pubShown),
      noun: sip.publicIp,
      nounLabel: t.instDrawer.reservedIpAddressLabel,
      losses: [t.instDrawer.reservedIpLoss(pubShown)],
      okLabel: t.instDrawer.changeIp,
      onConfirm: run
    })
    return
  }
  ask({
    level: 2,
    title: t.instDrawer.assignIpTitle(i.name, where),
    body: t.instDrawer.assignReservedIpBody(privShown),
    okLabel: t.instDrawer.assignReservedIp,
    onConfirm: run
  })
}

const ipButtonTitle = (v: D.VnicInfoDTO) =>
  v.publicIpType === 'RESERVED' ? t.instDrawer.changeReservedIpHint
    : v.publicIp ? t.instDrawer.changeIpHint : t.instDrawer.assignIpHint

const secondaryIpButtonTitle = (sip: D.SecondaryIPInfoDTO) =>
  sip.publicIp ? t.instDrawer.changeReservedIpHint : t.instDrawer.assignReservedIpHint

interface BindSlotTarget {
  key: string
  vnicId: string
  isPrimaryVnic: boolean
  privateIpId?: string
  where: string
  currentIp: string
  currentPublicIpId: string
  currentType: string
}

const bindTarget = ref<BindSlotTarget | null>(null)
const freeReservedIps = ref<D.PublicIpDTO[]>([])
const freeReservedLoading = ref(false)
const selectedReservedId = ref('')
const quickCreatingReserved = ref(false)
const bindingReserved = ref(false)
const switchingEphemeralKey = ref('')
const unassigningKey = ref('')
const addingPrivateVnicId = ref('')
const creatingPrivateIp = ref(false)
const deletingPrivateIpKey = ref('')
const privateIpForm = reactive({ displayName: '', ipAddress: '' })

const ipBusy = computed(() =>
  !!changingIpKey.value || !!switchingEphemeralKey.value || !!unassigningKey.value ||
  bindingReserved.value || creatingPrivateIp.value || !!deletingPrivateIpKey.value || props.ctx.locked.value
)

const freeReservedGroups = computed(() => [{
  label: '',
  options: freeReservedIps.value.map(ip => ({
    value: ip.id,
    label: ip.displayName ? `${props.ctx.shownIp(ip.ipAddress)} · ${ip.displayName}` : props.ctx.shownIp(ip.ipAddress)
  }))
}])

async function loadFreeReservedIps() {
  const i = props.ctx.inst.value
  if (!i) return
  freeReservedLoading.value = true
  try {
    const { publicIps } = await network.publicIps(i.accountId, i.region, 'RESERVED')
    freeReservedIps.value = publicIps.filter(ip =>
      !ip.privateIpId && !ip.assignedEntityId && (!ip.lifecycleState || ip.lifecycleState === 'AVAILABLE')
    )
    if (!freeReservedIps.value.some(ip => ip.id === selectedReservedId.value)) {
      selectedReservedId.value = freeReservedIps.value[0]?.id ?? ''
    }
  } catch (err) {
    toastError(t.instDrawer.bindReservedFailed, err)
  } finally {
    freeReservedLoading.value = false
  }
}

function openBindReserved(v: D.VnicInfoDTO, sip?: D.SecondaryIPInfoDTO) {
  if (sip ? sip.publicIpUnknown : v.publicIpUnknown) return
  const key = sip ? sip.privateIpId : v.vnicId
  if (bindTarget.value?.key === key) {
    bindTarget.value = null
    return
  }
  const privRaw = sip ? sip.privateIp : v.privateIp
  const privShown = privRaw && state.privacyMode ? mask(privRaw, 'ip') : privRaw
  const where = sip
    ? t.instDrawer.secondaryPrivateIp(privShown)
    : (v.isPrimary ? t.instDrawer.primaryVnic : t.instDrawer.secondaryVnic(v.displayName || ''))
  const currentIp = sip ? (sip.publicIp || '') : (v.publicIp || '')
  const currentPublicIpId = sip ? (sip.publicIpId || '') : (v.publicIpId || '')
  const currentType = sip
    ? (sip.publicIpType || (currentIp ? 'RESERVED' : ''))
    : (v.publicIpType || (currentIp ? 'EPHEMERAL' : ''))
  bindTarget.value = {
    key,
    vnicId: v.vnicId,
    isPrimaryVnic: v.isPrimary,
    privateIpId: sip?.privateIpId,
    where,
    currentIp,
    currentPublicIpId,
    currentType
  }
  selectedReservedId.value = ''
  void loadFreeReservedIps()
}

async function quickCreateReserved() {
  const i = props.ctx.inst.value
  if (!i) return
  quickCreatingReserved.value = true
  try {
    const created = await network.createReservedIp(i.accountId, i.region)
    toast({ tone: 'success', title: t.instDrawer.reservedCreated(props.ctx.shownIp(created.ipAddress)) })
    freeReservedIps.value = [created, ...freeReservedIps.value]
    selectedReservedId.value = created.id
  } catch (err) {
    toastError(t.instDrawer.createReservedFailed, err)
  } finally {
    quickCreatingReserved.value = false
  }
}

function submitBindReserved() {
  const i = props.ctx.inst.value
  const target = bindTarget.value
  const chosen = freeReservedIps.value.find(ip => ip.id === selectedReservedId.value)
  if (!i || !target || !chosen) return
  const newIpShown = state.privacyMode ? mask(chosen.ipAddress, 'ip') : chosen.ipAddress
  const curIpShown = target.currentIp && state.privacyMode ? mask(target.currentIp, 'ip') : target.currentIp
  const body = !target.currentIp
    ? t.instDrawer.bindReservedConfirmEmpty(newIpShown)
    : target.currentType === 'RESERVED'
      ? t.instDrawer.bindWillUnbindReserved(curIpShown)
      : t.instDrawer.bindWillReleaseEphemeral(curIpShown)

  ask({
    level: 2,
    title: t.instDrawer.bindReservedConfirmTitle(i.name, target.where, newIpShown),
    body,
    okLabel: t.instDrawer.confirmBind,
    onConfirm: async () => {
      bindingReserved.value = true
      try {
        const { job } = await instancesApi.bindReservedIp(i.id, {
          reservedIpId: chosen.id,
          vnicId: target.isPrimaryVnic ? undefined : target.vnicId,
          privateIpId: target.privateIpId,
          expectPublicIpId: target.currentPublicIpId,
          expectPublicIp: target.currentIp
        })
        bindTarget.value = null
        const id = i.id
        trackJob(job, {
          onSuccess: finished => {
            const res = finished.result as D.BindReservedIpDTO | undefined
            toast({ tone: 'success', title: t.instDrawer.bindReservedDone(props.ctx.shownIp(res?.newIp || chosen.ipAddress)) })
            if (props.ctx.getId() === id) void props.ctx.loadDetail()
          }
        })
      } catch (err) {
        toastError(t.instDrawer.bindReservedFailed, err)
      } finally {
        bindingReserved.value = false
      }
    }
  })
}

function unassignPublicIp(v: D.VnicInfoDTO, sip?: D.SecondaryIPInfoDTO) {
  const i = props.ctx.inst.value
  if (!i || (sip ? sip.publicIpUnknown : v.publicIpUnknown)) return
  const currentIp = sip ? (sip.publicIp || '') : (v.publicIp || '')
  if (!currentIp) return
  const currentPublicIpId = sip ? (sip.publicIpId || '') : (v.publicIpId || '')
  const reserved = sip ? (sip.publicIpType !== 'EPHEMERAL') : (v.publicIpType === 'RESERVED')
  const key = sip ? sip.privateIpId : v.vnicId
  const privRaw = sip ? sip.privateIp : v.privateIp
  const privShown = privRaw && state.privacyMode ? mask(privRaw, 'ip') : privRaw
  const where = sip
    ? t.instDrawer.secondaryPrivateIp(privShown)
    : (v.isPrimary ? t.instDrawer.primaryVnic : t.instDrawer.secondaryVnic(v.displayName || ''))
  const ipShown = state.privacyMode ? mask(currentIp, 'ip') : currentIp

  ask({
    level: 2,
    title: reserved ? t.instDrawer.unbindTitle(i.name, where) : t.instDrawer.unassignTitle(i.name, where),
    body: reserved ? t.instDrawer.unbindReservedBody(ipShown) : t.instDrawer.unassignEphemeralBody(ipShown),
    okLabel: reserved ? t.instDrawer.unbindIp : t.instDrawer.unassignIp,
    onConfirm: async () => {
      unassigningKey.value = key
      try {
        const res = await instancesApi.unassignIp(i.id, {
          vnicId: v.isPrimary ? undefined : v.vnicId,
          privateIpId: sip?.privateIpId,
          expectPublicIpId: currentPublicIpId || undefined,
          expectPublicIp: currentIp
        })
        toast({
          tone: 'success',
          title: res.lifetime === 'RESERVED'
            ? t.instDrawer.unbindDone(props.ctx.shownIp(res.oldIp))
            : t.instDrawer.unassignDone(props.ctx.shownIp(res.oldIp))
        })
        if (bindTarget.value?.key === key) bindTarget.value = null
        await Promise.all([props.ctx.loadDetail(), refreshInstances()])
      } catch (err) {
        toastError(t.instDrawer.unassignFailed, err)
      } finally {
        unassigningKey.value = ''
      }
    }
  })
}

function toggleAddPrivateIp(v: D.VnicInfoDTO) {
  if (addingPrivateVnicId.value === v.vnicId) {
    addingPrivateVnicId.value = ''
    return
  }
  addingPrivateVnicId.value = v.vnicId
  privateIpForm.displayName = ''
  privateIpForm.ipAddress = ''
}

async function submitCreatePrivateIp(v: D.VnicInfoDTO) {
  const i = props.ctx.inst.value
  if (!i) return
  creatingPrivateIp.value = true
  try {
    const res = await instancesApi.createPrivateIp(i.id, v.vnicId, {
      displayName: privateIpForm.displayName.trim() || undefined,
      ipAddress: privateIpForm.ipAddress.trim() || undefined
    })
    toast({ tone: 'success', title: t.instDrawer.createSecondaryIpDone(props.ctx.shownIp(res.privateIp)) })
    addingPrivateVnicId.value = ''
    await Promise.all([props.ctx.loadDetail(), refreshInstances()])
  } catch (err) {
    toastError(t.instDrawer.createSecondaryIpFailed, err)
  } finally {
    creatingPrivateIp.value = false
  }
}

function deleteSecondaryPrivateIp(v: D.VnicInfoDTO, sip: D.SecondaryIPInfoDTO) {
  const i = props.ctx.inst.value
  if (!i) return
  const privShown = props.ctx.shownIp(sip.privateIp)
  const pubShown = sip.publicIp ? props.ctx.shownIp(sip.publicIp) : ''
  ask({
    level: 2,
    title: t.instDrawer.deleteSecondaryIpTitle(i.name, privShown),
    body: pubShown
      ? t.instDrawer.deleteSecondaryIpBoundBody(privShown, pubShown)
      : t.instDrawer.deleteSecondaryIpBody(privShown),
    okLabel: t.instDrawer.deleteSecondaryIp,
    onConfirm: async () => {
      deletingPrivateIpKey.value = sip.privateIpId
      try {
        const res = await instancesApi.deletePrivateIp(i.id, v.vnicId, sip.privateIpId)
        toast({
          tone: 'success',
          title: res.unboundPublicIp
            ? t.instDrawer.deleteSecondaryIpBoundDone(props.ctx.shownIp(res.privateIp), props.ctx.shownIp(res.unboundPublicIp))
            : t.instDrawer.deleteSecondaryIpDone(props.ctx.shownIp(res.privateIp))
        })
        if (bindTarget.value?.key === sip.privateIpId) bindTarget.value = null
        await Promise.all([props.ctx.loadDetail(), refreshInstances()])
      } catch (err) {
        toastError(t.instDrawer.deleteSecondaryIpFailed, err)
      } finally {
        deletingPrivateIpKey.value = ''
      }
    }
  })
}

function switchToEphemeral(v: D.VnicInfoDTO) {
  const i = props.ctx.inst.value
  if (!i || v.publicIpUnknown || !v.publicIp || v.publicIpType !== 'RESERVED') return
  const where = v.isPrimary ? t.instDrawer.primaryVnic : t.instDrawer.secondaryVnic(v.displayName || '')
  const ipShown = state.privacyMode ? mask(v.publicIp, 'ip') : v.publicIp

  ask({
    level: 2,
    title: t.instDrawer.switchEphemeralTitle(i.name, where),
    body: t.instDrawer.switchEphemeralBody(ipShown),
    okLabel: t.instDrawer.switchEphemeralIp,
    onConfirm: async () => {
      switchingEphemeralKey.value = v.vnicId
      try {
        const { job } = await instancesApi.switchEphemeralIp(i.id, {
          vnicId: v.isPrimary ? undefined : v.vnicId,
          expectPublicIpId: v.publicIpId || undefined,
          expectPublicIp: v.publicIp
        })
        if (bindTarget.value?.key === v.vnicId) bindTarget.value = null
        const id = i.id
        trackJob(job, {
          onSuccess: finished => {
            const res = finished.result as D.SwitchEphemeralIpDTO | undefined
            toast({ tone: 'success', title: t.instDrawer.switchEphemeralDone(props.ctx.shownIp(res?.newIp || '')) })
            if (props.ctx.getId() === id) void props.ctx.loadDetail()
          }
        })
      } catch (err) {
        toastError(t.instDrawer.switchEphemeralFailed, err)
      } finally {
        switchingEphemeralKey.value = ''
      }
    }
  })
}

const vnicCount = computed(() => props.ctx.detail.value?.vnics?.length ?? 0)
const maxVnics = computed(() => props.ctx.detail.value?.maxVnics ?? 0)
const vnicFull = computed(() => maxVnics.value > 0 && vnicCount.value >= maxVnics.value)

const addingVnic = ref(false)
const attachingVnic = ref(false)
const vnicSubnets = ref<D.SubnetDTO[]>([])
const vnicSubnetsLoading = ref(false)
const vnicForm = reactive({ subnetId: '', name: '', publicIp: true, ipv6: false })

const vnicSubnet = computed(() => vnicSubnets.value.find(s => s.id === vnicForm.subnetId))
const vnicSubnetGroups = computed(() => [{
  label: '',
  options: vnicSubnets.value.map(sn => ({
    value: sn.id,
    label: `${sn.displayName} · ${sn.cidrBlock}${sn.prohibitPublicIpOnVnic ? t.instDrawer.noPublicIpTag : ''}`
  }))
}])
watch(vnicSubnet, sn => { if (sn?.prohibitPublicIpOnVnic) vnicForm.publicIp = false })

async function openAddVnic() {
  const i = props.ctx.inst.value
  if (!i) return
  addingVnic.value = true
  Object.assign(vnicForm, { subnetId: props.ctx.primaryVnic.value?.subnetId ?? '', name: '', publicIp: true, ipv6: false })
  vnicSubnetsLoading.value = true
  try {
    const { subnets } = await network.subnets(i.accountId, i.region)
    const ad = props.ctx.detail.value?.instance.availabilityDomain ?? ''
    vnicSubnets.value = subnets.filter(sn =>
      sn.lifecycleState === 'AVAILABLE' && (!sn.availabilityDomain || sn.availabilityDomain === ad)
    )
    if (!vnicSubnets.value.some(sn => sn.id === vnicForm.subnetId)) {
      vnicForm.subnetId = vnicSubnets.value[0]?.id ?? ''
    }
  } catch (err) {
    toastError(t.instDrawer.subnetsFailed, err)
  } finally {
    vnicSubnetsLoading.value = false
  }
}

async function submitVnic() {
  const i = props.ctx.inst.value
  if (!i || !vnicForm.subnetId) return
  attachingVnic.value = true
  try {
    const { job } = await instancesApi.attachVnic(i.id, {
      subnetId: vnicForm.subnetId,
      displayName: vnicForm.name.trim() || undefined,
      assignPublicIp: vnicForm.publicIp,
      assignIpv6: vnicForm.ipv6
    })
    addingVnic.value = false
    trackJob(job)
  } catch (err) {
    toastError(t.instDrawer.addVnicFailed, err)
  } finally {
    attachingVnic.value = false
  }
}

function detachVnic(v: D.VnicInfoDTO) {
  const i = props.ctx.inst.value
  if (!i) return
  const name = v.displayName || t.instDrawer.unnamedVnic
  const ip = v.publicIp && state.privacyMode ? mask(v.publicIp, 'ip') : v.publicIp
  ask({
    level: 2,
    title: t.instDrawer.detachVnicTitle(name),
    body: (ip ? t.instDrawer.detachVnicIp(ip) : '') + t.instDrawer.detachVnicBody,
    okLabel: t.instDrawer.detach,
    onConfirm: async () => {
      try {
        const { job } = await instancesApi.detachVnic(i.id, v.attachmentId)
        trackJob(job)
      } catch (err) {
        toastError(t.instDrawer.detachVnicFailed, err)
      }
    }
  })
}
</script>

<template>
  <div class="tab-stack">
    <SkeletonRows v-if="ctx.detailLoading.value" :rows="4" />
    <template v-else>
      <SectionCard v-for="v in ctx.orderedVnics.value" :key="v.vnicId" class="vnic-card"
                   :title="v.isPrimary ? t.instDrawer.primaryCard(v.displayName || t.common.unnamed) : t.instDrawer.secondaryCard(v.displayName || t.common.unnamed)"
                   :note="`nic ${v.nicIndex}`">
        <template #action>
          <span class="card-actions">
            <button class="btn btn--sm" :disabled="ipBusy" @click="toggleAddPrivateIp(v)">
              {{ t.instDrawer.addSecondaryIp }}
            </button>
            <button class="btn btn--sm" :disabled="!!addingIpv6Vnic || ctx.locked.value" @click="addIpv6(v)">
              {{ addingIpv6Vnic === v.vnicId ? t.instDrawer.adding : v.ipv6?.length ? t.instDrawer.addV6 : (v.isPrimary ? t.instDrawer.enableV6 : t.instDrawer.addV6) }}
            </button>
            <button v-if="!v.isPrimary" class="btn btn--sm" :disabled="ctx.locked.value" @click="detachVnic(v)">{{ t.instDrawer.detach }}</button>
          </span>
        </template>

        <div v-if="addingPrivateVnicId === v.vnicId" class="priv-form">
          <div class="bind-box__head t-xs">{{ t.instDrawer.addSecondaryIpTitle }}</div>
          <div class="priv-form__grid">
            <div class="field">
              <label class="t-2xs muted">{{ t.instDrawer.secondaryIpName }}</label>
              <input v-model="privateIpForm.displayName" class="input mono" maxlength="255"
                     :placeholder="t.instDrawer.secondaryIpNamePlaceholder" />
            </div>
            <div class="field">
              <label class="t-2xs muted">{{ t.instDrawer.secondaryIpAddr }}</label>
              <input v-model="privateIpForm.ipAddress" class="input mono" maxlength="32"
                     :placeholder="t.instDrawer.secondaryIpAddrPlaceholder" />
            </div>
          </div>
          <p class="t-2xs muted priv-form__hint">{{ t.instDrawer.secondaryIpCreateHint }}</p>
          <div class="bind-box__acts">
            <button class="btn btn--sm btn--primary" :disabled="creatingPrivateIp" @click="submitCreatePrivateIp(v)">
              {{ creatingPrivateIp ? t.instDrawer.adding : t.instDrawer.add }}
            </button>
            <button class="btn btn--sm" :disabled="creatingPrivateIp" @click="addingPrivateVnicId = ''">{{ t.common.cancel }}</button>
          </div>
        </div>

        <div class="ip-group">
          <div class="ip-group__head t-xs">{{ t.instDrawer.primaryPrivateIpTitle }}</div>
          <div class="ip-slot ip-slot--primary">
            <div class="ip-slot__top">
              <div class="ip-slot__main">
                <div class="ip-slot__row">
                  <span class="ip-slot__k t-xs muted">{{ t.instDrawer.publicV4 }}</span>
                  <span class="ip-slot__v mono">
                    <span v-if="v.publicIpUnknown" class="warn-text" :title="t.instDrawer.publicIpUnknownHint">{{ t.instDrawer.publicIpUnknown }}</span>
                    <MaskedText v-else-if="v.publicIp" :value="v.publicIp" kind="ip" copyable />
                    <span v-else class="muted">{{ t.instDrawer.unassigned }}</span>
                    <span v-if="!v.publicIpUnknown && v.publicIp" class="ip-slot__tag t-2xs"
                          :class="v.publicIpType === 'RESERVED' ? 'ip-slot__tag--reserved' : 'ip-slot__tag--ephemeral'">
                      {{ v.publicIpType === 'RESERVED' ? t.instDrawer.reservedIp : t.instDrawer.ephemeralIp }}
                    </span>
                  </span>
                </div>
                <div class="ip-slot__row">
                  <span class="ip-slot__k t-xs muted">{{ t.instDrawer.privateV4 }}</span>
                  <span class="ip-slot__v mono">
                    <MaskedText v-if="v.privateIp" :value="v.privateIp" kind="ip" copyable />
                    <span v-else class="muted">—</span>
                  </span>
                </div>
              </div>
              <div class="ip-slot__acts">
                <button class="btn btn--sm" :class="{ 'btn--warning': v.publicIp }"
                        :disabled="ipBusy || !!v.publicIpUnknown"
                        :title="v.publicIpUnknown ? t.instDrawer.publicIpUnknownHint : ipButtonTitle(v)" @click="changeIp(v)">
                  {{ changingIpKey === v.vnicId ? t.instDrawer.processing : v.publicIp ? t.instDrawer.changePublicIp : t.instDrawer.assignPublicIp }}
                </button>
                <button v-if="v.publicIpType !== 'RESERVED'" class="btn btn--sm"
                        :disabled="ipBusy || !!v.publicIpUnknown"
                        :title="v.publicIpUnknown ? t.instDrawer.publicIpUnknownHint : t.instDrawer.bindReservedIpHint" @click="openBindReserved(v)">
                  {{ v.publicIp ? t.instDrawer.switchReservedIp : t.instDrawer.bindReservedIp }}
                </button>
                <button v-if="v.publicIp && v.publicIpType === 'RESERVED'" class="btn btn--sm"
                        :disabled="ipBusy || !!v.publicIpUnknown"
                        :title="v.publicIpUnknown ? t.instDrawer.publicIpUnknownHint : t.instDrawer.switchEphemeralHint" @click="switchToEphemeral(v)">
                  {{ switchingEphemeralKey === v.vnicId ? t.instDrawer.processing : t.instDrawer.switchEphemeralIp }}
                </button>
                <button v-if="v.publicIp" class="btn btn--sm" :class="{ 'btn--warning': v.publicIpType !== 'RESERVED' }"
                        :disabled="ipBusy || !!v.publicIpUnknown"
                        :title="v.publicIpUnknown ? t.instDrawer.publicIpUnknownHint : (v.publicIpType === 'RESERVED' ? t.instDrawer.unbindReservedHint : t.instDrawer.unassignEphemeralHint)"
                        @click="unassignPublicIp(v)">
                  {{ unassigningKey === v.vnicId ? t.instDrawer.processing : v.publicIpType === 'RESERVED' ? t.instDrawer.unbindIp : t.instDrawer.unassignIp }}
                </button>
              </div>
            </div>
            <div v-if="bindTarget && bindTarget.key === v.vnicId" class="bind-box">
              <div class="bind-box__head t-xs">{{ t.instDrawer.bindReservedPanelTitle(bindTarget.where) }}</div>
              <p v-if="bindTarget.currentIp" class="t-2xs warn-text">
                {{ bindTarget.currentType === 'RESERVED'
                  ? t.instDrawer.bindWillUnbindReserved(ctx.shownIp(bindTarget.currentIp))
                  : t.instDrawer.bindWillReleaseEphemeral(ctx.shownIp(bindTarget.currentIp)) }}
              </p>
              <div class="bind-box__row">
                <span v-if="freeReservedLoading" class="t-xs muted">{{ t.instDrawer.loadingReservedIps }}</span>
                <SelectMenu v-else-if="freeReservedIps.length > 0" v-model="selectedReservedId"
                            :groups="freeReservedGroups" :aria-label="t.instDrawer.pickReservedIp" />
                <span v-else class="t-xs muted">{{ t.instDrawer.noFreeReservedIps }}</span>
                <button class="btn btn--sm" :disabled="quickCreatingReserved" @click="quickCreateReserved">
                  {{ quickCreatingReserved ? t.instDrawer.creatingReserved : t.instDrawer.quickCreateReserved }}
                </button>
              </div>
              <div class="bind-box__acts">
                <button class="btn btn--sm btn--primary" :disabled="bindingReserved || !selectedReservedId" @click="submitBindReserved">
                  {{ t.instDrawer.confirmBind }}
                </button>
                <button class="btn btn--sm" @click="bindTarget = null">{{ t.common.cancel }}</button>
              </div>
            </div>
          </div>
        </div>

        <div v-if="v.secondaryIps?.length" class="ip-group ip-group--secondary">
          <div class="ip-group__head t-xs muted">{{ t.instDrawer.secondaryIpsTitle(v.secondaryIps.length) }}</div>
          <div v-for="sip in v.secondaryIps" :key="sip.privateIpId" class="ip-slot">
            <div class="ip-slot__top">
              <div class="ip-slot__main">
                <div class="ip-slot__row">
                  <span class="ip-slot__k t-xs muted">{{ t.instDrawer.publicV4 }}</span>
                  <span class="ip-slot__v mono">
                    <span v-if="sip.publicIpUnknown" class="warn-text" :title="t.instDrawer.publicIpUnknownHint">{{ t.instDrawer.publicIpUnknown }}</span>
                    <MaskedText v-else-if="sip.publicIp" :value="sip.publicIp" kind="ip" copyable />
                    <span v-else class="muted">{{ t.instDrawer.unassigned }}</span>
                    <span v-if="!sip.publicIpUnknown && sip.publicIp" class="ip-slot__tag t-2xs"
                          :class="sip.publicIpType === 'RESERVED' ? 'ip-slot__tag--reserved' : 'ip-slot__tag--ephemeral'">
                      {{ sip.publicIpType === 'RESERVED' ? t.instDrawer.reservedIp : t.instDrawer.ephemeralIp }}
                    </span>
                  </span>
                </div>
                <div class="ip-slot__row">
                  <span class="ip-slot__k t-xs muted">{{ t.instDrawer.privateV4 }}</span>
                  <span class="ip-slot__v mono">
                    <MaskedText :value="sip.privateIp" kind="ip" copyable />
                    <span v-if="sip.displayName" class="ip-slot__name t-xs muted">{{ sip.displayName }}</span>
                  </span>
                </div>
              </div>
              <div class="ip-slot__acts">
                <button class="btn btn--sm" :class="{ 'btn--warning': sip.publicIp }"
                        :disabled="ipBusy || !!sip.publicIpUnknown"
                        :title="sip.publicIpUnknown ? t.instDrawer.publicIpUnknownHint : secondaryIpButtonTitle(sip)"
                        @click="changeSecondaryIp(v, sip)">
                  {{ changingIpKey === sip.privateIpId ? t.instDrawer.processing : sip.publicIp ? t.instDrawer.changePublicIp : t.instDrawer.assignReservedIp }}
                </button>
                <button v-if="!sip.publicIp" class="btn btn--sm" :disabled="ipBusy || !!sip.publicIpUnknown"
                        :title="sip.publicIpUnknown ? t.instDrawer.publicIpUnknownHint : t.instDrawer.bindReservedIpHint" @click="openBindReserved(v, sip)">
                  {{ t.instDrawer.bindReservedIp }}
                </button>
                <button v-if="sip.publicIp" class="btn btn--sm"
                        :disabled="ipBusy || !!sip.publicIpUnknown"
                        :title="sip.publicIpUnknown ? t.instDrawer.publicIpUnknownHint : t.instDrawer.unbindReservedHint"
                        @click="unassignPublicIp(v, sip)">
                  {{ unassigningKey === sip.privateIpId ? t.instDrawer.processing : t.instDrawer.unbindIp }}
                </button>
                <button class="btn btn--sm btn--warning" :disabled="ipBusy"
                        :title="t.instDrawer.deleteSecondaryIpHint"
                        @click="deleteSecondaryPrivateIp(v, sip)">
                  {{ deletingPrivateIpKey === sip.privateIpId ? t.instDrawer.processing : t.instDrawer.deleteSecondaryIp }}
                </button>
              </div>
            </div>
            <div v-if="bindTarget && bindTarget.key === sip.privateIpId" class="bind-box">
              <div class="bind-box__head t-xs">{{ t.instDrawer.bindReservedPanelTitle(bindTarget.where) }}</div>
              <p v-if="bindTarget.currentIp" class="t-2xs warn-text">
                {{ bindTarget.currentType === 'RESERVED'
                  ? t.instDrawer.bindWillUnbindReserved(ctx.shownIp(bindTarget.currentIp))
                  : t.instDrawer.bindWillReleaseEphemeral(ctx.shownIp(bindTarget.currentIp)) }}
              </p>
              <div class="bind-box__row">
                <span v-if="freeReservedLoading" class="t-xs muted">{{ t.instDrawer.loadingReservedIps }}</span>
                <SelectMenu v-else-if="freeReservedIps.length > 0" v-model="selectedReservedId"
                            :groups="freeReservedGroups" :aria-label="t.instDrawer.pickReservedIp" />
                <span v-else class="t-xs muted">{{ t.instDrawer.noFreeReservedIps }}</span>
                <button class="btn btn--sm" :disabled="quickCreatingReserved" @click="quickCreateReserved">
                  {{ quickCreatingReserved ? t.instDrawer.creatingReserved : t.instDrawer.quickCreateReserved }}
                </button>
              </div>
              <div class="bind-box__acts">
                <button class="btn btn--sm btn--primary" :disabled="bindingReserved || !selectedReservedId" @click="submitBindReserved">
                  {{ t.instDrawer.confirmBind }}
                </button>
                <button class="btn btn--sm" @click="bindTarget = null">{{ t.common.cancel }}</button>
              </div>
            </div>
          </div>
        </div>

        <div class="vnic-meta">
          <KeyValueList :items="vnicItems(v)" />
        </div>
      </SectionCard>

      <SectionCard :title="t.instDrawer.addVnicTitle"
                   :note="maxVnics ? t.instDrawer.vnicUsage(vnicCount, maxVnics) : ''">
        <template #action>
          <button v-if="!addingVnic" class="btn btn--sm" :disabled="ctx.locked.value || vnicFull"
                  :title="vnicFull ? t.instDrawer.vnicLimit : ''" @click="openAddVnic()">{{ t.instDrawer.addVnic }}</button>
        </template>
        <div v-if="addingVnic" class="pad vnic-form">
          <div class="field">
            <label>{{ t.instDrawer.subnet }}</label>
            <SelectMenu v-model="vnicForm.subnetId" :groups="vnicSubnetGroups"
                        :placeholder="vnicSubnetsLoading ? t.common.loading : t.instDrawer.pickSubnet" :aria-label="t.instDrawer.vnicSubnet" />
          </div>
          <div class="field">
            <label for="vnicname">{{ t.instDrawer.vnicName }}</label>
            <input id="vnicname" v-model="vnicForm.name" class="input mono" maxlength="255"
                   :placeholder="t.instDrawer.vnicNamePlaceholder" />
          </div>
          <SwitchRow v-model="vnicForm.publicIp" :title="t.createInst.assignV4"
                     :sub="vnicSubnet?.prohibitPublicIpOnVnic ? t.instDrawer.subnetNoPublic : t.instDrawer.vnicV4Sub" />
          <SwitchRow v-model="vnicForm.ipv6" :title="t.instDrawer.assignV6"
                     :sub="t.instDrawer.assignV6Sub" />
          <div class="vnic-form__actions">
            <button class="btn btn--sm btn--primary"
                    :disabled="attachingVnic || !vnicForm.subnetId || (vnicForm.publicIp && !!vnicSubnet?.prohibitPublicIpOnVnic)"
                    @click="submitVnic()">{{ attachingVnic ? t.instDrawer.adding : t.instDrawer.add }}</button>
            <button class="btn btn--sm" :disabled="attachingVnic" @click="addingVnic = false">{{ t.common.cancel }}</button>
          </div>
        </div>
        <CheckList :items="[
          { tone: 'info', text: t.instDrawer.vnicInfo1 },
          { tone: 'warn', text: t.instDrawer.vnicInfo2 },
          { tone: 'info', text: t.instDrawer.vnicInfo3 }
        ]" />
      </SectionCard>
    </template>
  </div>
</template>

<style scoped>
.tab-stack { display: flex; flex-direction: column; gap: 12px; }
.vnic-card :deep(.sec__head) { flex-wrap: wrap; row-gap: 8px; }
.card-actions { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 6px; }
.ip-group { padding: 12px 16px; display: flex; flex-direction: column; gap: 8px; }
.ip-group--secondary { border-top: 1px solid var(--border-subtle); padding-top: 14px; }
.ip-group__head { font-weight: 600; color: var(--text-primary); letter-spacing: 0.01em; }
.ip-group--secondary .ip-group__head { font-weight: 500; color: var(--text-secondary); }
.ip-slot {
  display: flex; flex-direction: column;
  border-radius: var(--radius-md);
  background: var(--bg-inset); border: 1px solid var(--border-subtle);
  overflow: hidden;
}
.ip-slot--primary { border-left: 3px solid var(--accent); }
.ip-slot__top {
  display: flex; align-items: center; justify-content: space-between; gap: 12px;
  flex-wrap: wrap; padding: 10px 12px;
}
.ip-slot__main { display: flex; flex-direction: column; gap: 4px; min-width: 0; flex: 1 1 240px; }
.ip-slot__row { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; font-size: 12px; }
.ip-slot__k { width: 68px; flex: 0 0 auto; }
.ip-slot__v { display: inline-flex; align-items: center; gap: 6px; flex-wrap: wrap; min-width: 0; }
.ip-slot__tag {
  padding: 1px 6px; border-radius: var(--radius-sm);
  border: 1px solid var(--border-default); color: var(--text-secondary);
  font-family: var(--font-ui);
}
.ip-slot__tag--reserved {
  border-color: color-mix(in srgb, var(--info) 40%, transparent);
  background: var(--info-soft);
  color: var(--info);
}
.ip-slot__tag--ephemeral {
  border-color: var(--border-subtle);
  color: var(--text-tertiary);
}
.ip-slot__name { font-family: var(--font-ui); }
.ip-slot__acts { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 6px; }
.vnic-meta { border-top: 1px solid var(--border-subtle); }
.bind-box {
  display: flex; flex-direction: column; gap: 8px;
  padding: 12px; border-top: 1px solid var(--border-subtle);
  background: var(--bg-surface);
}
.bind-box__head { font-weight: 500; color: var(--text-primary); }
.bind-box__row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.bind-box__row :deep(.sm__trigger) { min-width: 240px; }
.bind-box__acts { display: flex; align-items: center; gap: 8px; }
.warn-text { margin: 0; color: var(--warning); line-height: 17px; }
.priv-form {
  display: flex; flex-direction: column; gap: 10px;
  padding: 12px 16px; border-bottom: 1px solid var(--border-subtle);
  background: var(--bg-inset);
}
.priv-form__grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); gap: 10px; }
.priv-form__hint { margin: 0; line-height: 17px; }
.pad { padding: 14px 16px; display: flex; flex-direction: column; gap: 12px; }
.vnic-form { display: flex; flex-direction: column; gap: 12px; border-bottom: 1px solid var(--border-subtle); }
.vnic-form__actions { display: flex; gap: 8px; }

@media (max-width: 767px) {
  .ip-group { padding: 12px 14px; }
  .ip-slot__main { flex: 1 1 100%; }
  .ip-slot__acts { width: 100%; justify-content: flex-start; }
  .bind-box__row :deep(.sm__trigger) { min-width: 0; width: 100%; }
  .bind-box__acts { width: 100%; justify-content: flex-end; }
  .priv-form { padding: 12px 14px; }
  .pad { padding: 12px 14px; }
}
</style>
