import { computed, onBeforeUnmount, onMounted, ref, watch, type Ref } from 'vue'
import { intlLocale } from '@/i18n'
import { useStore } from '@/store'
import { mask } from '@/lib/mask'
import { compareIp } from '@/lib/securityRules'
import { isAbortError, useRegionalLoader, type RegionalTarget } from '@/composables/useRegionalLoader'
import {
  network,
  errorText,
  type PublicIpDTO,
  type RuleTemplateDTO,
  type SecurityListDTO,
  type SubnetDTO,
  type VcnDTO
} from '@/api'

export interface Located<T> {
  accountId: string
  region: string
  item: T
}

export const listKey = (l: Located<SecurityListDTO>): string =>
  `${l.accountId}|${l.region}|${l.item.id}`

export function useNetworkWorkspace(activeTab: Ref<string>) {
  const { state, accountById } = useStore()
  const topoLoader = useRegionalLoader()
  const targets = topoLoader.targets

  const loading = ref(false)
  const publicIpsLoading = ref(false)
  const reservedIpsLoading = ref(false)
  const publicIpLoaded = ref(false)
  const reservedIpLoaded = ref(false)
  const loadError = ref('')

  const vcns = ref<Located<VcnDTO>[]>([])
  const subnets = ref<Located<SubnetDTO>[]>([])
  const securityLists = ref<Located<SecurityListDTO>[]>([])
  const boundPublicIps = ref<Located<PublicIpDTO>[]>([])
  const reservedPublicIps = ref<Located<PublicIpDTO>[]>([])
  const loadedPublicIpTargets = ref<Set<string>>(new Set())
  const templates = ref<RuleTemplateDTO[]>([])
  const selectedListKey = ref('')

  const hasNet = computed(() =>
    vcns.value.length + subnets.value.length + securityLists.value.length > 0
  )

  const shownIp = (ip: string): string => (ip && state.privacyMode ? mask(ip, 'ip') : ip)

  let publicIpSeq = 0
  let publicIpAc: AbortController | null = null
  let reservedIpSeq = 0
  let reservedIpAc: AbortController | null = null

  function abortIpRequests(): void {
    publicIpAc?.abort()
    publicIpAc = null
    reservedIpAc?.abort()
    reservedIpAc = null
  }

  onBeforeUnmount(abortIpRequests)

  function byLocation<T>(name: (x: Located<T>) => string) {
    const loc = intlLocale()
    return (a: Located<T>, b: Located<T>) =>
      accountById(a.accountId).alias.localeCompare(accountById(b.accountId).alias, loc) ||
      a.region.localeCompare(b.region) ||
      name(a).localeCompare(name(b), loc)
  }

  async function runIpBatched(
    list: readonly RegionalTarget[],
    signal: AbortSignal,
    worker: (target: RegionalTarget, signal: AbortSignal) => Promise<void>
  ): Promise<void> {
    for (let i = 0; i < list.length; i += 4) {
      if (signal.aborted) return
      await Promise.all(list.slice(i, i + 4).map(t => (signal.aborted ? Promise.resolve() : worker(t, signal))))
    }
  }

  async function loadPublicIps(): Promise<void> {
    publicIpAc?.abort()
    const ac = new AbortController()
    publicIpAc = ac
    const seq = ++publicIpSeq

    if (targets.value.length === 0) {
      boundPublicIps.value = []
      loadedPublicIpTargets.value = new Set()
      publicIpLoaded.value = true
      publicIpsLoading.value = false
      return
    }

    publicIpsLoading.value = true
    const nextIps: Located<PublicIpDTO>[] = []
    const nextIpTargets = new Set<string>()
    await runIpBatched(targets.value, ac.signal, async ({ accountId, region }, sig) => {
      const ipsRes = await network.publicIps(accountId, region, 'ALL', { signal: sig }).catch(err => {
        if (isAbortError(err)) return null
        return null
      })
      if (ipsRes) {
        nextIpTargets.add(`${accountId}|${region}`)
        ipsRes.publicIps.forEach(item => nextIps.push({ accountId, region, item }))
      }
    })

    if (seq !== publicIpSeq || ac.signal.aborted) return
    const loc = intlLocale()
    nextIps.sort((a, b) =>
      accountById(a.accountId).alias.localeCompare(accountById(b.accountId).alias, loc) ||
      a.region.localeCompare(b.region) ||
      (a.item.instanceName ?? '').localeCompare(b.item.instanceName ?? '', loc) ||
      Number(b.item.isPrimaryVnic !== false) - Number(a.item.isPrimaryVnic !== false) ||
      Number(b.item.isPrimaryPrivateIp !== false) - Number(a.item.isPrimaryPrivateIp !== false) ||
      compareIp(a.item.ipAddress, b.item.ipAddress)
    )
    boundPublicIps.value = nextIps
    loadedPublicIpTargets.value = nextIpTargets
    publicIpLoaded.value = true
    publicIpsLoading.value = false
  }

  async function loadReservedIps(): Promise<void> {
    reservedIpAc?.abort()
    const ac = new AbortController()
    reservedIpAc = ac
    const seq = ++reservedIpSeq

    if (targets.value.length === 0) {
      reservedPublicIps.value = []
      reservedIpLoaded.value = true
      reservedIpsLoading.value = false
      return
    }

    reservedIpsLoading.value = true
    const nextReserved: Located<PublicIpDTO>[] = []
    await runIpBatched(targets.value, ac.signal, async ({ accountId, region }, sig) => {
      const resRes = await network.publicIps(accountId, region, 'RESERVED', { signal: sig }).catch(err => {
        if (isAbortError(err)) return null
        return null
      })
      if (resRes) {
        resRes.publicIps.forEach(item => nextReserved.push({ accountId, region, item }))
      }
    })

    if (seq !== reservedIpSeq || ac.signal.aborted) return
    const loc = intlLocale()
    nextReserved.sort((a, b) =>
      accountById(a.accountId).alias.localeCompare(accountById(b.accountId).alias, loc) ||
      a.region.localeCompare(b.region) ||
      Number(!!(b.item.privateIpId || b.item.assignedEntityId)) - Number(!!(a.item.privateIpId || a.item.assignedEntityId)) ||
      compareIp(a.item.ipAddress, b.item.ipAddress)
    )
    reservedPublicIps.value = nextReserved
    reservedIpLoaded.value = true
    reservedIpsLoading.value = false
  }

  async function loadNetwork(): Promise<void> {
    abortIpRequests()
    const { signal, isCurrent } = topoLoader.begin()
    publicIpLoaded.value = false
    reservedIpLoaded.value = false

    if (targets.value.length === 0) {
      loading.value = false
      vcns.value = []
      subnets.value = []
      securityLists.value = []
      boundPublicIps.value = []
      reservedPublicIps.value = []
      loadedPublicIpTargets.value = new Set()
      return
    }

    loading.value = true
    loadError.value = ''
    const nextVcns: Located<VcnDTO>[] = []
    const nextSubnets: Located<SubnetDTO>[] = []
    const nextLists: Located<SecurityListDTO>[] = []
    const failures: string[] = []

    await topoLoader.runBatched(targets.value, signal, async ({ accountId, region }, sig) => {
      try {
        const [v, s, sl] = await Promise.all([
          network.vcns(accountId, region, { signal: sig }),
          network.subnets(accountId, region, undefined, { signal: sig }),
          network.securityLists(accountId, region, undefined, { signal: sig })
        ])
        v.vcns.forEach(item => nextVcns.push({ accountId, region, item }))
        s.subnets.forEach(item => nextSubnets.push({ accountId, region, item }))
        sl.securityLists.forEach(item => nextLists.push({ accountId, region, item }))
      } catch (err) {
        if (isAbortError(err) || sig.aborted) return
        failures.push(`${accountById(accountId).alias} · ${region}: ${errorText(err)}`)
      }
    }, 4)

    if (!isCurrent()) return

    nextVcns.sort(byLocation(v => v.item.displayName))
    nextSubnets.sort(byLocation(v => v.item.displayName))
    nextLists.sort(byLocation(v => v.item.displayName))

    vcns.value = nextVcns
    subnets.value = nextSubnets
    securityLists.value = nextLists
    loadError.value = failures.join('\n')
    loading.value = false

    const firstList = nextLists[0]
    if (firstList && (!selectedListKey.value || !nextLists.some(l => listKey(l) === selectedListKey.value))) {
      selectedListKey.value = listKey(firstList)
    }

    if (activeTab.value === 'publicIp') void loadPublicIps()
    else if (activeTab.value === 'reservedIp') void loadReservedIps()
  }

  async function reloadIpLists(): Promise<void> {
    publicIpLoaded.value = false
    reservedIpLoaded.value = false
    if (activeTab.value === 'publicIp') await loadPublicIps()
    else if (activeTab.value === 'reservedIp') await loadReservedIps()
  }

  onMounted(async () => {
    templates.value = (await network.ruleTemplates().catch(() => ({ templates: [] }))).templates
    await loadNetwork()
  })

  watch(
    () => [[...state.accountFilter].join(','), [...state.regionFilter].join(',')].join('|'),
    () => void loadNetwork()
  )

  watch(
    () => state.networkChanged.at,
    (at) => { if (at > 0) void loadNetwork() }
  )

  watch(activeTab, tab => {
    if (tab === 'publicIp' && !publicIpLoaded.value && !publicIpsLoading.value) void loadPublicIps()
    if (tab === 'reservedIp' && !reservedIpLoaded.value && !reservedIpsLoading.value) void loadReservedIps()
  })

  return {
    targets,
    loading,
    publicIpsLoading,
    reservedIpsLoading,
    publicIpLoaded,
    reservedIpLoaded,
    hasNet,
    loadError,
    vcns,
    subnets,
    securityLists,
    boundPublicIps,
    reservedPublicIps,
    loadedPublicIpTargets,
    templates,
    selectedListKey,
    shownIp,
    loadNetwork,
    loadPublicIps,
    loadReservedIps,
    reloadIpLists
  }
}

export type NetworkWorkspace = ReturnType<typeof useNetworkWorkspace>
