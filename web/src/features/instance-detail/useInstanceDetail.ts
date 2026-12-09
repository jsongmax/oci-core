import { computed, onMounted, ref, watch } from 'vue'
import { t } from '@/i18n'
import { useStore } from '@/store'
import { isTransitional } from '@/lib/lifecycle'
import { acctColor } from '@/lib/format'
import { instanceUptime } from '@/lib/adapt'
import { mask } from '@/lib/mask'
import { errorText, instances as instancesApi, type InstanceDetailDTO } from '@/api'

export function useInstanceDetail(getId: () => string) {
  const { state, accountById, activeJobsFor } = useStore()

  const inst = computed(() => state.instances.find(i => i.id === getId()))
  const account = computed(() => (inst.value ? accountById(inst.value.accountId) : undefined))
  const color = computed(() => (account.value ? acctColor(account.value.colorIndex) : 'var(--border-default)'))
  const locked = computed(() => !!inst.value && (isTransitional(inst.value.state) || !!inst.value.busy))

  const uptimeDetail = computed(() => {
    const i = inst.value
    if (!i) return '—'
    const u = instanceUptime(i)
    return u.approx && u.text !== '—' ? t.instDrawer.uptimeApprox(u.text) : u.text
  })

  const detail = ref<InstanceDetailDTO | null>(null)
  const detailLoading = ref(false)
  const detailError = ref('')
  let detailSeq = 0

  async function loadDetail() {
    const id = getId()
    const seq = ++detailSeq
    detailLoading.value = true
    detailError.value = ''
    try {
      const res = await instancesApi.detail(id)
      if (seq === detailSeq) detail.value = res
    } catch (err) {
      if (seq === detailSeq) detailError.value = errorText(err)
    } finally {
      if (seq === detailSeq) detailLoading.value = false
    }
  }

  const runningJobs = computed(() => activeJobsFor(getId()))
  watch(() => runningJobs.value.length, (n, old) => {
    if (old !== undefined && n < old) void loadDetail()
  })
  watch(() => state.networkChanged, c => {
    if (c.id === getId()) void loadDetail()
  })
  watch(getId, () => {
    detail.value = null
    void loadDetail()
  })

  onMounted(() => {
    void loadDetail()
  })

  const primaryVnic = computed(() =>
    detail.value?.vnics?.find(v => v.isPrimary) ?? detail.value?.vnics?.[0]
  )
  const secondaryVnics = computed(() =>
    detail.value?.vnics?.filter(v => v !== primaryVnic.value) ?? []
  )
  const orderedVnics = computed(() =>
    primaryVnic.value ? [primaryVnic.value, ...secondaryVnics.value] : secondaryVnics.value
  )

  const bootDetached = computed(() =>
    !!inst.value && inst.value.state === 'STOPPED' && !detail.value?.bootVolumeAttachmentId
  )

  const cloudInit = computed(() => {
    const raw = detail.value?.metadata?.user_data
    if (!raw) return ''
    try {
      return decodeURIComponent(escape(atob(raw)))
    } catch {
      return raw
    }
  })

  const sshKeys = computed(() => detail.value?.metadata?.ssh_authorized_keys ?? '')

  const shownIp = (ip: string) => (ip && state.privacyMode ? mask(ip, 'ip') : ip)

  return {
    getId,
    inst,
    account,
    color,
    locked,
    uptimeDetail,
    detail,
    detailLoading,
    detailError,
    loadDetail,
    runningJobs,
    primaryVnic,
    secondaryVnics,
    orderedVnics,
    bootDetached,
    cloudInit,
    sshKeys,
    shownIp
  }
}

export type InstanceDetailWorkspace = ReturnType<typeof useInstanceDetail>
