<script setup lang="ts">
/** §4.4.4 创建实例向导（520）：账号 → 区域·AD → 规格 → 镜像 → 网络 → 初始化 */
import { t } from '@/i18n'
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { useStore } from '@/store'
import { acctColor } from '@/lib/format'
import { baselineOptions, baselineText, shortAd } from '@/lib/adapt'
import { ALWAYS_FREE } from '@/lib/freetier'
import {
  launch as launchApi, hunt as huntApi, insights, network, errorText,
  type AvailabilityDomainDTO, type ImageDTO, type LaunchPresetDTO, type ShapeDTO,
  type SubnetDTO
} from '@/api'
import AppDrawer from '@/components/AppDrawer.vue'
import DrawerBody from '@/components/DrawerBody.vue'
import SectionCard from '@/components/SectionCard.vue'
import SwitchRow from '@/components/SwitchRow.vue'
import QuotaMeter from '@/components/QuotaMeter.vue'
import KeyValueList from '@/components/KeyValueList.vue'
import EmptyState from '@/components/EmptyState.vue'
import SkeletonRows from '@/components/SkeletonRows.vue'
import CheckList from '@/components/CheckList.vue'
import SelectMenu from '@/components/SelectMenu.vue'

const { state, accountById, closeDrawer, launchInstance, ask, toast, toastError } = useStore()
const router = useRouter()

const STEPS = computed(() => t.createInst.steps)

/**
 * 立即创建 vs 容量守候。
 *
 * 共用同一套表单而不是再写一份：参数完全一致，两套表单必然会漂移——
 * 一边加了字段另一边忘了，结果是守候抢到的机器配置和预期不符，
 * 而且要等到抢到那一刻才暴露。
 */
const mode = ref<'now' | 'hunt'>('now')

const huntForm = reactive({
  intervalSeconds: 60,
  expiresInHours: 168,
  maxAttempts: 0,
  // 默认开。容量报告是只读接口，LaunchInstance 才是 Oracle 风控盯的那个——
  // 用一次只读换掉一次创建，是这里性价比最高的一处。
  precheckCapacity: true
})

/** 低于这个值就该警告。和后端 huntsvc.WarnIntervalSeconds 对齐。 */
const WARN_INTERVAL = 60
/**
 * 硬下限。开局用 30 兜底，挂载后以 /api/hunt 返回的值为准。
 *
 * 不写死是因为这个数只有后端说了算（huntsvc.MinIntervalSeconds）。
 * 前端另存一份，后端哪天抬到 60，这里会照旧放行 30，
 * 还会显示一句「提交后会被抬到 30 秒」——那时它是错的。
 */
const minInterval = ref(30)

const intervalTooFast = computed(() => huntForm.intervalSeconds < WARN_INTERVAL)

/**
 * 任务时长的快捷选项。
 *
 * 之前是个裸的小时输入框，于是出现了"577 小时"这种没人能读懂的值——
 * 用户想选的是"大概三周"，却得自己乘一遍。这类参数的自然单位是天和月，
 * 不是小时。自定义仍然保留：真要填 577 也随他。
 */
const DURATION_PRESETS = computed(() => [
  { hours: 24, label: t.createInst.dur1d },
  { hours: 72, label: t.createInst.dur3d },
  { hours: 168, label: t.createInst.dur1w },
  { hours: 336, label: t.createInst.dur2w },
  { hours: 720, label: t.createInst.dur1m },
  { hours: 2160, label: t.createInst.dur3m }
])

const customDuration = ref(false)

/** 把小时数说成人话。确认摘要和自定义输入的回显都用它。 */
function durationText(hours: number): string {
  if (hours <= 0) return '—'
  const preset = DURATION_PRESETS.value.find(p => p.hours === hours)
  if (preset) return preset.label
  if (hours < 48) return t.createInst.hours(hours)
  const days = Math.round(hours / 24)
  if (days < 60) return t.createInst.days(days)
  return t.createInst.aboutMonths(Math.round(days / 30))
}

function pickDuration(hours: number) {
  huntForm.expiresInHours = hours
  customDuration.value = false
}

const intervalHint = computed(() => {
  const n = huntForm.intervalSeconds
  if (n < minInterval.value) return t.createInst.belowFloor(minInterval.value)
  if (n < WARN_INTERVAL) return t.createInst.aggressive
  if (n <= 180) return t.createInst.recommended
  return t.createInst.conservative
})
const step = ref(0)
const submitting = ref(false)

const usableAccounts = computed(() =>
  state.accounts.filter(a => a.status !== 'error' && a.status !== 'disabled')
)

const form = reactive({
  accountId: usableAccounts.value[0]?.id ?? state.accounts[0]?.id ?? '',
  region: '',
  ad: '',
  shape: 'VM.Standard.A1.Flex',
  // 跟着 ALWAYS_FREE 走，不写死。2026-06-15 起 ARM 从 4/24 砍到 2/12，
  // 默认给 4/24 等于把用户新建的机器直接送进 Oracle 的回收队列。
  ocpu: ALWAYS_FREE.armOcpus as number,
  memGb: ALWAYS_FREE.armMemoryGB as number,
  /** 突发基线，空串表示不突发 */
  baseline: '',
  imageId: '',
  bootGb: 50,
  autoVcn: true,
  /** 空串表示「自动处理」，否则是用户选中的已有子网 */
  subnetId: '',
  publicIp: true,
  ipv6: false,
  name: '',
  sshKey: '',
  cloudInit: ''
})

/* ---------- 远端选项 ---------- */

const presets = ref<LaunchPresetDTO[]>([])
const ads = ref<AvailabilityDomainDTO[]>([])
const shapes = ref<ShapeDTO[]>([])
const images = ref<ImageDTO[]>([])
const subnets = ref<SubnetDTO[]>([])
const loadingSubnets = ref(false)
/** 上限为 0 表示「读不到」或「不设上限」，两种情况都不拦。 */
const quota = reactive({
  ocpuUsed: 0, ocpuLimit: 0,
  memUsed: 0, memLimit: 0,
  blockUsed: 0, blockLimit: 0
})

const loadingAds = ref(false)
const loadingImages = ref(false)
const optionError = ref('')

const account = computed(() => accountById(form.accountId))
const region = computed(() => form.region || account.value.regions[0] || '')

const selectedShape = computed(() => shapes.value.find(s => s.shape === form.shape))

/**
 * 当前可用域实际提供的规格名。
 *
 * 空集有两种含义——还没查到，或查询失败。两种情况下都**不做**可用性判断：
 * 误把所有预设标成不可用，比漏拦一次糟糕得多。
 */
const availableShapes = computed(() => new Set(shapes.value.map(s => s.shape)))

/**
 * 预设的规格在当前可用域不存在。
 *
 * 预设是一张静态表（后端 launchPresets），不知道任何区域的实际情况；
 * 而规格列表是实时查 OCI 的。两者不对一遍，用户就会在新区域点中
 * 「免费额度 AMD」——E2 是 2018 年那代硬件，新区域普遍没有部署——
 * 然后一路走到最后一步才被 Oracle 拒掉。
 *
 * 这跟第 4 步拦「子网禁公网 IP 却要分配公网 IP」是同一类判断：
 * 创建时必然失败的组合，不该等到点下去才说。
 */
function presetUnavailable(p: LaunchPresetDTO): boolean {
  if (availableShapes.value.size === 0) return false
  return !availableShapes.value.has(p.shape)
}

/** 已选规格在当前可用域不存在。选完规格再回头改区域 / AD 时最容易撞上。 */
const shapeUnavailable = computed(() =>
  !!form.shape && availableShapes.value.size > 0 && !availableShapes.value.has(form.shape))
const isFlexible = computed(() => selectedShape.value?.isFlexible ?? form.shape.includes('.Flex'))

/**
 * 账号配额只读了 ARM（A1）那一项，其余规格的配额这里不知道。
 * 配额条与超额拦截只对 A1 生效；别的规格交给 Oracle 在创建时判断。
 */
const isArm = computed(() => form.shape.includes('A1.Flex'))

/** 永久免费额度只覆盖这两种规格；选了别的就要说清会产生费用。 */
const FREE_SHAPES = new Set(['VM.Standard.A1.Flex', 'VM.Standard.E2.1.Micro'])
const isFreeShape = computed(() => FREE_SHAPES.has(form.shape))

/**
 * 「全部规格」下拉：当前可用域实际提供的规格，按系列分组。
 * 系列取规格名去掉末段（VM.Standard.E4.Flex → VM.Standard），裸金属与 GPU 自然分开。
 */
const shapeGroups = computed(() => {
  const groups = new Map<string, { value: string; label: string }[]>()
  for (const sh of [...shapes.value].sort((a, b) => a.shape.localeCompare(b.shape))) {
    const family = sh.shape.split('.').slice(0, 2).join('.')
    const spec = sh.isFlexible
      ? t.createInst.flexOcpu(sh.ocpuOptions?.min ?? 1, sh.ocpuOptions?.max ?? '?')
      : `${sh.ocpus} OCPU · ${sh.memoryInGBs} GB`
    const free = FREE_SHAPES.has(sh.shape) ? t.createInst.freeTag : ''
    const label = `${sh.shape} · ${spec}${sh.processorDescription ? ` · ${sh.processorDescription}` : ''}${free}`
    const list = groups.get(family) ?? []
    list.push({ value: sh.shape, label })
    groups.set(family, list)
  }
  return [...groups].map(([label, options]) => ({ label, options }))
})

/** 当前规格可选的突发档位；只有「不突发」一项时说明该规格不支持突发。 */
const burstOptions = computed(() => [{ label: '', options: baselineOptions(selectedShape.value?.baselineOcpuUtilizations) }])
const canBurst = computed(() => burstOptions.value[0].options.length > 1)

/** 选中一个规格：弹性规格从 1 OCPU 起步，固定规格直接取它的配置。 */
function pickShape(name: string) {
  const sh = shapes.value.find(x => x.shape === name)
  if (!sh) return
  form.shape = sh.shape
  form.baseline = ''
  if (sh.isFlexible) {
    const minOcpu = Math.max(1, Math.ceil(sh.ocpuOptions?.min ?? 1))
    form.ocpu = minOcpu
    const perOcpu = Math.min(sh.memoryOptions?.maxPerOcpuInGBs ?? 6, 6)
    form.memGb = Math.max(sh.memoryOptions?.minInGBs ?? 1, minOcpu * perOcpu)
  } else {
    form.ocpu = sh.ocpus
    form.memGb = sh.memoryInGBs
  }
  void loadImages()
}

/** 每 OCPU 的内存上限。取不到规格元数据时退回 A1.Flex 的 6 GB。 */
const maxPerOcpu = computed(() => selectedShape.value?.memoryOptions?.maxPerOcpuInGBs ?? 6)
const maxOcpu = computed(() => selectedShape.value?.ocpuOptions?.max ?? (isFlexible.value ? 4 : 1))
const maxMem = computed(() =>
  Math.min(form.ocpu * maxPerOcpu.value, selectedShape.value?.memoryOptions?.maxInGBs ?? 24)
)
const minOcpu = computed(() => Math.max(1, Math.ceil(selectedShape.value?.ocpuOptions?.min ?? 1)))
/** 内存下限：规格的总下限与「每 OCPU 下限 × OCPU」取大。 */
const minMem = computed(() => {
  const m = selectedShape.value?.memoryOptions
  return Math.max(1, m?.minInGBs ?? 1, Math.ceil((m?.minPerOcpuInGBs ?? 0) * form.ocpu))
})

const remainingOcpu = computed(() => Math.max(0, quota.ocpuLimit - quota.ocpuUsed))
const remainingMem = computed(() => Math.max(0, quota.memLimit - quota.memUsed))

/**
 * 引导卷滑块的上限。
 *
 * 原先写死 200 —— 那是**永久免费的块存储总额**，不是单卷上限，两个方向都不对：
 * 升级号被无理由地卡在 200 GB，免费号则是"几台加起来 200"，
 * 拿单卷 200 当上限根本没约束到总量。
 *
 * 现在按账号剩余的块存储配额算。读不到或不设上限时退回界面刻度上限——
 * OCI 单卷真实上限是 32 TB，做成滑块没法用。
 */
const SLIDER_MAX_BOOT_GB = 1024

const maxBootGb = computed(() => {
  if (!quota.blockLimit) return SLIDER_MAX_BOOT_GB
  const remaining = Math.max(0, quota.blockLimit - quota.blockUsed)
  // 至少给 50：Oracle 的引导卷下限就是 50，比它还小的滑块没有意义。
  return Math.max(50, Math.min(SLIDER_MAX_BOOT_GB, remaining))
})

/** 配额未知（limit 为 0）时不拦——总比因为读不到配额就完全用不了强。 */
const overQuota = computed(() => {
  if (!isArm.value || quota.ocpuLimit === 0) return false
  return form.ocpu > remainingOcpu.value || form.memGb > remainingMem.value
})

const canNext = computed(() => {
  if (step.value === 0) return !!form.accountId
  if (step.value === 1) return !!region.value && !!form.ad
  // 规格在当前可用域不存在时必然创建失败，和超配额一样在这里就拦住。
  if (step.value === 2) return !overQuota.value && !shapeUnavailable.value
  if (step.value === 3) return !!form.imageId
  // 子网禁公网 IP 却又要分配公网 IP，创建时必然失败，不如在这里就拦住。
  if (step.value === 4) return !subnetConflict.value
  if (step.value === 5) return form.name.trim().length > 0
  return true
})

/* ---------- 加载 ---------- */

/** 守候的间隔下限只有后端说了算，取回来覆盖兜底值。 */
async function loadHuntLimits() {
  try {
    const { limits } = await huntApi.list()
    if (limits?.minIntervalSeconds > 0) minInterval.value = limits.minIntervalSeconds
  } catch {
    // 取不到就用兜底的 30，提交时后端还会再夹一次。
  }
}

async function loadPresets() {
  try {
    presets.value = (await launchApi.presets()).presets
  } catch {
    // 预设只是快捷方式，读不到不影响手动配置。
  }
}

async function loadQuota() {
  if (!form.accountId) return
  try {
    const { quotas } = await insights.quota(form.accountId)
    const items = quotas[0]?.items ?? []
    // 按 key 取，不要匹配 name。
    //
    // name 是 Oracle 的限额名，会变；key 是后端给的稳定语义标识，
    // 存在的意义就是隔断这层耦合。这里原先匹配的是
    // 'standard-a1-core-count'，而后端返回的是
    // 'standard-a1-core-regional-count' —— 差一个 -regional，
    // 于是 limit 恒为 0，overQuota 在 limit 为 0 时直接放行，
    // 整个配额保护静默失效，界面上还一直显示"剩余 0 OCPU"。
    const find = (key: string) => items.find(i => i.key === key && i.known)
    const cores = find('ocpu')
    const mem = find('memory')
    const block = find('block')
    quota.ocpuUsed = cores?.used ?? 0
    quota.ocpuLimit = cores?.unlimited ? 0 : (cores?.limit ?? 0)
    quota.memUsed = mem?.used ?? 0
    quota.memLimit = mem?.unlimited ? 0 : (mem?.limit ?? 0)
    quota.blockUsed = block?.used ?? 0
    // unlimited 用 0 表示"不设上限"，与"读不到"共用同一条放行分支。
    quota.blockLimit = block?.unlimited ? 0 : (block?.limit ?? 0)
  } catch {
    quota.ocpuLimit = 0
    quota.memLimit = 0
    quota.blockLimit = 0
  }
}

/**
 * 远端选项的请求代次。
 *
 * 换账号或换区域时，上一轮的请求还在路上。它晚回来的话会把**上一个账号**
 * 的可用域写进表单，再拿这个可用域去新账号的区域查规格——可用域名带着
 * 租户前缀，别的租户的名字 Oracle 一律回 404 NotAuthorizedOrNotFound。
 * 表现就是：切一下账号，抽屉顶上冒出一句"未授权或不存在"。
 */
let optionSeq = 0

async function loadRegionOptions() {
  if (!form.accountId || !region.value) return

  const seq = ++optionSeq
  const accountId = form.accountId
  const regionName = region.value
  loadingAds.value = true
  optionError.value = ''
  try {
    // 先定可用域，再按可用域查规格——不能并发。
    //
    // 规格是**按可用域**而非按区域提供的：同一个区域里，E2.1.Micro 只存在于
    // 其中一个可用域（Oracle 对永久免费资源的明确限制）。只按区域查会把
    // 「区域里有、但这个 AD 没有」的规格也列进来，用户选了要到提交才失败。
    const adResult = await launchApi.availabilityDomains(accountId, regionName)
    if (seq !== optionSeq) return
    ads.value = adResult.availabilityDomains
    if (!ads.value.some(a => a.name === form.ad)) {
      form.ad = ads.value[0]?.name ?? ''
    }
    await loadShapes()
  } catch (err) {
    if (seq !== optionSeq) return
    optionError.value = t.createInst.adsFailed(errorText(err))
    ads.value = []
    shapes.value = []
    shapesKey = ''
  } finally {
    if (seq === optionSeq) loadingAds.value = false
  }
}

/**
 * shapes 当前对应的 (账号, 区域, 可用域)。用来跳过重复查询。
 *
 * 需要它是因为有两条路都会触发加载：loadRegionOptions 定完 AD 后显式调一次，
 * 而它给 form.ad 赋值本身又会触发 watch。不去重的话每次换区域都会对 Oracle
 * 发两次一模一样的请求。
 */
let shapesKey = ''

/** 查当前可用域实际提供的规格。换 AD 要重查——各 AD 的硬件不一定一样。 */
async function loadShapes() {
  if (!form.accountId || !region.value) return
  const key = `${form.accountId}|${region.value}|${form.ad}`
  if (key === shapesKey) return
  shapesKey = key
  // 可用域必须属于当前列表。它不在列表里，说明 ads 还是上一个账号的，
  // 这时去查只会拿到 404——等本轮可用域回来再说。
  if (form.ad && !ads.value.some(a => a.name === form.ad)) {
    shapesKey = ''
    return
  }
  try {
    const { shapes: list } = await launchApi.shapes(
      form.accountId, region.value, form.ad || undefined)
    if (key !== shapesKey) return
    shapes.value = list
  } catch (err) {
    if (key !== shapesKey) return
    optionError.value = t.createInst.shapesFailed(errorText(err))
    // 查不到就留空。下面的可用性判断会因此全部放行——
    // 拦不住总好过把所有预设都误标成不可用。
    shapes.value = []
    // 失败不该被缓存住：用户重试时要能真的再查一次。
    shapesKey = ''
  }
}

/**
 * 镜像必须按 shape 过滤：ARM 与 x86 的镜像不通用，
 * 不过滤会让用户选到一个根本起不来的镜像。
 */
async function loadImages() {
  if (!form.accountId || !region.value || !form.shape) return

  const key = `${form.accountId}|${region.value}|${form.shape}`
  loadingImages.value = true
  try {
    const { images: list } = await launchApi.images(form.accountId, region.value, form.shape)
    // 期间换了账号、区域或规格：这批镜像已经不适用了。
    if (key !== `${form.accountId}|${region.value}|${form.shape}`) return
    images.value = list
    if (!list.some(i => i.id === form.imageId)) {
      // 默认选 Ubuntu：社区里绝大多数教程都基于它。
      const ubuntu = list.find(i => i.operatingSystem.toLowerCase().includes('ubuntu'))
      form.imageId = (ubuntu ?? list[0])?.id ?? ''
    }
  } catch (err) {
    if (key !== `${form.accountId}|${region.value}|${form.shape}`) return
    optionError.value = t.createInst.imagesFailed(errorText(err))
    images.value = []
  } finally {
    loadingImages.value = false
  }
}

/**
 * 列出该区域已有的子网，让用户可以直接复用。
 *
 * 之前这一步只有一个「自动创建」开关：关掉它就必须自己指定 subnetId，
 * 而界面根本没给指定的地方——等于这个开关只有开着才能用。
 */
async function loadSubnets() {
  if (!form.accountId || !region.value) return
  const key = `${form.accountId}|${region.value}`
  loadingSubnets.value = true
  try {
    const { subnets: list } = await network.subnets(form.accountId, region.value)
    if (key !== `${form.accountId}|${region.value}`) return
    subnets.value = (list ?? []).filter(sn => sn.lifecycleState === 'AVAILABLE')
    // 选中的子网如果已经不在了（换了区域或账号），退回自动处理。
    if (form.subnetId && !subnets.value.some(sn => sn.id === form.subnetId)) {
      pickSubnet('')
    }
  } catch {
    // 读不到子网不该挡住创建流程——自动处理那条路依然可用。
    subnets.value = []
  } finally {
    loadingSubnets.value = false
  }
}

function pickSubnet(id: string) {
  form.subnetId = id
  // 选了具体子网就不该再自动建网，两者是互斥的。
  form.autoVcn = id === ''
}

/** 选中的子网禁止公网 IP，却又勾了分配公网 IPv4——这个组合创建时必失败。 */
const subnetConflict = computed(() => {
  if (!form.subnetId || !form.publicIp) return ''
  const sn = subnets.value.find(x => x.id === form.subnetId)
  if (!sn?.prohibitPublicIpOnVnic) return ''
  return t.createInst.subnetConflict(sn.displayName)
})

function onOcpu(v: number) {
  form.ocpu = v
  if (form.memGb > v * maxPerOcpu.value) form.memGb = v * maxPerOcpu.value
  if (form.memGb < minMem.value) form.memGb = minMem.value
}

function pickPreset(p: LaunchPresetDTO) {
  form.shape = p.shape
  form.baseline = ''
  form.ocpu = p.ocpus
  form.memGb = p.memoryInGbs
  form.bootGb = p.bootGb
  void loadImages()
}

const imageLabel = (im: ImageDTO) =>
  im.displayName || `${im.operatingSystem} ${im.operatingSystemVersion}`

/* ---------- 镜像分组与收敛 ---------- */

/** 当前选中的系统族，'' 表示全部。 */
const osFilter = ref('')
/** 同一版本只保留最新那次构建。 */
const latestOnly = ref(true)

/**
 * 去掉镜像名末尾的构建日期，得到"同一版本"的键。
 *
 *   Canonical-Ubuntu-24.04-2026.06.29-0  →  Canonical-Ubuntu-24.04
 *
 * 匹配不上就退回完整名字（自定义镜像不遵守这套命名），此时不会被合并，
 * 也就不会误伤。
 */
function imageFamily(im: ImageDTO): string {
  const name = im.displayName || ''
  const stripped = name.replace(/-\d{4}\.\d{2}\.\d{2}-\d+$/, '')
  return stripped || `${im.operatingSystem} ${im.operatingSystemVersion}`
}

/** 系统族筛选后的镜像。 */
const osFiltered = computed(() =>
  osFilter.value ? images.value.filter(i => i.operatingSystem === osFilter.value) : images.value
)

/** 最终列出的镜像。latestOnly 打开时同一版本只留最新一次构建。 */
const visibleImages = computed(() => {
  if (!latestOnly.value) return osFiltered.value
  const newest = new Map<string, ImageDTO>()
  for (const im of osFiltered.value) {
    const key = imageFamily(im)
    const prev = newest.get(key)
    if (!prev || new Date(im.timeCreated) > new Date(prev.timeCreated)) newest.set(key, im)
  }
  return [...newest.values()]
})

/** 被 latestOnly 折叠掉的旧构建数量，必须显式告诉用户。 */
const hiddenBuilds = computed(() => osFiltered.value.length - visibleImages.value.length)

/** 系统族筛选条，按镜像数量降序。 */
const osFamilies = computed(() => {
  const count = new Map<string, number>()
  for (const im of images.value) {
    count.set(im.operatingSystem, (count.get(im.operatingSystem) ?? 0) + 1)
  }
  return [...count.entries()]
    .sort((a, b) => b[1] - a[1])
    .map(([os, n]) => ({ os, n }))
})

const selectedImage = computed(() => images.value.find(i => i.id === form.imageId))

async function next() {
  if (!canNext.value || submitting.value) return
  if (step.value < STEPS.value.length - 1) {
    step.value++
    if (step.value === 3) void loadImages()
    if (step.value === 4) void loadSubnets()
    return
  }

  if (mode.value === 'hunt') {
    await submitHunt()
    return
  }

  submitting.value = true
  try {
    await launchInstance({
      accountId: form.accountId,
      region: region.value,
      availabilityDomain: form.ad,
      displayName: form.name.trim(),
      shape: form.shape,
      ocpus: form.ocpu,
      memoryInGbs: form.memGb,
      baselineOcpuUtilization: canBurst.value && form.baseline ? form.baseline : undefined,
      imageId: form.imageId,
      bootVolumeGb: form.bootGb,
      subnetId: form.subnetId || undefined,
      autoCreateNetwork: form.autoVcn,
      assignPublicIp: form.publicIp,
      enableIpv6: form.ipv6,
      sshPublicKey: form.sshKey.trim() || undefined,
      cloudInit: form.cloudInit.trim() || undefined
    })
  } finally {
    submitting.value = false
  }
}

/**
 * 建守候任务。
 *
 * 走 L2 确认而不是直接提交：这个任务会在无人看管下持续调用 Oracle，
 * 风险与"点一次创建"完全不是一个量级，必须让人看一眼再确认。
 * 间隔偏激进时确认框里要说清楚，而不是提交完再用 toast 补一句。
 */
async function submitHunt() {
  const risk = intervalTooFast.value
    ? t.createInst.riskBody(huntForm.intervalSeconds, WARN_INTERVAL)
    : ''

  ask({
    level: 2,
    title: t.createInst.huntTitle,
    body: t.createInst.huntBody(huntForm.intervalSeconds, form.shape, durationText(huntForm.expiresInHours), risk),
    okLabel: risk ? t.createInst.huntRiskOk : t.createInst.huntCreate,
    onConfirm: async () => {
      submitting.value = true
      try {
        const res = await huntApi.create({
          accountId: form.accountId,
          region: region.value,
          name: form.name.trim(),
          availabilityDomains: form.ad ? [form.ad] : undefined,
          intervalSeconds: huntForm.intervalSeconds,
          precheckCapacity: huntForm.precheckCapacity,
          maxAttempts: huntForm.maxAttempts || undefined,
          expiresInHours: huntForm.expiresInHours,
          displayName: form.name.trim(),
          shape: form.shape,
          ocpus: form.ocpu,
          memoryInGbs: form.memGb,
          baselineOcpuUtilization: canBurst.value && form.baseline ? form.baseline : undefined,
          imageId: form.imageId,
          bootVolumeGb: form.bootGb,
          subnetId: form.subnetId || undefined,
          autoCreateNetwork: form.autoVcn,
          assignPublicIp: form.publicIp,
          enableIpv6: form.ipv6,
          sshPublicKey: form.sshKey.trim() || undefined,
          cloudInit: form.cloudInit.trim() || undefined
        })
        closeDrawer()
        toast({ tone: 'accent', title: t.createInst.huntStarted, body: res.notice }, 9000)
        void router.push('/hunt')
      } catch (err) {
        toastError(t.createInst.huntFailed, err)
      } finally {
        submitting.value = false
      }
    }
  })
}

onMounted(async () => {
  await Promise.all([loadPresets(), loadHuntLimits()])
  if (!form.region) form.region = account.value.regions[0] ?? ''
  await Promise.all([loadRegionOptions(), loadQuota()])
  if (!form.name) refreshAutoName()
})

/**
 * 默认实例名：当前区域缩写 + 4 位随机串，如 ap-tokyo-1 → tok-x7k2。
 *
 * 缩写规则与后端 store.SuggestCode 一致（城市段前 3 位）。不能直接用
 * account.code——那是按账号默认区域生成的，换了区域名字就对不上了。
 */
function autoName(r: string): string {
  const abbr = (r.split('-')[1] ?? '').slice(0, 3).toLowerCase() || 'oci'
  const chars = 'abcdefghijklmnopqrstuvwxyz0123456789'
  const rand = Array.from(crypto.getRandomValues(new Uint8Array(4)), b => chars[b % chars.length]).join('')
  return `${abbr}-${rand}`
}

/** 上一次自动生成的名字；用户改过名称后就不再跟着区域变。 */
let lastAutoName = ''
function refreshAutoName() {
  if (form.name && form.name !== lastAutoName) return
  lastAutoName = autoName(region.value)
  form.name = lastAutoName
}

watch(() => form.accountId, async () => {
  form.region = accountById(form.accountId).regions[0] ?? ''
  await Promise.all([loadRegionOptions(), loadQuota()])
})

watch(() => form.region, () => void loadRegionOptions())
watch(region, refreshAutoName)
// 换可用域要重查规格：各 AD 的硬件不一定一样，永久免费的 E2.1.Micro
// 更是只在其中一个 AD 上提供。
watch(() => form.ad, () => void loadShapes())
watch(() => form.shape, () => {
  if (step.value >= 3) void loadImages()
})
</script>

<template>
  <AppDrawer width="narrow" @close="closeDrawer()">
    <header class="head">
      <div class="head__row">
        <h2 class="head__title">{{ t.createInst.title }}</h2>
        <button class="head__close" :aria-label="t.common.close" @click="closeDrawer()">✕</button>
      </div>
      <ol class="steps">
        <li v-for="(s, n) in STEPS" :key="s" :class="{ 'is-done': n <= step, 'is-current': n === step }">
          <span class="steps__bar" /><span class="steps__label">{{ s }}</span>
        </li>
      </ol>
    </header>

    <DrawerBody>
      <p v-if="optionError" class="err">{{ optionError }}</p>

      <template v-if="step === 0">
        <SectionCard :title="t.createInst.pickAccount" :note="t.createInst.pickAccountNote">
          <EmptyState v-if="state.accounts.length === 0" :title="t.createInst.noAccounts" />
          <button v-for="a in state.accounts" :key="a.id" class="opt"
                  :class="{ 'is-picked': form.accountId === a.id }"
                  :disabled="a.status === 'error' || a.status === 'disabled'"
                  @click="form.accountId = a.id">
            <span class="opt__radio" />
            <span class="mono opt__code" :style="{ color: acctColor(a.colorIndex) }">{{ a.code }}</span>
            <span class="opt__text">
              <span class="opt__title">{{ a.alias }}</span>
              <span class="opt__sub">
                {{ a.status === 'error' ? t.createInst.credInvalid
                  : a.status === 'disabled' ? t.createInst.disabled
                  : a.quota.ocpuLimit
                    ? t.createInst.remaining(a.quota.ocpuLimit - a.quota.ocpuUsed, a.quota.memLimit - a.quota.memUsed)
                    : t.createInst.quotaUnknown }}
              </span>
            </span>
            <span class="mono opt__tag">{{ t.createInst.nRegions(a.regions.length) }}</span>
          </button>
        </SectionCard>
      </template>

      <template v-else-if="step === 1">
        <SectionCard :title="t.createInst.region" :note="t.createInst.regionNote">
          <button v-for="r in account.regions" :key="r" class="opt" :class="{ 'is-picked': region === r }"
                  @click="form.region = r">
            <span class="opt__radio" />
            <span class="opt__text"><span class="opt__title mono">{{ r }}</span></span>
            <span class="mono opt__tag">
              {{ t.createInst.nInstances(state.instances.filter(i => i.accountId === account.id && i.region === r).length) }}
            </span>
          </button>
        </SectionCard>

        <SectionCard :title="t.createInst.ad" :note="t.createInst.adNote">
          <SkeletonRows v-if="loadingAds" :rows="3" />
          <EmptyState v-else-if="ads.length === 0" :title="t.createInst.noAds" />
          <button v-for="ad in ads" :key="ad.id" class="opt" :class="{ 'is-picked': form.ad === ad.name }"
                  @click="form.ad = ad.name">
            <span class="opt__radio" />
            <span class="opt__text">
              <span class="opt__title mono">{{ shortAd(ad.name) }}</span>
              <span class="opt__sub mono">{{ ad.name }}</span>
            </span>
          </button>
        </SectionCard>
      </template>

      <template v-else-if="step === 2">
        <SectionCard :title="t.createInst.presets"
                     :note="form.ad ? t.createInst.presetsNote(shortAd(form.ad)) : ''">
          <button v-for="p in presets" :key="p.key" class="opt"
                  :class="{ 'is-picked': form.shape === p.shape && form.ocpu === p.ocpus && form.memGb === p.memoryInGbs }"
                  :disabled="presetUnavailable(p)"
                  :title="presetUnavailable(p) ? t.createInst.notOffered(p.shape, form.ad) : ''"
                  @click="pickPreset(p)">
            <span class="opt__radio" />
            <span class="opt__text">
              <span class="opt__title">{{ p.label }}</span>
              <span class="opt__sub">{{ p.description }}</span>
            </span>
            <!-- 不可用要盖过「免费」标：那个标此刻是误导，
                 免费与否已经无所谓，根本开不出来 -->
            <span v-if="presetUnavailable(p)" class="opt__tag" style="color: var(--warning)">
              {{ t.createInst.adNotOffered }}
            </span>
            <span v-else-if="p.freeTier" class="opt__tag" style="color: var(--accent)">{{ t.createInst.free }}</span>
          </button>

          <!-- 规格不可用是永久性的，和「暂时没有容量」完全不同：
               等下去不会变，挂守候只是白白消耗创建请求 -->
          <p v-if="shapeUnavailable" class="shape-warn t-xs">
            <b>{{ form.shape }}</b> {{ t.createInst.shapeNotOfferedA }} <span class="mono">{{ form.ad }}</span>{{ t.createInst.shapeNotOfferedB }}
            {{ t.createInst.shapeNotOfferedBody }}
          </p>
        </SectionCard>

        <SectionCard :title="t.createInst.allShapes" :note="t.createInst.allShapesNote">
          <div class="pad">
            <SelectMenu :model-value="form.shape" :groups="shapeGroups"
                        :placeholder="shapes.length ? t.createInst.pickShape : t.createInst.loadingShapes"
                        :disabled="!shapes.length" :min-width="320" :aria-label="t.createInst.pickShape"
                        @update:model-value="pickShape($event)" />
            <CheckList v-if="!isFreeShape" :items="[{ tone: 'warn',
              text: t.createInst.paidShape(form.shape) }]" />
          </div>
        </SectionCard>

        <SectionCard v-if="isFlexible" :title="t.createInst.compute"
                     :note="t.createInst.computeNote(maxPerOcpu)">
          <div class="pad">
            <label class="slider">
              <span class="slider__head"><span>OCPU</span><span class="mono">{{ form.ocpu }}</span></span>
              <input type="range" :min="minOcpu" :max="maxOcpu" step="1" :value="form.ocpu"
                     @input="onOcpu(Number(($event.target as HTMLInputElement).value))" />
            </label>
            <label class="slider">
              <span class="slider__head"><span>{{ t.createInst.memory }}</span><span class="mono">{{ form.memGb }} GB</span></span>
              <input type="range" :min="minMem" :max="maxMem" step="1" v-model.number="form.memGb" />
            </label>
            <label class="slider">
              <span class="slider__head"><span>{{ t.createInst.bootVolume }}</span><span class="mono">{{ form.bootGb }} GB</span></span>
              <input type="range" min="50" :max="maxBootGb" step="10" v-model.number="form.bootGb" />
              <span class="slider__hint">
                {{ quota.blockLimit
                  ? t.createInst.blockLeft(Math.max(0, quota.blockLimit - quota.blockUsed))
                  : t.createInst.blockUnknown }}
              </span>
            </label>

            <div v-if="canBurst" class="burst">
              <span class="burst__label">{{ t.createInst.cpuBaseline }}</span>
              <SelectMenu v-model="form.baseline" :groups="burstOptions" :min-width="240"
                          :aria-label="t.createInst.cpuBaseline" />
              <span class="slider__hint">
                {{ t.createInst.burstHint }}
              </span>
            </div>

            <div v-if="isArm && quota.ocpuLimit" class="quota-box">
              <QuotaMeter label="ARM OCPU" :used="quota.ocpuUsed + form.ocpu" :limit="quota.ocpuLimit" />
              <QuotaMeter :label="t.createInst.memory" :used="quota.memUsed + form.memGb" :limit="quota.memLimit" unit=" GB" />
            </div>
            <p v-else-if="isArm" class="hint">{{ t.createInst.armQuotaUnknown }}</p>
            <p v-else class="hint">{{ t.createInst.noPrecheck }}</p>

            <p v-if="overQuota" class="over">
              {{ t.createInst.overQuota(remainingOcpu, remainingMem) }}
            </p>
          </div>
        </SectionCard>

        <SectionCard v-else :title="t.createInst.compute" :note="t.createInst.fixedShape">
          <div class="pad">
            <p class="hint mono">{{ form.shape }} · {{ form.ocpu }} OCPU · {{ form.memGb }} GB</p>
          </div>
        </SectionCard>
      </template>

      <template v-else-if="step === 3">
        <SectionCard :title="t.createInst.image" :note="t.createInst.imageNote(form.shape)">
          <SkeletonRows v-if="loadingImages" :rows="4" />
          <EmptyState v-else-if="images.length === 0" :title="t.createInst.noImages"
                      :body="t.createInst.noImagesBody" />
          <template v-else>
            <div class="imgbar">
              <div class="imgbar__chips">
                <button class="chip" :class="{ 'is-on': osFilter === '' }" @click="osFilter = ''">
                  {{ t.common.all }} <span class="chip__n">{{ images.length }}</span>
                </button>
                <button v-for="f in osFamilies" :key="f.os" class="chip"
                        :class="{ 'is-on': osFilter === f.os }"
                        @click="osFilter = osFilter === f.os ? '' : f.os">
                  {{ f.os }} <span class="chip__n">{{ f.n }}</span>
                </button>
              </div>
              <label class="imgbar__latest">
                <input type="checkbox" v-model="latestOnly" />
                {{ t.createInst.latestOnly }}
                <span v-if="latestOnly && hiddenBuilds > 0" class="dim-3">{{ t.createInst.folded(hiddenBuilds) }}</span>
              </label>
            </div>
            <EmptyState v-if="visibleImages.length === 0" :title="t.createInst.noFamilyImages"
                        :body="t.createInst.noFamilyImagesBody" />
            <button v-for="im in visibleImages" :key="im.id" class="opt"
                    :class="{ 'is-picked': form.imageId === im.id }" @click="form.imageId = im.id">
              <span class="opt__radio" />
              <span class="opt__text">
                <span class="opt__title">{{ imageLabel(im) }}</span>
                <span class="opt__sub">{{ im.operatingSystem }} {{ im.operatingSystemVersion }}</span>
              </span>
            </button>
          </template>
        </SectionCard>
      </template>

      <template v-else-if="step === 4">
        <SectionCard :title="t.createInst.subnet" :note="t.createInst.subnetNote">
          <SkeletonRows v-if="loadingSubnets" :rows="2" />
          <template v-else>
            <button class="opt" :class="{ 'is-picked': form.subnetId === '' }" @click="pickSubnet('')">
              <span class="opt__radio" />
              <span class="opt__text">
                <span class="opt__title">{{ t.createInst.auto }}</span>
                <span class="opt__sub">
                  {{ t.createInst.autoSub }}
                </span>
              </span>
            </button>
            <button v-for="sn in subnets" :key="sn.id" class="opt"
                    :class="{ 'is-picked': form.subnetId === sn.id }" @click="pickSubnet(sn.id)">
              <span class="opt__radio" />
              <span class="opt__text">
                <span class="opt__title">{{ sn.displayName }}</span>
                <span class="opt__sub mono">
                  {{ sn.cidrBlock }} ·
                  {{ sn.availabilityDomain ? shortAd(sn.availabilityDomain) : t.createInst.regional }} ·
                  {{ sn.prohibitPublicIpOnVnic ? t.createInst.noPublicIp : t.createInst.allowPublicIp }}
                </span>
              </span>
            </button>
            <p v-if="subnets.length === 0" class="pad t-xs dim-3">
              {{ t.createInst.noSubnets }}
            </p>
          </template>
        </SectionCard>

        <SectionCard :title="t.createInst.address">
          <SwitchRow v-model="form.publicIp" :title="t.createInst.assignV4"
                     :sub="t.createInst.assignV4Sub" />
          <!-- 说清楚会改动什么：VCN 一旦开通 IPv6 就关不掉（Oracle 的限制），
               而入站规则不会自动加，想用 IPv6 登录得自己去网络页加。 -->
          <SwitchRow v-model="form.ipv6" :title="t.createInst.enableV6"
                     :sub="t.createInst.enableV6Sub" />
          <p v-if="subnetConflict" class="pad t-xs" style="color: var(--warning); line-height: 1.7">
            {{ subnetConflict }}
          </p>
        </SectionCard>
      </template>

      <template v-else>
        <SectionCard :title="t.createInst.init">
          <div class="pad">
            <div class="field">
              <label for="iname">{{ t.createInst.name }}</label>
              <input id="iname" v-model="form.name" class="input mono" />
            </div>
            <div class="field">
              <label for="sshkey">{{ t.createInst.sshKey }}</label>
              <textarea id="sshkey" v-model="form.sshKey" class="textarea" style="height: 68px"
                        spellcheck="false" placeholder="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5…" />
              <p class="hint">{{ t.createInst.sshHint }}</p>
            </div>
            <div class="field">
              <label for="ci">{{ t.createInst.cloudInit }}</label>
              <textarea id="ci" v-model="form.cloudInit" class="textarea" style="height: 140px"
                        spellcheck="false" placeholder="#cloud-config" />
            </div>
          </div>
        </SectionCard>

        <SectionCard :title="t.createInst.mode">
          <div class="pad">
            <div class="modes">
              <button class="mode" :class="{ 'is-on': mode === 'now' }" @click="mode = 'now'">
                <span class="mode__t">{{ t.createInst.now }}</span>
                <span class="mode__s">{{ t.createInst.nowSub }}</span>
              </button>
              <button class="mode" :class="{ 'is-on': mode === 'hunt' }" @click="mode = 'hunt'">
                <span class="mode__t">{{ t.createInst.hunt }}</span>
                <span class="mode__s">{{ t.createInst.huntSub }}</span>
              </button>
            </div>
          </div>
        </SectionCard>

        <SectionCard v-if="mode === 'hunt'" :title="t.createInst.huntParams"
                     :note="t.createInst.huntParamsNote">
          <div class="pad">
            <div class="field">
              <label for="hi">{{ t.createInst.interval }}</label>
              <input id="hi" v-model.number="huntForm.intervalSeconds" class="input mono"
                     type="number" :min="minInterval" max="3600" step="10" />
              <p class="hint" :style="{ color: intervalTooFast ? 'var(--warning)' : undefined }">
                {{ intervalHint }}
              </p>
            </div>

            <!-- 警告必须在提交之前就在眼前，而不是提交后用 toast 补一句 -->
            <CheckList v-if="intervalTooFast" :items="[
              { tone: 'warn',
                text: t.createInst.intervalWarn(huntForm.intervalSeconds) },
              { tone: 'info',
                text: t.createInst.intervalWindow }
            ]" />

            <SwitchRow :model-value="huntForm.precheckCapacity"
                       :title="t.createInst.precheck"
                       :sub="t.createInst.precheckSub"
                       @update:model-value="v => huntForm.precheckCapacity = v" />

            <CheckList v-if="!huntForm.precheckCapacity" :items="[
              { tone: 'warn',
                text: t.createInst.precheckOff }
            ]" />

            <div class="field">
              <label>{{ t.createInst.duration }}</label>
              <div class="chips">
                <button v-for="d in DURATION_PRESETS" :key="d.hours" class="chip"
                        :class="{ 'is-on': !customDuration && huntForm.expiresInHours === d.hours }"
                        @click="pickDuration(d.hours)">{{ d.label }}</button>
                <button class="chip" :class="{ 'is-on': customDuration }"
                        @click="customDuration = true">{{ t.createInst.custom }}</button>
              </div>
              <input v-if="customDuration" v-model.number="huntForm.expiresInHours"
                     class="input mono chips__custom" type="number" min="1" max="8760" step="24"
                     :aria-label="t.createInst.customLabel" />
              <p class="hint">
                {{ customDuration ? t.createInst.customEcho(huntForm.expiresInHours, durationText(huntForm.expiresInHours)) : '' }}
                {{ t.createInst.durationHint }}
              </p>
            </div>

            <div class="field">
              <label for="hm">{{ t.createInst.maxAttempts }}</label>
              <input id="hm" v-model.number="huntForm.maxAttempts" class="input mono"
                     type="number" min="0" max="100000" step="100" />
            </div>
          </div>
        </SectionCard>

        <SectionCard :title="t.createInst.confirm">
          <KeyValueList :items="[
            { k: t.createInst.kAccount, v: `${account.alias} · ${account.code}`, tone: acctColor(account.colorIndex) },
            { k: t.createInst.kRegion, v: `${region} · ${shortAd(form.ad)}`, mono: true },
            { k: t.createInst.kShape, v: form.shape, mono: true },
            { k: t.createInst.kCompute, v: `${form.ocpu} OCPU · ${form.memGb} GB`
              + (canBurst && form.baseline ? ` · ${baselineText(form.baseline)}` : ''), mono: true },
            { k: t.createInst.kImage, v: selectedImage ? imageLabel(selectedImage) : '—' },
            { k: t.createInst.kBoot, v: `${form.bootGb} GB`, mono: true },
            { k: t.createInst.kNetwork, v: `${form.autoVcn ? t.createInst.netAuto : t.createInst.netExisting}${form.publicIp ? t.createInst.netV4 : ''}${form.ipv6 ? ' · IPv6' : ''}` },
            { k: t.createInst.kName, v: form.name, mono: true },
            { k: t.createInst.kMode, v: mode === 'hunt'
              ? t.createInst.modeHunt(huntForm.intervalSeconds, durationText(huntForm.expiresInHours))
                + (huntForm.precheckCapacity ? t.createInst.modePrecheck : t.createInst.modeNoPrecheck)
              : t.createInst.now }
          ]" />
          <p v-if="isFreeShape" class="free">{{ t.createInst.freeCost }}</p>
          <p v-else class="free is-paid">{{ t.createInst.paidCost(form.shape) }}</p>
        </SectionCard>
      </template>
    </DrawerBody>

    <footer class="foot">
      <button class="btn" :disabled="step === 0 || submitting" @click="step--">{{ t.common.prev }}</button>
      <span class="t-2xs dim-3">
        {{ step === 2 ? t.createInst.sliderHint(maxPerOcpu)
          : step === 5 ? (mode === 'hunt'
            ? t.createInst.huntFirst
            : t.createInst.nowFirst)
          : '' }}
      </span>
      <button class="btn btn--primary" :disabled="!canNext || submitting" @click="next()">
        {{ submitting ? t.common.submitting
          : step === STEPS.length - 1 ? (mode === 'hunt' ? t.createInst.huntTitle : t.createInst.title)
          : t.common.next }}
      </button>
    </footer>
  </AppDrawer>
</template>

<style scoped>
.imgbar {
  display: flex; flex-direction: column; gap: 10px;
  padding: 12px 16px; border-bottom: 1px solid var(--border-subtle);
}
.imgbar__chips { display: flex; flex-wrap: wrap; gap: 6px; }
.imgbar__latest {
  display: flex; align-items: center; gap: 8px;
  font-size: 11px; color: var(--text-secondary); cursor: pointer;
}
.chip {
  display: inline-flex; align-items: center; gap: 5px;
  padding: 3px 9px; border-radius: var(--radius-full);
  border: 1px solid var(--border-default); background: transparent;
  color: var(--text-secondary); font-size: 11px; cursor: pointer;
}
.chip:hover { background: var(--bg-hover); }
.chip.is-on { border-color: var(--accent); color: var(--accent); }
.chip__n { font-size: 10px; color: var(--text-tertiary); }
.chip.is-on .chip__n { color: var(--accent); }

.head { flex: 0 0 auto; padding: 18px 20px 14px; border-bottom: 1px solid var(--border-subtle); }
.head__row { display: flex; align-items: center; gap: 10px; }
.head__title { margin: 0; flex: 1 1 auto; font-size: 20px; line-height: 28px; font-weight: 600; }
.head__close { border: 0; background: none; color: var(--text-secondary); cursor: pointer; font-size: 14px; }
.steps { margin: 14px 0 0; padding: 0; list-style: none; display: flex; gap: 6px; }
.steps li { flex: 1 1 auto; display: flex; flex-direction: column; gap: 6px; }
.steps__bar { height: 3px; border-radius: var(--radius-full); background: var(--border-default); transition: background var(--dur-normal); }
.steps li.is-done .steps__bar { background: var(--accent); }
.steps__label { font-size: 11px; color: var(--text-tertiary); white-space: nowrap; }
.steps li.is-current .steps__label { color: var(--text-primary); }

.err {
  margin: 12px 16px 0; padding: 10px 12px; border-radius: var(--radius-md);
  border: 1px solid var(--danger); background: var(--danger-soft);
  color: var(--danger); font-size: 12px; line-height: 18px;
}
.hint { margin: 0; font-size: 11px; color: var(--text-tertiary); line-height: 16px; }

.opt {
  display: flex; align-items: center; gap: 11px; width: 100%; padding: 13px 16px;
  border: 0; border-bottom: 1px solid var(--border-subtle); background: transparent;
  color: var(--text-primary); cursor: pointer; text-align: left;
}
.opt:hover:not([disabled]) { background: var(--bg-hover); }
.opt.is-picked { background: var(--accent-soft); }
.opt[disabled] { opacity: 0.45; cursor: not-allowed; }
.opt__radio { width: 15px; height: 15px; flex: 0 0 auto; border-radius: var(--radius-full); border: 1px solid var(--border-strong); }
.opt.is-picked .opt__radio { border-color: var(--accent); background: var(--accent); }
.opt__code { font-size: 11px; font-weight: 600; padding: 2px 7px; border-radius: var(--radius-full); background: var(--bg-inset); }
.opt__text { flex: 1 1 auto; min-width: 0; display: flex; flex-direction: column; }
.opt__title { font-size: 13px; font-weight: 500; }
.opt__sub { font-size: 11px; color: var(--text-tertiary); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.opt__tag { flex: 0 0 auto; font-size: 11px; color: var(--text-tertiary); }

.shape-warn {
  margin: 0; padding: 12px 16px; line-height: 1.8;
  color: var(--warning); border-top: 1px solid var(--border-subtle);
}

.pad { padding: 16px; display: flex; flex-direction: column; gap: 14px; }
.slider { display: flex; flex-direction: column; gap: 8px; }
.slider__head { display: flex; justify-content: space-between; font-size: 12px; color: var(--text-secondary); }
.slider__head .mono { color: var(--text-primary); }
input[type='range'] { width: 100%; accent-color: var(--accent); }
.quota-box { display: flex; flex-direction: column; gap: 8px; padding: 14px; border-radius: var(--radius-md); background: var(--bg-inset); }
.over { margin: 0; font-size: 12px; color: var(--danger); }
.free { margin: 14px 16px; padding: 12px 14px; border-radius: var(--radius-md); background: var(--success-soft); color: var(--success); font-size: 13px; font-weight: 600; }
.burst { display: flex; flex-direction: column; gap: 6px; }
.burst__label { font-size: 12px; color: var(--text-secondary); }
.free.is-paid { background: var(--warning-soft); color: var(--warning); }
.foot {
  flex: 0 0 auto; padding: 14px 20px; border-top: 1px solid var(--border-subtle);
  background: var(--bg-surface); display: flex; align-items: center; gap: 10px;
}
.foot > span { flex: 1 1 auto; }

/* ---- 创建方式 ---- */

.modes { display: flex; gap: 10px; flex-wrap: wrap; }

.mode {
  flex: 1 1 200px;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 4px;
  align-items: flex-start;
  text-align: left;
  padding: 11px 13px;
  border: 1px solid var(--border-default);
  border-radius: var(--radius-md);
  background: var(--bg-inset);
  cursor: pointer;
  transition: border-color var(--dur-fast), background var(--dur-fast);
}
.mode:hover { border-color: var(--border-strong); }
.mode.is-on { border-color: var(--accent); background: var(--bg-raised); }

.mode__t { font-size: var(--t-sm); font-weight: 600; }
.mode__s { font-size: var(--t-2xs); color: var(--text-3); line-height: 1.6; }


.chips { display: flex; flex-wrap: wrap; gap: 6px; }

.chip {
  padding: 5px 11px;
  font-size: var(--t-2xs);
  border: 1px solid var(--border-default);
  border-radius: 999px;
  background: var(--bg-inset);
  color: var(--text-2);
  cursor: pointer;
  transition: border-color var(--dur-fast), color var(--dur-fast);
}
.chip:hover { border-color: var(--border-strong); }
.chip.is-on { border-color: var(--accent); color: var(--accent); }

.chips__custom { margin-top: 8px; }

@media (max-width: 767px) {
  .head { padding: 14px 14px 12px 16px; }
  .head__title { font-size: 17px; line-height: 24px; }
  .head__close {
    width: 34px; height: 34px; display: inline-flex; align-items: center; justify-content: center;
    border-radius: var(--radius-md); font-size: 15px;
  }
  .steps { overflow-x: auto; -webkit-overflow-scrolling: touch; scrollbar-width: none; padding-bottom: 2px; }
  .steps::-webkit-scrollbar { display: none; }
  .steps li { flex: 1 0 auto; min-width: 54px; }
  .opt { padding: 12px 14px; }
  .pad { padding: 14px; }
  .foot {
    padding: 12px 14px calc(12px + env(safe-area-inset-bottom, 0px));
    flex-wrap: wrap; justify-content: flex-end;
  }
}

</style>
