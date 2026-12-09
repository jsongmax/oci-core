/** store 里弹出的全局提示：任务、同步、实例事件。 */
const zh = {
  ipChanged: (name: string) => `${name} 已更换公网 IP`,
  ipChangedBody: (oldIp: string, newIp: string) => `${oldIp} → ${newIp}\n新旧 IP 已记入「设置 → 审计日志」。`,
  syncFailed: '同步失败',
  syncDonePartial: (n: number) => `同步完成，${n} 个区域失败`,
  syncDone: '同步完成',
  movedToBackground: (title: string) => `已转入后台：${title}`,
  movedToBackgroundBody: '可以继续做别的，完成后会提示你。',
  viewDetails: '查看详情',
  jobCanceled: (title: string) => `已取消：${title}`,
  jobFailed: (title: string) => `${title} 失败`,
  jobDone: (title: string) => `${title} 完成`,
  cancelFailed: '取消失败',
  removeFailed: '移除失败',
  clearFailed: '清理失败',
  credentialFailed: (alias: string) => `账号 ${alias} 凭据校验失败`,
  terminated: (name: string) => `${name} 已终止`,
  actionFailed: (name: string) => `${name} 操作失败`,
  terminateFailed: (name: string) => `${name} 终止失败`,
  instanceFallback: '实例',
  vnicAttached: (name: string) => `${name} 的附属网卡已挂载`,
  vnicDetached: (name: string) => `${name} 的附属网卡已分离`,
  vnicFailed: (name: string) => `${name} 的附属网卡挂载失败`,
  vnicFailedBody: '请到 OCI 控制台查看工作请求的错误信息。',
  ready: (name: string) => `${name} 已就绪`,
  publicIp: (ip: string) => `公网 IP ${ip}`,
  settled: (name: string, state: string) => `${name} ${state}`,
  bulkFailed: '批量操作失败',
  launchFailed: '创建实例失败',
  settingsSaved: '设置已保存',
  settingsFailed: '保存设置失败'
}

export type TopicMessages = typeof zh
export { zh }
