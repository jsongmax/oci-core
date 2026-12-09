/** 账号列表页。 */
const zh = {
  tier: { trial: '试用号', paid: '升级号', unknown: '类型未知' },
  trialExpired: '试用已到期',
  trialToday: '试用今日到期',
  trialDays: (d: number) => `试用 ${d} 天后到期`,
  summary: (n: number, err: number, off: number) => `${n} 个 Oracle 租户 · ${err} 个认证失败 · ${off} 个已禁用`,
  title: '账号',
  viewSwitch: '视图切换',
  cards: '▦ 卡片',
  list: '☰ 列表',
  addAccount: '添加账号',
  emptyTitle: '还没有接入任何 Oracle 账号',
  emptySub: '接入后即可统一管理所有实例',
  addFirst: '添加第一个账号',
  credInvalid: '凭据失效 · 该账号下的资源暂不可操作',
  accountMenu: '账号菜单',
  statInstances: '实例',
  statRunning: '运行',
  statStopped: '停止',
  armQuota: 'ARM 配额',
  unlimited: '不限',
  colAccount: '账号',
  colTier: '类型 · 账龄',
  colRegion: '区域',
  colInstances: '实例',
  colQuota: 'ARM 配额',
  colChecked: '最后校验',
  ageUnknown: '开户时间未知',
  runningOf: (n: number) => `/ 运行 ${n}`
}

export type TopicMessages = typeof zh
export { zh }
