import type { TopicMessages } from '../storagePage'

export const en: TopicMessages = {
  tabs: { boot: 'Boot volumes', block: 'Block volumes' },
  lowCost: 'Lower cost',
  ultraHigh: 'Ultra high',
  iops25k: '~25k IOPS',
  iops3k: '~3k IOPS',
  title: 'Storage',
  subtitle: (boots: number, blocks: number, gb: number) =>
    `All accounts · ${boots} boot · ${blocks} block · ${gb} GB of boot volumes`,
  groupByAccount: 'Group by account',
  loadingShort: 'Loading',
  bootTitle: 'Boot volumes',
  bootNote: 'Size can only grow; after resizing, extend the partition and file system inside the instance',
  noInstances: 'No instances in the selected accounts',
  noInstancesBody: 'Boot volumes are created together with instances.',
  colInstance: 'Instance', colAccount: 'Account', colRegion: 'Region', colSize: 'Size', colVpu: 'VPU', colPerf: 'Est. performance',
  colName: 'Name', colState: 'State',
  manage: 'Manage',
  blockTitle: 'Block volumes',
  blockNote: 'Data disks independent of instances',
  noBlocks: 'No block volumes in the selected accounts',
  noBlocksBody: 'Create block volumes in the Oracle Console, then attach them to instances.'
}
