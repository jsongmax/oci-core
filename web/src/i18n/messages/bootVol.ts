/** 引导卷扩容、改配置（BootVolumeEditor）与替换引导卷（ReplaceBootVolume）。 */
const zh = {
  quotaNoPrecheck: '该规格的配额这里不做预检，超出时 Oracle 会在提交时拒绝',
  quotaOver: '超出该账号剩余配额，无法提交',
  quotaUnlimited: (ocpu: number, mem: number) => `该账号 ARM 配额不限，当前已用 ${ocpu} OCPU / ${mem} GB`,
  quotaUnknown: '未能读取该账号的配额，提交时后端会再校验一次',
  quotaLeft: (ocpu: number, mem: number) => `账号剩余配额 ${ocpu} OCPU / ${mem} GB`,
  overFreeTrial: (total: number, free: number, over: number) =>
    `扩容后共 ${total} GB，超出永久免费额度 ${free} GB 共 ${over} GB，试用期结束后超出部分不再免费。`,
  overFreePaid: (total: number, free: number, over: number) =>
    `扩容后共 ${total} GB，超出永久免费额度 ${free} GB 共 ${over} GB，超出部分按量计费。`,
  editVolumeTitle: (name: string) => `修改 ${name} 的引导卷`,
  growBody: (from: number, to: number) =>
    `从 ${from} GB 扩到 ${to} GB。容量只能增不能减，扩容后还需要在实例内扩展分区与文件系统才会生效。`,
  vpuBody: (from: number, to: number) => `将 VPU 从 ${from} 调整为 ${to}。性能档位变更会在后台生效，无需重启。`,
  applyChanges: '应用变更',
  volumeUpdated: (name: string) => `${name} 的引导卷已更新`,
  volumeFailed: '修改引导卷失败',
  editShapeTitle: (name: string) => `修改 ${name} 的配置`,
  shapeRunning: '实例正在运行，Oracle 会重启它一次来应用变更，期间服务中断。',
  shapeStopped: '实例已关机，下次开机时按新配置启动。',
  applyShape: '应用配置',
  shapeFailed: '修改配置失败',
  bootVolume: '引导卷',
  bootNote: (gb: number, vpu: number) => `${gb} GB · VPU ${vpu} · 容量只能增不能减`,
  size: '容量',
  estimate: (iops: string, tp: string) => `预估 ${iops} IOPS · ${tp}`,
  projectedUsage: '扩容后用量',
  quotaDenominator: '分母是该租户块存储的服务上限（含引导卷与块存储卷），不是免费额度。',
  notSynced: '尚未同步到该实例的引导卷信息，先执行一次同步再来。',
  applyVolume: '应用引导卷变更',
  changeShape: '修改配置',
  shapeNote: 'OCPU 与内存联动',
  memory: '内存',
  shapeLimit: (shape: string, max: number) => `${shape} 约束：每 OCPU 最多 ${max} GB`,
  shapeFixed: '该规格为固定配置，无法调整',
  cpuBaseline: 'CPU 基线',
  checkRunning: '实例正在运行，Oracle 会在应用变更时重启它一次。',
  checkStopped: '实例已关机，变更会在下次开机时生效。',
  checkTransition: '实例正在转换状态，等落定后再操作。',
  applyShapeChanges: '应用配置变更',
  // 替换引导卷
  replaceTitle: '替换引导卷',
  replaceNote: '重装系统，保留实例与容量',
  replaceLead: '用一个新镜像换掉系统盘，相当于重装系统。系统起不来（比如 dd 失败）时，用它恢复比终止重建安全。',
  pickSystem: '选择新系统…',
  imagesFailed: (msg: string) => `读取镜像失败：${msg}`,
  noImages: '该规格下没有可用镜像。',
  bootSizeGb: '引导卷容量（GB）',
  minGb: (n: number) => `至少 ${n} GB`,
  sshKey: 'SSH 公钥',
  sshKeepHint: '留空沿用实例原来的公钥。',
  cloudInit: 'cloud-init（可选）',
  keepOld: '保留旧引导卷',
  keepOldSub: '默认关闭：旧盘随替换一起删除，不再占用块存储额度',
  replaceButton: '替换引导卷',
  replaceTransitional: (state: string) =>
    `实例正在 ${state}，要等状态落定才能替换。卡在关机中的话，先在 Oracle 控制台强制停止。`,
  replaceRunning: 'Oracle 会先停机、换盘，再把实例开回来，期间服务中断。',
  replaceFresh: '新系统盘是全新安装，旧盘上的数据不会带过来。',
  replaceKeepOld: (free: number) =>
    `旧引导卷会保留下来（可挂到别的机器上取数据），但会继续占用块存储额度，免费额度共 ${free} GB。用不着了记得在下方或「资源清单」页删掉。`,
  replaceOverFreeTrial: (total: number, free: number, over: number) =>
    `保留旧盘后块存储共 ${total} GB，超出永久免费额度 ${free} GB 共 ${over} GB，试用期结束后超出部分不再免费。不需要旧盘上的数据就关掉「保留旧引导卷」。`,
  replaceOverFreePaid: (total: number, free: number, over: number) =>
    `保留旧盘后块存储共 ${total} GB，超出永久免费额度 ${free} GB 共 ${over} GB，超出部分按量计费。不需要旧盘上的数据就关掉「保留旧引导卷」。`,
  looseTitle: (n: number, gb: number) => `本区域有 ${n} 块未挂载的引导卷，共 ${gb} GB`,
  looseSub: '多半是以前重装时保留下来的旧盘。它们不属于任何实例，但仍占用块存储额度，确认不需要后可以直接删除。',
  looseFailed: (msg: string) => `读取未挂载的引导卷失败：${msg}`,
  looseItem: (gb: number, created: string) => `${gb} GB · 创建于 ${created}`,
  replaceDoneLoose: (name: string, n: number, gb: number) =>
    `${name} 已换好新系统。本区域还有 ${n} 块未挂载的引导卷（共 ${gb} GB）占着额度，可在「替换引导卷」卡片里清理。`,
  replaceDeleteOld: '旧引导卷会被删除，上面的数据无法恢复。',
  replaceDetached: '这台实例当前没有挂载引导卷，无法替换——Oracle 只能替换已挂载的引导卷。先在下方「救援模式」里给它挂上一块引导卷；没有现成的盘，可以在同可用域用同架构的临时实例装好系统，终止时保留引导卷，再挂到这台上。',
  replaceNoRoom: (need: number, room: number, short: number) =>
    `块存储剩余额度只有 ${room} GB，放不下 ${need} GB 的新盘，还差 ${short} GB。Oracle 会先建好新盘再删旧盘，所以即使不保留旧盘，也得先空出这块新盘的额度：删掉下方未挂载的卷，或把容量调小。`,
  replaceKeeps: '实例 OCID 与 A1 容量都保留；临时公网 IP 一般不变。',
  lossSystem: '当前系统盘上的系统与数据（新盘是全新安装）',
  lossOldVolume: '旧引导卷本身（会被删除，无法恢复）',
  replaceConfirmTitle: (name: string) => `替换 ${name} 的引导卷`,
  replaceConfirmBody: (image: string, gb: number) => `换成 ${image}，引导卷 ${gb} GB。`,
  replaceFailed: '替换引导卷失败'
}

export type TopicMessages = typeof zh
export { zh }
