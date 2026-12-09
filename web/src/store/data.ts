import type { Instance, ToastPayload } from '@/types'
import { toAccount, toInstance, toQuota } from '@/lib/adapt'
import { mask } from '@/lib/mask'
import {
  accounts as accountsApi,
  auth as authApi,
  insights,
  instances as instancesApi,
  jobs as jobsApi,
  settings as settingsApi,
  errorText
} from '@/api'
import { t } from '@/i18n'
import { state } from './state'
import { toast, toastError } from './ui'

let pendingReadyToast: { instanceId: string; expiresAt: number } | null = null

export function setPendingReadyToast(instanceId: string | null): void {
  pendingReadyToast = instanceId ? { instanceId, expiresAt: Date.now() + 30_000 } : null
}

export function buildReadyToast(inst: Instance): ToastPayload {
  const hasIp = !!inst.publicIp && inst.publicIp !== '—'
  const shownIp = hasIp ? (state.privacyMode ? mask(inst.publicIp, 'ip') : inst.publicIp) : ''
  return {
    tone: 'success',
    title: t.store.ready(inst.name),
    body: hasIp ? t.store.publicIp(shownIp) : undefined,
    command: hasIp ? `ssh ${inst.sshUser}@${inst.publicIp}` : undefined,
    commandDisplay: hasIp && state.privacyMode ? `ssh ${inst.sshUser}@${shownIp}` : undefined
  }
}

export async function loadStatus(): Promise<void> {
  try {
    const status = await authApi.status()
    state.setupRequired = status.setupRequired
    state.setupTokenRequired = !!status.setupTokenRequired
    state.totpRequired = status.totpRequired
    state.authed = status.authenticated
    state.username = status.username ?? ''
    state.version = status.version
  } catch (err) {
    state.authed = false
    state.loadError = errorText(err)
  }
}

export async function loadQuota(): Promise<void> {
  let quotas
  try {
    ;({ quotas } = await insights.quota())
  } catch {
    return
  }
  const byAccount = new Map(quotas.map(q => [q.accountId, q]))
  for (const acc of state.accounts) {
    const dto = byAccount.get(acc.id)
    if (dto) {
      acc.quota = toQuota(dto)
      acc.quotaRegion = dto.region
    }
  }
}

export async function loadAccounts(): Promise<void> {
  const { accounts: dtos } = await accountsApi.list()
  state.accounts = dtos.map(dto => toAccount(dto, undefined))

  const known = new Set(state.accounts.map(a => a.id))
  if (state.accountFilter.size === 0) {
    state.accounts.forEach(a => state.accountFilter.add(a.id))
  } else {
    for (const id of [...state.accountFilter]) {
      if (!known.has(id)) state.accountFilter.delete(id)
    }
  }

  void loadQuota()
}

export async function loadInstances(): Promise<void> {
  const { instances: dtos, sync } = await instancesApi.list()
  const localUi = new Map(state.instances.map(i =>
    [i.id, { busy: i.busy, settledAt: i.settledAt, previousIp: i.previousIp }]))
  state.instances = dtos.map(dto => {
    const view = toInstance(dto)
    const ui = localUi.get(view.id)
    if (ui) Object.assign(view, ui)
    return view
  })
  state.syncing = sync.syncing
  state.lastSync = sync.lastSync

  if (pendingReadyToast) {
    if (Date.now() > pendingReadyToast.expiresAt) {
      pendingReadyToast = null
    } else {
      const targetId = pendingReadyToast.instanceId
      const readyInst = state.instances.find(i => i.id === targetId)
      if (readyInst && readyInst.publicIp && readyInst.publicIp !== '—') {
        pendingReadyToast = null
        toast(buildReadyToast(readyInst), 12000)
      }
    }
  }
}

export async function refreshInstances(): Promise<void> {
  try {
    await loadInstances()
  } catch (err) {
    console.warn('Failed to refresh instances', err)
  }
}

function applySettingsDTO(s: {
  allowTerminate: boolean
  allowBulkActions: boolean
  requireTotpForDanger: boolean
  confirmForceRestart?: boolean
  syncIntervalMinutes: number
  checkIntervalHours: number
  auditRetentionDays: number
  language?: string
}): void {
  state.options.allowTerminate = s.allowTerminate
  state.options.allowBulk = s.allowBulkActions
  state.options.reauthForDanger = s.requireTotpForDanger
  state.options.confirmForceRestart = s.confirmForceRestart ?? true
  state.options.syncIntervalMinutes = s.syncIntervalMinutes
  state.options.checkIntervalHours = s.checkIntervalHours
  state.options.auditRetentionDays = s.auditRetentionDays
  state.options.notifyLanguage = s.language || 'zh-CN'
}

export async function loadSettings(): Promise<void> {
  try {
    const s = await settingsApi.get()
    applySettingsDTO(s)
  } catch {
    // 设置读不到就用默认值，不该阻断整个应用。
  }
}

export async function updateOptions(patch: {
  allowTerminate?: boolean
  allowBulkActions?: boolean
  requireTotpForDanger?: boolean
  confirmForceRestart?: boolean
  syncIntervalMinutes?: number
  checkIntervalHours?: number
  auditRetentionDays?: number
  language?: string
}): Promise<void> {
  try {
    const { settings: s, notice } = await settingsApi.update(patch)
    applySettingsDTO(s)
    if (patch.syncIntervalMinutes !== undefined && notice) {
      toast({ tone: 'info', title: t.store.settingsSaved, body: notice })
    } else {
      toast({ tone: 'success', title: t.store.settingsSaved })
    }
  } catch (err) {
    toastError(t.store.settingsFailed, err)
    await loadSettings()
  }
}

export async function loadJobs(): Promise<void> {
  try {
    const { jobs } = await jobsApi.list()
    state.jobs = jobs
  } catch (err) {
    console.warn('Failed to load jobs', err)
  } finally {
    state.jobsLoaded = true
  }
}

export async function loadAll(): Promise<void> {
  state.loading = true
  state.loadError = ''
  void loadJobs()
  try {
    await Promise.all([loadAccounts(), loadInstances(), loadSettings()])
  } catch (err) {
    state.loadError = errorText(err)
  } finally {
    state.loading = false
  }
}
