import type { TopicMessages } from '../jobsPage'

export const en: TopicMessages = {
  status: {
    queued: 'Queued', running: 'Running', succeeded: 'Done',
    failed: 'Failed', canceled: 'Canceled', interrupted: 'Interrupted'
  },
  durS: (s: number) => `${s}s`,
  durMS: (m: number, s: number) => `${m}m ${s}s`,
  clearTitle: 'Clear finished jobs',
  clearBody: (n: number) =>
    `Removes ${n} finished ${n === 1 ? 'job' : 'jobs'} from the list. The actions themselves stay in the audit log.`,
  clear: 'Clear',
  title: 'Jobs',
  subtitle: (active: number, all: number) =>
    `Long-running actions run in the background and finish even if you close the page · ${active} running, ${all} total`,
  clearFinished: 'Clear finished',
  filterAll: 'All',
  filterActive: 'Running',
  filterFailed: 'Failed',
  filterDone: 'Done',
  listTitle: 'Job list',
  listNote: 'Keeps the latest 300 finished jobs',
  emptyNone: 'No background jobs yet',
  emptyFiltered: 'No jobs in this category',
  emptySub: 'Creating instances, changing public IPs, changing shapes and similar actions show up here once submitted.',
  submitted: (when: string) => `Submitted ${when}`,
  took: (d: string) => `took ${d}`,
  waitingQueue: 'Waiting for earlier jobs (actions on the same instance run in order)',
  noSteps: 'No progress yet',
  interruptedHint: 'The request may already have reached Oracle. Check the actual state on the relevant page before retrying.',
  remove: 'Remove'
}
