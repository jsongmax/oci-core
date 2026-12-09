import type { TopicMessages } from '../accountsPage'

export const en: TopicMessages = {
  tier: { trial: 'Free trial', paid: 'Paid', unknown: 'Type unknown' },
  trialExpired: 'Trial expired',
  trialToday: 'Trial ends today',
  trialDays: (d: number) => `Trial ends in ${d} ${d === 1 ? 'day' : 'days'}`,
  summary: (n: number, err: number, off: number) =>
    `${n} Oracle ${n === 1 ? 'tenancy' : 'tenancies'} · ${err} failing auth · ${off} disabled`,
  title: 'Accounts',
  viewSwitch: 'Switch view',
  cards: '▦ Cards',
  list: '☰ List',
  addAccount: 'Add account',
  emptyTitle: 'No Oracle accounts connected yet',
  emptySub: 'Connect one to manage all your instances in one place',
  addFirst: 'Add your first account',
  credInvalid: 'Credentials invalid · resources in this account can\'t be managed for now',
  accountMenu: 'Account menu',
  statInstances: 'Instances',
  statRunning: 'Running',
  statStopped: 'Stopped',
  armQuota: 'ARM quota',
  unlimited: 'unlimited',
  colAccount: 'Account',
  colTier: 'Type · age',
  colRegion: 'Regions',
  colInstances: 'Instances',
  colQuota: 'ARM quota',
  colChecked: 'Last check',
  ageUnknown: 'Opening date unknown',
  runningOf: (n: number) => `/ ${n} running`
}
