import type { TopicMessages } from '../units'

const pl = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`

export const en: TopicMessages = {
  vcn: (n: number) => pl(n, 'VCN', 'VCNs'),
  publicIp: (n: number) => pl(n, 'public IP', 'public IPs'),
  prefix: (n: number) => pl(n, 'prefix', 'prefixes'),
  volume: (n: number) => pl(n, 'volume', 'volumes'),
  subnet: (n: number) => pl(n, 'subnet', 'subnets'),
  bootVolume: (n: number) => pl(n, 'boot volume', 'boot volumes'),
  instance: (n: number) => pl(n, 'instance', 'instances')
}
