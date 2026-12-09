import type { TopicMessages } from '../adapt'

export const en: TopicMessages = {
  never: 'Never',
  justNow: 'just now',
  minutesAgo: (n: number) => `${n} min ago`,
  hoursAgo: (n: number) => `${n} h ago`,
  daysAgo: (n: number) => `${n} ${n === 1 ? 'day' : 'days'} ago`,
  durMinutes: (m: number) => `${m}m`,
  durHours: (h: number, m: number) => `${h}h ${m}m`,
  durDays: (d: number, h: number) => `${d}d ${h}h`,
  accountDisabled: 'Disabled manually in settings',
  accountUnchecked: 'Credentials not checked yet',
  checkFailed: (when: string, msg: string) => msg ? `Check failed ${when}: ${msg}` : `Check failed ${when}`,
  checkPassed: (when: string) => `Checked ${when}`,
  createdToday: 'Created today',
  createdDays: (d: number) => `Created ${d} ${d === 1 ? 'day' : 'days'} ago`,
  createdMonths: (m: number) => `Created ${m} ${m === 1 ? 'month' : 'months'} ago`,
  createdYears: (y: number, m: number) =>
    `Created ${y} ${y === 1 ? 'year' : 'years'}${m > 0 ? ` ${m} ${m === 1 ? 'month' : 'months'}` : ''} ago`,
  ipv6SecondaryNote: 'Most OS images don\'t bring up secondary VNICs automatically. Configure this VNIC in the OS before using the new address.',
  ipv6AddedNote: 'The OS picks up the new address on the next DHCPv6 renewal.',
  ipv6RemovedNote: 'The old address stays in the OS until its DHCPv6 lease expires — seeing it there doesn\'t mean the removal failed.',
  ipv6NowCommand: ' To apply it now, run this on the instance:',
  ipv6NowGeneric: ' To apply it now, re-apply the network configuration on the instance.',
  growOracle: 'Run this on the instance: it rescans the disk, then grows the root partition with oci-growfs.',
  growExt4: 'Run this on the instance: it rescans the disk, then grows the root partition with growpart and resize2fs.',
  growWindows: 'In Disk Management on the instance, choose "Extend Volume" on the system partition, or use diskpart\'s extend command.',
  growUnknown: 'OS not recognized; the command below assumes Oracle Linux. Without oci-growfs, ' +
    'grow the partition with growpart, then resize2fs (ext4) or xfs_growfs (XFS).',
  burst18: 'Burst 1/8',
  burst12: 'Burst 1/2',
  noBurst: 'No burst (dedicated OCPU)',
  burst12Option: 'Burstable · baseline 1/2 OCPU',
  burst18Option: 'Burstable · baseline 1/8 OCPU'
}
