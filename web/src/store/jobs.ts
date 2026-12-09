import { computed } from 'vue'
import { mask } from '@/lib/mask'
import { jobs as jobsApi } from '@/api'
import type { ChangeIpDTO, JobDTO, SyncReportDTO } from '@/api/types'
import { t } from '@/i18n'
import { state } from './state'
import { toast, toastError } from './ui'
import { loadAccounts, refreshInstances } from './data'

export const isJobDone = (j: JobDTO): boolean =>
  j.status !== 'queued' && j.status !== 'running'

export interface TrackOptions {
  /** 成功后的自定义收尾。给了它，默认的成功提示就不再弹 */
  onSuccess?: (job: JobDTO) => void
  /** 不弹「已转入后台」的提示（比如同步，顶栏本来就有进度） */
  quiet?: boolean
}

const jobCallbacks = new Map<string, TrackOptions>()

export function clearJobCallbacks(): void {
  jobCallbacks.clear()
}

export function markIpChanged(instanceId: string, oldIp: string, newIp: string, isPrimarySlot = true): void {
  const inst = state.instances.find(i => i.id === instanceId)
  if (!inst) return
  if (isPrimarySlot) {
    inst.previousIp = oldIp
    inst.publicIp = newIp
  } else {
    void refreshInstances()
  }
  const shownOld = oldIp && state.privacyMode ? mask(oldIp, 'ip') : oldIp
  const shownNew = newIp && state.privacyMode ? mask(newIp, 'ip') : newIp
  toast({
    tone: 'success',
    title: t.store.ipChanged(inst.name),
    body: t.store.ipChangedBody(shownOld, shownNew),
    command: newIp ? `ssh ${inst.sshUser}@${newIp}` : undefined,
    commandDisplay: newIp && state.privacyMode ? `ssh ${inst.sshUser}@${shownNew}` : undefined
  }, 0)
}

function announceSync(job: JobDTO): void {
  const report = job.result as SyncReportDTO | undefined
  const failures = report?.errors ?? []
  if (failures.length > 0) {
    toast({
      tone: 'warning',
      title: t.store.syncDonePartial(failures.length),
      body: failures.map(e => `${e.accountAlias} · ${e.region}: ${e.ociCode || e.message}`).join('\n')
    }, 9000)
  } else {
    toast({ tone: 'success', title: t.store.syncDone, body: job.summary })
  }
  void loadAccounts().catch(() => undefined)
}

export function upsertJob(job: JobDTO): JobDTO | undefined {
  const idx = state.jobs.findIndex(j => j.id === job.id)
  if (idx < 0) {
    state.jobs.unshift(job)
    return undefined
  }
  const prev = state.jobs[idx]
  if (prev && isJobDone(prev) && !isJobDone(job)) return prev
  state.jobs[idx] = job
  return prev
}

export function finishJob(job: JobDTO): void {
  const opts = jobCallbacks.get(job.id)
  jobCallbacks.delete(job.id)

  if (job.instanceId || job.kind.startsWith('instance.')) void refreshInstances()
  if (job.kind === 'instance.sync' && job.status !== 'succeeded') {
    void refreshInstances()
  }

  if (job.status !== 'succeeded') {
    if (job.status === 'canceled') {
      toast({ tone: 'info', title: t.store.jobCanceled(job.title) })
      return
    }
    toast({
      tone: 'danger',
      title: t.store.jobFailed(job.title),
      body: job.error,
      link: { label: t.store.viewDetails, to: '/jobs' }
    }, 12000)
    return
  }

  if (opts?.onSuccess) {
    opts.onSuccess(job)
    return
  }
  switch (job.kind) {
    case 'instance.change_ip': {
      const r = job.result as ChangeIpDTO | undefined
      const isPrimarySlot = r?.isPrimaryVnic !== false && r?.isPrimary !== false
      if (r && job.instanceId) markIpChanged(job.instanceId, r.oldIp, r.newIp, isPrimarySlot)
      return
    }
    case 'instance.sync':
      announceSync(job)
      return
    case 'instance.launch':
    case 'instance.terminate':
    case 'instance.attach_vnic':
    case 'instance.detach_vnic':
      return
  }
  toast({ tone: 'success', title: t.store.jobDone(job.title), body: job.summary })
}

export function trackJob(job: JobDTO, opts: TrackOptions = {}): void {
  jobCallbacks.set(job.id, opts)
  upsertJob(job)
  const current = state.jobs.find(j => j.id === job.id) ?? job
  if (isJobDone(current)) {
    finishJob(current)
    return
  }
  if (!opts.quiet) {
    toast({
      tone: 'accent',
      title: t.store.movedToBackground(job.title),
      body: t.store.movedToBackgroundBody,
      link: { label: t.common.viewJob, to: '/jobs' }
    })
  }
}

export async function cancelJob(id: string): Promise<void> {
  try {
    await jobsApi.cancel(id)
  } catch (err) {
    toastError(t.store.cancelFailed, err)
  }
}

export async function removeJob(id: string): Promise<void> {
  try {
    await jobsApi.remove(id)
    state.jobs = state.jobs.filter(j => j.id !== id)
  } catch (err) {
    toastError(t.store.removeFailed, err)
  }
}

export async function clearFinishedJobs(): Promise<void> {
  try {
    await jobsApi.clearFinished()
    state.jobs = state.jobs.filter(j => !isJobDone(j))
  } catch (err) {
    toastError(t.store.clearFailed, err)
  }
}

export const activeJobCount = computed(() => state.jobs.filter(j => !isJobDone(j)).length)

export const activeJobsFor = (instanceId: string): JobDTO[] =>
  state.jobs.filter(j => j.instanceId === instanceId && !isJobDone(j))
