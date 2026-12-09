import { t } from '@/i18n'
import type { EgressRuleDTO, IngressRuleDTO, RuleDirection, SecurityListDTO } from '@/api'
import type { SelectGroup } from '@/components/SelectMenu.vue'

export interface RuleRow {
  dir: 'ingress' | 'egress'
  index: number
  proto: string
  cidr: string
  ports: string
  desc: string
  danger: boolean
}

export const PROTO_NAME: Record<string, string> = {
  '1': 'ICMP',
  '6': 'TCP',
  '17': 'UDP',
  all: 'ALL'
}

export const PROTOCOL_GROUPS: SelectGroup[] = [{
  label: '',
  options: [
    { value: '6', label: 'TCP' },
    { value: '17', label: 'UDP' },
    { value: '1', label: 'ICMP' },
    { value: 'all', label: 'ALL' }
  ]
}]

export function compareIp(a: string, b: string): number {
  const pa = a.split('.')
  const pb = b.split('.')
  if (pa.length === 4 && pb.length === 4) {
    for (let i = 0; i < 4; i++) {
      const na = Number(pa[i])
      const nb = Number(pb[i])
      if (!Number.isNaN(na) && !Number.isNaN(nb) && na !== nb) return na - nb
    }
    return 0
  }
  return a.localeCompare(b)
}

export function portsText(rule: IngressRuleDTO | EgressRuleDTO): string {
  const range = rule.tcpOptions?.destinationPortRange ?? rule.udpOptions?.destinationPortRange
  if (range) return range.min === range.max ? String(range.min) : `${range.min}–${range.max}`
  if (rule.icmpOptions) return `type ${rule.icmpOptions.type}`
  return t.networkPage.allPorts
}

export function flattenSecurityRules(list: SecurityListDTO | undefined): RuleRow[] {
  if (!list) return []
  const allowAll = new Set(list.allowAllRules ?? [])
  const rows: RuleRow[] = []

  ;(list.ingressSecurityRules ?? []).forEach((rule, index) => {
    rows.push({
      dir: 'ingress',
      index,
      proto: PROTO_NAME[rule.protocol] ?? rule.protocol,
      cidr: rule.source,
      ports: portsText(rule),
      desc: rule.description || '—',
      danger: allowAll.has(index)
    })
  })
  ;(list.egressSecurityRules ?? []).forEach((rule, index) => {
    rows.push({
      dir: 'egress',
      index,
      proto: PROTO_NAME[rule.protocol] ?? rule.protocol,
      cidr: rule.destination,
      ports: portsText(rule),
      desc: rule.description || '—',
      danger: false
    })
  })
  return rows
}

export function protocolOptions(protocol: string, range?: { min: number; max: number }) {
  if (protocol === '1') return { icmpOptions: { type: 3, code: 4 } }
  if (!range) return {}
  if (protocol === '6') return { tcpOptions: { destinationPortRange: range } }
  if (protocol === '17') return { udpOptions: { destinationPortRange: range } }
  return {}
}

export function buildIngress(
  protocol: string,
  cidr: string,
  desc: string,
  range?: { min: number; max: number }
): IngressRuleDTO {
  return {
    protocol,
    source: cidr,
    sourceType: 'CIDR_BLOCK',
    description: desc,
    ...protocolOptions(protocol, range)
  }
}

export function buildEgress(
  protocol: string,
  cidr: string,
  desc: string,
  range?: { min: number; max: number }
): EgressRuleDTO {
  return {
    protocol,
    destination: cidr,
    destinationType: 'CIDR_BLOCK',
    description: desc,
    ...protocolOptions(protocol, range)
  }
}

export function cidrError(cidr: string): string {
  const v = cidr.trim()
  if (!v) return t.networkPage.cidrRequired
  const parts = v.split('/')
  const addr = parts[0]
  const maskText = parts[1]
  if (parts.length !== 2 || !addr || !maskText) return t.networkPage.cidrFormat
  const mask = Number(maskText)
  if (!Number.isInteger(mask) || mask < 0) return t.networkPage.maskInvalid

  if (addr.includes(':')) {
    if (mask > 128) return t.networkPage.v6MaskMax
    if (!/^[0-9a-fA-F:]+$/.test(addr)) return t.networkPage.v6Invalid
    return ''
  }
  if (mask > 32) return t.networkPage.v4MaskMax
  const octets = addr.split('.')
  if (octets.length !== 4) return t.networkPage.v4Octets
  for (const o of octets) {
    if (!/^[0-9]{1,3}$/.test(o) || Number(o) > 255) return t.networkPage.v4Range(o)
  }
  return ''
}

export function parsePorts(text: string): { min: number; max: number } | null | string {
  const v = text.trim()
  if (!v) return null
  const m = /^([0-9]{1,5})\s*[-~]\s*([0-9]{1,5})$/.exec(v)
  if (m) {
    const min = Number(m[1])
    const max = Number(m[2])
    if (min < 1 || max > 65535) return t.networkPage.portRange
    if (min > max) return t.networkPage.portOrder
    return { min, max }
  }
  if (!/^[0-9]{1,5}$/.test(v)) return t.networkPage.portFormat
  const port = Number(v)
  if (port < 1 || port > 65535) return t.networkPage.portRange
  return { min: port, max: port }
}

export function isWideOpenIngress(
  direction: RuleDirection,
  protocol: string,
  cidr: string,
  range: { min: number; max: number } | null
): boolean {
  const hasPorts = protocol === '6' || protocol === '17'
  const allPorts = !range || (range.min <= 1 && range.max >= 65535)
  return direction === 'ingress'
    && (cidr === '0.0.0.0/0' || cidr === '::/0')
    && (protocol === 'all' || (hasPorts && allPorts))
}
