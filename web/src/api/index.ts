/** 按业务域分组的后端接口。所有函数直接返回 DTO，转换交给 @/lib/adapt。 */
import { http } from './http'
import type * as D from './types'

export * from './http'
export type * from './types'

/* ---------- 认证与初始化 ---------- */

export const auth = {
  status: () => http.get<D.StatusDTO>('/api/status'),

  setup: (username: string, password: string, setupToken?: string) => {
    const token = setupToken?.trim()
    return http.post<{ username: string; nextStep: string }>(
      '/api/setup',
      token ? { username, password, setupToken: token } : { username, password },
      token ? { headers: { 'X-Setup-Token': token } } : undefined
    )
  },

  login: (username: string, password: string) =>
    http.post<D.LoginResultDTO>('/api/auth/login', { username, password }),

  verifyTotp: (code: string) =>
    http.post<{ ok: boolean }>('/api/auth/totp/verify', { code }),

  logout: () => http.post<{ ok: boolean }>('/api/auth/logout'),

  me: () => http.get<D.MeDTO>('/api/auth/me'),

  totpSetup: () => http.post<D.TotpSetupDTO>('/api/auth/totp/setup'),

  totpEnable: (code: string) =>
    http.post<{ ok: boolean }>('/api/auth/totp/enable', { code }),

  /** 关闭两步验证需要口令 + 一次有效验证码——摘掉一道防线要两道防线共同确认。 */
  totpDisable: (password: string, code: string) =>
    http.post<{ ok: boolean; message: string }>('/api/auth/totp/disable', { password, code }),

  changePassword: (current: string, next: string) =>
    http.post<{ ok: boolean; message: string }>('/api/auth/password', { current, new: next })
}

/* ---------- 账号 ---------- */

export interface CreateAccountInput {
  alias: string
  code: string
  colorIndex?: number
  tenancyOcid: string
  userOcid: string
  fingerprint: string
  privateKeyPem: string
  defaultRegion: string
  compartmentOcid?: string
  proxyUrl?: string
  /** 代理池里的代理，创建时就绑上 */
  proxyId?: string
  skipCheck?: boolean
}

export const accounts = {
  list: () => http.get<{ accounts: D.AccountDTO[] }>('/api/accounts'),

  get: (id: string) => http.get<D.AccountDTO>(`/api/accounts/${id}`),

  create: (input: CreateAccountInput) =>
    http.post<{ account: D.AccountDTO; check?: D.CheckResultDTO }>('/api/accounts', input),

  update: (id: string, patch: Record<string, unknown>) =>
    http.patch<D.AccountDTO>(`/api/accounts/${id}`, patch),

  /** 删除需回传账号别名——服务端强制，前端确认框可以被绕过。 */
  remove: (id: string, confirmAlias: string) =>
    http.del<{ ok: boolean }>(`/api/accounts/${id}`, { query: { confirm: confirmAlias } }),

  check: (id: string) => http.post<D.CheckResultDTO>(`/api/accounts/${id}/check`),
  /** 最近一次权限自检的完整报告；从未自检时 report 为 null */
  permissions: (id: string) =>
    http.get<{ report: D.PermReportDTO | null }>(`/api/accounts/${encodeURIComponent(id)}/permissions`),
  checkPermissions: (id: string) =>
    http.post<{ report: D.PermReportDTO }>(`/api/accounts/${encodeURIComponent(id)}/permissions`),

  regions: (id: string) =>
    http.get<{ regions: { regionName: string; isHomeRegion: boolean }[] }>(`/api/accounts/${encodeURIComponent(id)}/regions`),

  compartments: (id: string) =>
    http.get<D.AccountCompartmentsDTO>(`/api/accounts/${encodeURIComponent(id)}/compartments`),

  /** OCI 官方云端审计日志（纯只读）。翻页传 page 时需与首页响应中的 region/compartmentId/startTime/endTime 保持一致 */
  cloudAudit: (id: string, query: {
    region?: string
    compartmentId?: string
    startTime?: string
    endTime?: string
    hours?: number
    page?: string
  } = {}) =>
    http.get<D.CloudAuditResponseDTO>(`/api/accounts/${encodeURIComponent(id)}/cloud-audit`, { query }),

  /** 删除未挂载的卷。confirm 回传卷名（没有名字时回传 OCID），走两步验证复核 */
  deleteVolume: (id: string, volumeId: string, region: string, kind: 'boot' | 'block', confirm: string) =>
    http.del<{ ok: boolean; notice: string }>(
      `/api/accounts/${encodeURIComponent(id)}/resources/volumes/${encodeURIComponent(volumeId)}`,
      { query: { region, kind, confirm } }),

  /** 释放未绑定的保留 IP。confirm 回传 IP 地址，走两步验证复核 */
  releaseReservedIp: (id: string, ipId: string, region: string, confirm: string) =>
    http.del<{ ok: boolean }>(
      `/api/accounts/${encodeURIComponent(id)}/resources/public-ips/${encodeURIComponent(ipId)}`,
      { query: { region, confirm } }),

  /** 删除串行控制台连接。不丢数据 */
  deleteConsoleConnection: (id: string, connId: string, region: string) =>
    http.del<{ ok: boolean }>(
      `/api/accounts/${encodeURIComponent(id)}/resources/console-connections/${encodeURIComponent(connId)}`,
      { query: { region, confirm: 'true' } }),

  /** 资源页：按账号汇总卷、公网 IP、控制台连接、VCN 与额度用量。后端缓存 2 分钟，refresh 绕过 */
  resources: (id: string, region?: string, refresh = false) =>
    http.get<D.AccountResourcesDTO>(`/api/accounts/${encodeURIComponent(id)}/resources`, {
      query: { region, refresh: refresh ? 'true' : undefined }
    }),

  parseConfig: (text: string) =>
    http.post<{ profiles: D.ConfigProfileDTO[] }>('/api/accounts/parse-config', { text }),

  checkDraft: (draft: {
    tenancyOcid: string; userOcid: string; fingerprint: string
    privateKeyPem: string; region: string; proxyUrl?: string
    /** 由服务端解析代理地址，带密码的 URL 不经过前端 */
    proxyId?: string
  }) => http.post<D.CheckResultDTO>('/api/accounts/check-draft', draft),
  /** 保存前对草稿凭据做权限自检，结果不落库 */
  checkDraftPermissions: (draft: {
    tenancyOcid: string; userOcid: string; fingerprint: string
    privateKeyPem: string; region: string; proxyUrl?: string
    /** 由服务端解析代理地址，带密码的 URL 不经过前端 */
    proxyId?: string
  }) =>
    http.post<{ report: D.PermReportDTO }>('/api/accounts/check-draft/permissions', draft)
}

/* ---------- 实例 ---------- */

export interface InstanceFilterInput {
  accountIds?: string[]
  regions?: string[]
  states?: string[]
  search?: string
  includeTerminated?: boolean
}

export type InstanceAction = 'START' | 'SOFTSTOP' | 'SOFTRESET' | 'STOP' | 'RESET'

export const instances = {
  list: (filter: InstanceFilterInput = {}) =>
    http.get<{ instances: D.InstanceDTO[]; sync: D.SyncStatusDTO }>('/api/instances', {
      query: {
        accountIds: filter.accountIds?.join(','),
        regions: filter.regions?.join(','),
        states: filter.states?.join(','),
        search: filter.search,
        includeTerminated: filter.includeTerminated ? 'true' : undefined
      }
    }),

  detail: (id: string) => http.get<D.InstanceDetailDTO>(`/api/instances/${encodeURIComponent(id)}`),

  /** 同步在后台任务里跑，结果（D.SyncReportDTO）在任务的 result 里 */
  sync: (accountId?: string) =>
    http.post<D.JobAcceptedDTO>('/api/instances/sync', undefined, { query: { accountId } }),

  /**
   * 返回的 lifecycleState 一定是过渡态（STARTING/STOPPING），不是终态。
   * 落定由 SSE 推送——这是后端刻意保证的语义，不要在前端"猜"成终态。
   */
  action: (id: string, action: InstanceAction, force = false) =>
    http.post<D.InstanceDTO>(
      `/api/instances/${encodeURIComponent(id)}/actions/${action}`,
      undefined,
      { query: { force: force ? 'true' : undefined } }
    ),

  rename: (id: string, displayName: string) =>
    http.patch<D.InstanceDTO>(`/api/instances/${encodeURIComponent(id)}`, { displayName }),

  setNote: (id: string, note: string) =>
    http.patch<D.InstanceDTO>(`/api/instances/${encodeURIComponent(id)}/note`, { note }),

  /** baseline 留空表示不改突发设置；改回独占传 BASELINE_1_1。 */
  reshape: (id: string, ocpus: number, memoryInGbs: number, baselineOcpuUtilization?: string) =>
    http.post<D.JobAcceptedDTO>(`/api/instances/${encodeURIComponent(id)}/reshape`,
      { ocpus, memoryInGbs, baselineOcpuUtilization }),

  /** 用镜像替换引导卷（重装系统）。confirm 必须等于实例名。 */
  replaceBootVolume: (id: string, body: {
    imageId: string
    bootVolumeGb?: number
    preserveBootVolume: boolean
    sshPublicKey?: string
    cloudInit?: string
    confirm: string
  }) =>
    http.post<D.JobAcceptedDTO>(`/api/instances/${encodeURIComponent(id)}/replace-boot-volume`, body),

  /** 终止需回传实例名。preserveBootVolume 决定引导卷是否保留。 */
  terminate: (id: string, confirmName: string, preserveBootVolume = false) =>
    http.del<D.JobAcceptedDTO>(`/api/instances/${encodeURIComponent(id)}`, {
      query: {
        confirm: confirmName,
        preserveBootVolume: preserveBootVolume ? 'true' : undefined
      }
    }),

  dismissError: (id: string) =>
    http.post<{ ok: boolean }>(`/api/instances/${encodeURIComponent(id)}/dismiss-error`),

  /** 后台任务，结果（D.ChangeIpDTO）在任务的 result 里 */
  /** vnicId 留空为主网卡，privateIpId 留空为主私网 IP；还没有公网 IP 时就是新分配一个 */
  changeIp: (id: string, opts?: string | {
    vnicId?: string
    privateIpId?: string
    allowReserved?: boolean
    confirm?: string
    expectPublicIpId?: string
    expectPublicIp?: string
  }) => {
    const params = typeof opts === 'string' ? { vnicId: opts } : (opts ?? {})
    const body: { expectPublicIpId?: string; expectPublicIp?: string } = {}
    if (params.expectPublicIpId !== undefined) body.expectPublicIpId = params.expectPublicIpId
    if (params.expectPublicIp !== undefined) body.expectPublicIp = params.expectPublicIp
    return http.post<D.JobAcceptedDTO>(
      `/api/instances/${encodeURIComponent(id)}/change-ip`,
      Object.keys(body).length > 0 ? body : undefined,
      {
      query: {
        confirm: params.confirm ?? 'true',
        vnicId: params.vnicId,
        privateIpId: params.privateIpId,
        allowReserved: params.allowReserved ? 'true' : undefined
      }
      }
    )
  },

  /** 将已有预留公网 IP 绑定到实例的指定私网 IP 槽（后台任务，结果 D.BindReservedIpDTO） */
  bindReservedIp: (id: string, body: {
    reservedIpId: string
    vnicId?: string
    privateIpId?: string
    expectPublicIpId?: string
    expectPublicIp?: string
  }) =>
    http.post<D.JobAcceptedDTO>(`/api/instances/${encodeURIComponent(id)}/bind-reserved-ip`, body, {
      query: { confirm: 'true' }
    }),

  /** 将网卡的主私网 IP 槽切回临时公网 IP（预留 IP 会无损解绑回空闲池，后台任务，结果 D.SwitchEphemeralIpDTO） */
  switchEphemeralIp: (id: string, body?: {
    vnicId?: string
    privateIpId?: string
    expectPublicIpId?: string
    expectPublicIp?: string
  }) =>
    http.post<D.JobAcceptedDTO>(`/api/instances/${encodeURIComponent(id)}/switch-ephemeral-ip`, body ?? {}, {
      query: { confirm: 'true' }
    }),

  /** 取消绑定实例指定私网 IP 槽的公网 IP（临时 IP 删除释放，预留 IP 无损解绑回空闲池） */
  unassignIp: (id: string, body?: {
    vnicId?: string
    privateIpId?: string
    expectPublicIpId?: string
    expectPublicIp?: string
  }) =>
    http.post<D.UnassignIpDTO>(`/api/instances/${encodeURIComponent(id)}/unassign-ip`, body ?? {}, {
      query: { confirm: 'true' }
    }),

  /** 为指定网卡创建一个辅助私网 IPv4 槽位（ipAddress 留空则自动分配） */
  createPrivateIp: (id: string, vnicId: string, body?: { displayName?: string; ipAddress?: string }) =>
    http.post<D.CreatePrivateIpDTO>(
      `/api/instances/${encodeURIComponent(id)}/vnics/${encodeURIComponent(vnicId)}/private-ips`,
      body ?? {}
    ),

  /** 释放（删除）指定网卡上的辅助私网 IP（如有预留公网 IP 会先无损解绑回空闲池） */
  deletePrivateIp: (id: string, vnicId: string, privateIpId: string) =>
    http.del<D.DeletePrivateIpDTO>(
      `/api/instances/${encodeURIComponent(id)}/vnics/${encodeURIComponent(vnicId)}/private-ips/${encodeURIComponent(privateIpId)}`,
      { query: { confirm: 'true' } }
    ),

  /** 给指定网卡再分配一个 IPv6，已有地址也照样新分配。结果（D.EnableIpv6DTO）在任务里 */
  addIpv6: (id: string, vnicId: string) =>
    http.post<D.JobAcceptedDTO>(
      `/api/instances/${encodeURIComponent(id)}/vnics/${encodeURIComponent(vnicId)}/ipv6`),

  /** 删除实例网卡上的一个 IPv6 地址，后台任务 */
  removeIpv6: (id: string, address: string) =>
    http.del<{ job: D.JobDTO }>(`/api/instances/${encodeURIComponent(id)}/ipv6`, {
      query: { address, confirm: 'true' }
    }),

  enableIpv6: (id: string) =>
    http.post<D.JobAcceptedDTO>(`/api/instances/${encodeURIComponent(id)}/enable-ipv6`),

  /** 添加附属网卡。后台任务会一直等到网卡落定，期间仍会推 instance.network */
  attachVnic: (id: string, body: D.AttachVnicRequest) =>
    http.post<D.JobAcceptedDTO>(`/api/instances/${encodeURIComponent(id)}/vnics`, body),

  /** 分离附属网卡。网卡上的临时公网 IP 随之释放，后端要求 confirm=true */
  detachVnic: (id: string, attachmentId: string) =>
    http.del<D.JobAcceptedDTO>(
      `/api/instances/${encodeURIComponent(id)}/vnics/${encodeURIComponent(attachmentId)}`,
      { query: { confirm: 'true' } }),

  metrics: (id: string, hours = 6, metrics?: string[]) =>
    http.get<D.MetricsDTO>(`/api/instances/${encodeURIComponent(id)}/metrics`, {
      query: { hours, metrics: metrics?.join(',') }
    }),

  traffic: (id: string) =>
    http.get<D.InstanceTrafficDTO>(`/api/instances/${encodeURIComponent(id)}/traffic`),

  // publicKey 是必传的：Oracle 用它给串行控制台鉴权。
  // 这个参数一度漏掉，后端收到空 body 只能报「请求内容格式有误: EOF」——
  // 而前端明明刚校验过公钥非空，报错信息和实际原因对不上，很难查。
  console: (id: string, publicKey: string) =>
    http.post<D.ConsoleConnectionDTO>(
      `/api/instances/${encodeURIComponent(id)}/console`,
      { publicKey }
    ),

  bulk: (ids: string[], action: InstanceAction, force = false) =>
    http.post<D.JobAcceptedDTO>('/api/instances/bulk', { instanceIds: ids, action, force })
}

/* ---------- 创建实例 ---------- */

export interface LaunchInput {
  accountId: string
  region: string
  availabilityDomain?: string
  displayName: string
  shape: string
  ocpus: number
  memoryInGbs: number
  baselineOcpuUtilization?: string
  imageId: string
  bootVolumeGb?: number
  subnetId?: string
  autoCreateNetwork?: boolean
  assignPublicIp?: boolean
  enableIpv6?: boolean
  sshPublicKey?: string
  cloudInit?: string
}

export const launch = {
  presets: () => http.get<{ presets: D.LaunchPresetDTO[] }>('/api/launch/presets'),

  availabilityDomains: (accountId: string, region?: string) =>
    http.get<{ availabilityDomains: D.AvailabilityDomainDTO[] }>('/api/launch/availability-domains', {
      query: { accountId, region }
    }),

  shapes: (accountId: string, region?: string, availabilityDomain?: string) =>
    http.get<{ shapes: D.ShapeDTO[] }>('/api/launch/shapes', {
      query: { accountId, region, availabilityDomain }
    }),

  /** shape 过滤是必要的：ARM 与 x86 的镜像不通用。 */
  images: (accountId: string, region?: string, shape?: string, os?: string) =>
    http.get<{ images: D.ImageDTO[] }>('/api/launch/images', {
      query: { accountId, region, shape, os }
    }),

  /** 创建在后台任务里跑，任务会一直等到实例 RUNNING */
  create: (input: LaunchInput) => http.post<D.JobAcceptedDTO>('/api/launch', input)
}

/* ---------- 网络 ---------- */

export const network = {
  vcns: (accountId: string, region?: string, opts?: { signal?: AbortSignal }) =>
    http.get<{ vcns: D.VcnDTO[] }>('/api/network/vcns', { query: { accountId, region }, signal: opts?.signal }),

  subnets: (accountId: string, region?: string, vcnId?: string, opts?: { signal?: AbortSignal }) =>
    http.get<{ subnets: D.SubnetDTO[] }>('/api/network/subnets', {
      query: { accountId, region, vcnId },
      signal: opts?.signal
    }),

  securityLists: (accountId: string, region?: string, vcnId?: string, opts?: { signal?: AbortSignal }) =>
    http.get<{ securityLists: D.SecurityListDTO[] }>('/api/network/security-lists', {
      query: { accountId, region, vcnId },
      signal: opts?.signal
    }),

  /**
   * 整体替换语义，不是增量追加。
   * 必须先读出完整规则集再整体提交，否则未提交的规则会被静默删掉。
   */
  updateSecurityList: (
    id: string, accountId: string, region: string,
    ingress: D.IngressRuleDTO[], egress: D.EgressRuleDTO[],
    confirm = false
  ) => http.put<D.SecurityListDTO>(`/api/network/security-lists/${id}`, { ingress, egress }, {
    query: { accountId, region, confirm: confirm ? 'true' : undefined }
  }),

  ruleTemplates: () => http.get<{ templates: D.RuleTemplateDTO[] }>('/api/network/rule-templates'),

  publicIps: (accountId: string, region?: string, scope?: string, opts?: { signal?: AbortSignal }) =>
    http.get<{ publicIps: D.PublicIpDTO[] }>('/api/network/public-ips', {
      query: { accountId, region, scope },
      signal: opts?.signal
    }),

  createReservedIp: (accountId: string, region: string, displayName?: string) =>
    http.post<D.PublicIpDTO>('/api/network/reserved-ips', { displayName: displayName || undefined }, {
      query: { accountId, region }
    }),

  unbindReservedIp: (id: string, accountId: string, region: string) =>
    http.post<D.PublicIpDTO>(`/api/network/reserved-ips/${encodeURIComponent(id)}/unbind`, undefined, {
      query: { accountId, region, confirm: 'true' }
    }),

  ensure: (accountId: string, region?: string, ipv6 = false) =>
    http.post<D.JobAcceptedDTO>('/api/network/ensure', undefined, {
      query: { accountId, region, ipv6: ipv6 ? 'true' : undefined }
    })
}

/* ---------- 存储 ---------- */

export const storage = {
  bootVolumes: (accountId: string, region?: string, availabilityDomain?: string, opts?: { signal?: AbortSignal }) =>
    http.get<{ bootVolumes: D.BootVolumeDTO[] }>('/api/storage/boot-volumes', {
      query: { accountId, region, availabilityDomain },
      signal: opts?.signal
    }),

  updateBootVolume: (
    id: string, accountId: string, region: string,
    patch: { displayName?: string; sizeInGbs?: number; vpusPerGb?: number }
  ) => http.patch<D.JobAcceptedDTO>(
    `/api/storage/boot-volumes/${id}`, patch, { query: { accountId, region } }
  ),

  volumes: (accountId: string, region?: string, opts?: { signal?: AbortSignal }) =>
    http.get<{ volumes: D.VolumeDTO[] }>('/api/storage/volumes', {
      query: { accountId, region },
      signal: opts?.signal
    }),

  updateVolume: (
    id: string, accountId: string, region: string,
    patch: { displayName?: string; sizeInGbs?: number; vpusPerGb?: number }
  ) => http.patch<D.JobAcceptedDTO>(
    `/api/storage/volumes/${id}`, patch, { query: { accountId, region } }
  ),

  detachBootVolume: (attachmentId: string, accountId: string, region: string) =>
    http.post<{ ok: boolean }>('/api/storage/boot-volume-attachments/detach', undefined, {
      query: { accountId, region, attachmentId }
    }),

  attachBootVolume: (accountId: string, region: string, instanceId: string, bootVolumeId: string) =>
    http.post<{ ok: boolean }>('/api/storage/boot-volume-attachments/attach', undefined, {
      query: { accountId, region, instanceId, bootVolumeId }
    }),

  /**
   * 把卷挂到实例上当**数据盘**（不是引导卷）。
   * volumeId 可以是引导卷的 OCID——救援模式就是这么把坏机器的系统盘挂到好机器上改文件的。
   */
  attachVolume: (
    accountId: string, region: string, instanceId: string, volumeId: string, displayName?: string
  ) => http.post<{ ok: boolean; notice: string }>('/api/storage/volume-attachments/attach', undefined, {
    query: { accountId, region, instanceId, volumeId, displayName }
  }),

  detachVolume: (attachmentId: string, accountId: string, region: string) =>
    http.post<{ ok: boolean; notice: string }>('/api/storage/volume-attachments/detach', undefined, {
      query: { accountId, region, attachmentId }
    })
}

/* ---------- 后台任务 ---------- */

/**
 * 长耗时操作（创建实例、换 IP、改配置……）提交后立刻返回任务，
 * 进度经 SSE 的 job.updated 推送，这里只用于首屏加载与管理。
 */
export const jobs = {
  list: (activeOnly = false) =>
    http.get<{ jobs: D.JobDTO[] }>('/api/jobs', { query: { status: activeOnly ? 'active' : undefined } }),

  get: (id: string) => http.get<D.JobDTO>(`/api/jobs/${encodeURIComponent(id)}`),

  /** 只能取消排队中的任务；已开始执行的会返回 409 */
  cancel: (id: string) => http.post<{ ok: boolean }>(`/api/jobs/${encodeURIComponent(id)}/cancel`),

  remove: (id: string) => http.del<{ ok: boolean }>(`/api/jobs/${encodeURIComponent(id)}`),

  clearFinished: () => http.post<{ deleted: number }>('/api/jobs/clear')
}

/* ---------- 容量守候（抢机） ---------- */

export const hunt = {
  list: () => http.get<{ tasks: D.HuntTaskDTO[]; limits: D.HuntLimitsDTO }>('/api/hunt'),

  create: (input: D.CreateHuntInput) =>
    http.post<{ task: D.HuntTaskDTO; notice: string }>('/api/hunt', input),

  pause: (id: string) => http.post<{ task: D.HuntTaskDTO }>(`/api/hunt/${id}/pause`),
  resume: (id: string) => http.post<{ task: D.HuntTaskDTO }>(`/api/hunt/${id}/resume`),
  remove: (id: string) => http.del<{ ok: boolean; notice: string }>(`/api/hunt/${id}`)
}

/* ---------- 容量监控 ---------- */

export const capacity = {
  list: () => http.get<{ watches: D.CapacityWatchDTO[]; probeIntervalSeconds: number }>('/api/capacity'),

  /** 立刻查一次，不落库。手动查询用。 */
  probe: (input: D.CapacityProbeInput) =>
    http.post<D.CapacityProbeResult>('/api/capacity/probe', input),

  create: (input: D.CapacityProbeInput) =>
    http.post<{ watch: D.CapacityWatchDTO; notice: string }>('/api/capacity', input),

  enable: (id: string) => http.post<{ watch: D.CapacityWatchDTO }>(`/api/capacity/${id}/enable`),
  disable: (id: string) => http.post<{ watch: D.CapacityWatchDTO }>(`/api/capacity/${id}/disable`),
  remove: (id: string) => http.del<{ ok: boolean }>(`/api/capacity/${id}`)
}

/* ---------- 配额 / 总览 / 审计 ---------- */

export const insights = {
  overview: () => http.get<D.OverviewDTO>('/api/overview'),

  quota: (accountId?: string, refresh = false) =>
    http.get<{ quotas: D.AccountQuotaDTO[] }>('/api/quota', {
      query: { accountId, refresh: refresh ? 'true' : undefined }
    }),

  audit: (filter: { accountId?: string; action?: string; limit?: number; beforeId?: number } = {}) =>
    http.get<{ entries: D.AuditEntryDTO[]; hasMore: boolean; total?: number }>(
      '/api/audit', { query: filter }),

  regions: () => http.get<{ regions: string[] }>('/api/regions')
}

/* ---------- 通知与设置 ---------- */

export const notifications = {
  list: () => http.get<{ channels: D.ChannelDTO[]; kinds: D.ChannelKindDTO[] }>('/api/notifications/channels'),

  events: () => http.get<{ events: D.NotifyEventDTO[] }>('/api/notifications/events'),

  create: (input: { kind: string; name: string; config: Record<string, string>; events: string[] }) =>
    http.post<D.ChannelDTO>('/api/notifications/channels', input),

  update: (id: string, patch: {
    name?: string; config?: Record<string, string>; events?: string[]; enabled?: boolean
  }) => http.patch<D.ChannelDTO>(`/api/notifications/channels/${id}`, patch),

  remove: (id: string) => http.del<{ ok: boolean }>(`/api/notifications/channels/${id}`),

  /** 始终返回 200，成功与否看 ok 字段。 */
  test: (id: string) => http.post<{ ok: boolean; error?: string }>(`/api/notifications/channels/${id}/test`)
}

export const settings = {
  get: () => http.get<D.SettingsDTO>('/api/settings'),

  update: (patch: Partial<D.SettingsDTO>) =>
    http.patch<{ settings: D.SettingsDTO; notice: string }>('/api/settings', patch)
}

/* ---------- 账单 ---------- */

export const billing = {
  list: (refresh = false) =>
    http.get<D.BillingListDTO>('/api/billing', {
      query: { refresh: refresh ? 'true' : undefined }
    }),

  detail: (accountId: string, days = 30, refresh = false) =>
    http.get<D.BillingDetailDTO>(`/api/billing/${accountId}`, {
      query: { days, refresh: refresh ? 'true' : undefined }
    }),

  egress: (accountId: string, refresh = false) =>
    http.get<D.BillingEgressDTO>(`/api/billing/${accountId}/egress`, {
      query: { refresh: refresh ? 'true' : undefined }
    })
}

/* ---------- 代理池 ---------- */

export const proxies = {
  list: () => http.get<D.ProxyListDTO>('/api/proxies'),

  /** dryRun 为真时只解析不落库，用于导入前预览 */
  import: (text: string, dryRun = false) =>
    http.post<D.ProxyImportResultDTO>('/api/proxies/import', { text, dryRun }),

  update: (id: string, patch: { label?: string; enabled?: boolean; password?: string }) =>
    http.patch<{ proxy: D.ProxyDTO }>(`/api/proxies/${id}`, patch),

  remove: (id: string) => http.del<{ ok: boolean }>(`/api/proxies/${id}`),

  /** proxyId 为空串表示解绑，回到本机直连 */
  bind: (accountId: string, proxyId: string) =>
    http.post<{ ok: boolean }>('/api/proxies/bind', { accountId, proxyId }),

  /** 不传 id 时检测全部 */
  check: (id?: string) =>
    http.post<{ results: D.ProxyCheckRowDTO[] }>(
      id ? `/api/proxies/${id}/check` : '/api/proxies/check')
}

/* ---------- 身份域密码策略 ---------- */

export const passwordPolicy = {
  get: (accountId: string) =>
    http.get<D.PasswordPolicyResultDTO>(`/api/accounts/${accountId}/password-policy`),

  /** days 为 null 且 disable 为真时尝试取消过期 */
  set: (accountId: string, input: { days?: number | null; disable?: boolean }) =>
    http.patch<D.PasswordPolicyResultDTO>(
      `/api/accounts/${accountId}/password-policy`, input)
}
