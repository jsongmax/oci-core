import { watch } from 'vue'
import type { Instance, LifecycleState } from '@/types'
import { getLifecycleMeta, isTransitional } from '@/lib/lifecycle'
import { auth as authApi } from '@/api'
import type { JobDTO } from '@/api/types'
import { connectEvents, type ServerEvent } from '@/api/events'
import { locale, t } from '@/i18n'
import { state } from './state'
import { toast } from './ui'
import {
  buildReadyToast,
  loadAccounts,
  loadAll,
  loadJobs,
  loadStatus,
  refreshInstances,
  setPendingReadyToast
} from './data'
import { clearJobCallbacks, finishJob, isJobDone, upsertJob } from './jobs'

let disconnect: (() => void) | null = null
let refreshSoonTimer = 0

function refreshInstancesSoon(): void {
  window.clearTimeout(refreshSoonTimer)
  refreshSoonTimer = window.setTimeout(() => void refreshInstances(), 300)
}

function announceSettled(inst: Instance, from: LifecycleState, to: LifecycleState): void {
  if (from === 'PROVISIONING' && to === 'RUNNING') {
    const hasIp = !!inst.publicIp && inst.publicIp !== '—'
    setPendingReadyToast(hasIp ? null : inst.id)
    toast(buildReadyToast(inst), hasIp ? 12000 : 8000)
    return
  }
  toast({
    tone: to === 'RUNNING' ? 'success' : 'info',
    title: t.store.settled(inst.name, getLifecycleMeta(to).label)
  })
}

function applyEvent(event: ServerEvent): void {
  switch (event.type) {
    case 'job.updated': {
      const job = event.data as JobDTO | undefined
      if (!job?.id) break
      const prev = upsertJob(job)
      if (isJobDone(job) && prev && !isJobDone(prev)) finishJob(job)
      break
    }

    case 'sync.started':
      state.syncing = true
      break

    case 'sync.finished':
      state.syncing = false
      state.lastSync = event.at
      void refreshInstances()
      break

    case 'account.status':
      void loadAccounts().catch(() => undefined)
      if (event.message) {
        const acct = state.accounts.find(a => a.id === event.accountId)
        toast({
          tone: 'danger',
          title: t.store.credentialFailed(acct?.alias ?? ''),
          body: event.message
        }, 9000)
      }
      break

    case 'instance.removed': {
      if (event.instanceId) state.selection.delete(event.instanceId)
      const idx = state.instances.findIndex(i => i.id === event.instanceId)
      if (idx >= 0) {
        const [gone] = state.instances.splice(idx, 1)
        if (gone) toast({ tone: 'info', title: t.store.terminated(gone.name) })
      }
      break
    }

    case 'instance.error': {
      const inst = state.instances.find(i => i.id === event.instanceId)
      if (inst) {
        inst.busy = false
        inst.anomaly = true
        inst.lastError = event.message
        toast({ tone: 'danger', title: t.store.actionFailed(inst.name), body: event.message }, 9000)
      }
      break
    }

    case 'instance.network': {
      void refreshInstances()
      state.networkChanged = { id: event.instanceId ?? '', at: Date.now() }
      const inst = state.instances.find(i => i.id === event.instanceId)
      const name = inst?.name ?? t.store.instanceFallback
      if (event.state === 'ATTACHED') toast({ tone: 'success', title: t.store.vnicAttached(name) })
      else if (event.state === 'DETACHED') toast({ tone: 'info', title: t.store.vnicDetached(name) })
      else toast({ tone: 'danger', title: t.store.vnicFailed(name), body: t.store.vnicFailedBody }, 9000)
      break
    }

    case 'instance.updated': {
      const inst = state.instances.find(i => i.id === event.instanceId)
      if (!inst) {
        void refreshInstances()
        return
      }
      const previous = inst.state
      const next = (event.state as LifecycleState) || inst.state
      inst.state = next
      inst.busy = false

      if (isTransitional(previous) && !isTransitional(next)) {
        inst.anomaly = false
        inst.lastError = undefined
        inst.settledAt = Date.now()
        const id = inst.id
        window.setTimeout(() => {
          const cur = state.instances.find(i => i.id === id)
          if (cur) cur.settledAt = undefined
        }, 1200)
        announceSettled(inst, previous, next)
        void refreshInstances()
      } else if (previous === next) {
        refreshInstancesSoon()
      }
      break
    }
  }
}

export function startLiveUpdates(): void {
  if (disconnect) return
  disconnect = connectEvents({
    onEvent: applyEvent,
    onOpen: (reconnected) => {
      state.live = true
      if (reconnected) {
        void refreshInstances()
        void loadJobs()
      }
    },
    onError: () => { state.live = false }
  })
}

export function stopLiveUpdates(): void {
  disconnect?.()
  disconnect = null
  state.live = false
}

watch(locale, () => {
  if (!state.authed) return
  if (disconnect) {
    stopLiveUpdates()
    startLiveUpdates()
  }
  void loadJobs()
  void refreshInstances()
})

export function resetSessionState(): void {
  stopLiveUpdates()
  window.clearTimeout(refreshSoonTimer)
  refreshSoonTimer = 0
  setPendingReadyToast(null)
  clearJobCallbacks()
  state.dangerPrompt?.resolve(null)
  state.dangerPrompt = null
  state.confirm = null
  state.drawer = null
  state.paletteOpen = false
  state.authed = false
  state.totpRequired = false
  state.username = ''
  state.accounts = []
  state.instances = []
  state.jobs = []
  state.jobsLoaded = false
  state.accountFilter.clear()
  state.regionFilter.clear()
  state.selection.clear()
  state.stateFilter = 'all'
}

export async function afterLogin(): Promise<void> {
  state.authed = true
  await loadStatus()
  await loadAll()
  startLiveUpdates()
}

export async function logout(): Promise<void> {
  stopLiveUpdates()
  await authApi.logout().catch(() => undefined)
  resetSessionState()
  await loadStatus()
}

export function onSessionLost(): void {
  resetSessionState()
}
