/** 实例行尾的操作按钮与 ⋯ 菜单（InstanceRowActions）。 */
const zh = {
  forceRebootTitle: (name: string) => `强制重启 ${name}`,
  forceRebootBody: '相当于直接断电重启，未落盘的数据会丢失，文件系统可能需要自检。',
  forceReboot: '强制重启',
  sshCopied: '已复制 SSH 命令',
  changeIpTitle: (name: string) => `更换 ${name} 的公网 IP`,
  changeIpBody: (ip: string) => `更换后原 IP ${ip} 不可找回，当前 SSH 连接将中断，DNS 记录需要手动更新。`,
  changeIp: '更换 IP',
  changeIpFailed: '更换 IP 失败',
  terminateTitle: (name: string) => `终止实例 ${name}`,
  terminateBody: '该操作会立即销毁实例与其挂载的引导卷。',
  instanceName: '实例名称',
  lossInstance: '实例本身及其全部系统数据',
  lossBoot: (name: string, gb: number) => `${name}-boot（${gb} GB 引导卷）`,
  lossIp: (ip: string) => `临时公网 IP ${ip}`,
  terminatePermanently: '永久终止',
  start: '开机',
  stop: '关机',
  softReboot: '软重启',
  copySsh: (user: string) => `复制 SSH 命令（${user}@）`,
  noPublicIp: '没有公网 IP',
  copySshLabel: '复制 SSH 命令',
  moreActions: '更多操作',
  viewDetails: '查看详情',
  changeShape: '修改配置',
  willReboot: '会重启',
  changePublicIp: '更换公网 IP',
  detachBoot: '分离引导卷',
  terminate: '终止实例',
  disabledInSettings: '已在设置中禁用'
}

export type TopicMessages = typeof zh
export { zh }
