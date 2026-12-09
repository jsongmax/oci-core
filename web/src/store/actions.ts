import { instances as instancesApi, launch as launchApi, errorText, type InstanceAction, type LaunchInput } from '@/api'
import { t } from '@/i18n'
import { state } from './state'
import { ask, closeDrawer, toastError } from './ui'
import { trackJob } from './jobs'

export async function syncNow(accountId?: string): Promise<void> {
  if (state.syncing) return
  state.syncing = true
  try {
    const { job } = await instancesApi.sync(accountId)
    trackJob(job, { quiet: true })
  } catch (err) {
    state.syncing = false
    toastError(t.store.syncFailed, err)
  }
}

export async function runAction(id: string, action: InstanceAction, force = false): Promise<void> {
  const inst = state.instances.find(i => i.id === id)
  if (!inst || inst.busy) return

  const previous = inst.state
  inst.busy = true
  inst.anomaly = false
  inst.lastError = undefined

  try {
    const updated = await instancesApi.action(id, action, force)
    inst.state = updated.lifecycleState
  } catch (err) {
    inst.state = previous
    inst.anomaly = true
    inst.lastError = errorText(err)
    toastError(t.store.actionFailed(inst.name), err)
  } finally {
    inst.busy = false
  }
}

export const start = (id: string): Promise<void> => runAction(id, 'START')
export const stop = (id: string): Promise<void> => runAction(id, 'SOFTSTOP')
export const restart = (id: string): Promise<void> => runAction(id, 'SOFTRESET')
export const forceStop = (id: string): Promise<void> => runAction(id, 'STOP', true)
export const forceRestart = (id: string): Promise<void> => runAction(id, 'RESET', true)

/**
 * 统一走 confirmForceRestart 策略的强制重启入口：行内操作菜单、实例详情抽屉共用。
 */
export function requestForceRestart(id: string): void {
  const inst = state.instances.find(i => i.id === id)
  if (!inst || inst.busy) return
  const run = () => { void forceRestart(inst.id) }
  if (!state.options.confirmForceRestart) {
    run()
    return
  }
  ask({
    level: 2,
    title: t.rowActions.forceRebootTitle(inst.name),
    body: t.rowActions.forceRebootBody,
    okLabel: t.rowActions.forceReboot,
    onConfirm: run
  })
}

export async function terminate(id: string, preserveBootVolume = false): Promise<void> {
  const inst = state.instances.find(i => i.id === id)
  if (!inst || inst.busy) return

  inst.busy = true
  try {
    const { job } = await instancesApi.terminate(id, inst.name, preserveBootVolume)
    trackJob(job)
  } catch (err) {
    inst.anomaly = true
    inst.lastError = errorText(err)
    toastError(t.store.terminateFailed(inst.name), err)
  } finally {
    inst.busy = false
  }
}

export async function bulk(action: 'start' | 'stop' | 'restart' | 'force-restart'): Promise<void> {
  const ids = [...state.selection]
  if (ids.length === 0) return

  const execute = async () => {
    const op: InstanceAction = action === 'start'
      ? 'START'
      : action === 'stop'
        ? 'SOFTSTOP'
        : action === 'force-restart'
          ? 'RESET'
          : 'SOFTRESET'
    const force = action === 'force-restart'
    try {
      const { job } = await instancesApi.bulk(ids, op, force)
      state.selection.clear()
      trackJob(job)
    } catch (err) {
      toastError(t.store.bulkFailed, err)
    }
  }

  if (action === 'force-restart' && state.options.confirmForceRestart) {
    ask({
      level: 2,
      title: t.rowActions.forceRebootTitle(`${ids.length}`),
      body: t.rowActions.forceRebootBody,
      okLabel: t.rowActions.forceReboot,
      onConfirm: () => { void execute() }
    })
    return
  }

  await execute()
}

export async function launchInstance(input: LaunchInput): Promise<string | null> {
  try {
    const { job } = await launchApi.create(input)
    closeDrawer()
    trackJob(job)
    return job.id
  } catch (err) {
    toastError(t.store.launchFailed, err)
    return null
  }
}

export async function dismissInstanceError(id: string): Promise<void> {
  const inst = state.instances.find(i => i.id === id)
  if (inst) {
    inst.anomaly = false
    inst.lastError = undefined
  }
  await instancesApi.dismissError(id).catch(() => undefined)
}
