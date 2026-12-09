<script setup lang="ts">
/** §6.8 ShapeConfigurator + 引导卷扩容/VPU：滑块联动 + 配额校验 + 前置提示 */
import { t, fmtNumber } from '@/i18n'
import { computed, onMounted, ref, watch } from 'vue'
import type { Account, Instance } from '@/types'
import { useStore } from '@/store'
import { storage, launch as launchApi, type ShapeDTO } from '@/api'
import SectionCard from '@/components/SectionCard.vue'
import CheckList from '@/components/CheckList.vue'
import QuotaMeter from '@/components/QuotaMeter.vue'
import { ALWAYS_FREE } from '@/lib/freetier'
import { baselineOptions, growfsHint } from '@/lib/adapt'
import SelectMenu from '@/components/SelectMenu.vue'

const props = defineProps<{
  instance: Instance
  account: Account
  /** 引导卷 OCID。缺失时说明还没同步到，扩容按钮需禁用 */
  bootVolumeId?: string
}>()

const { ask, toast, toastError, trackJob } = useStore()

const size = ref(props.instance.bootGb)
const vpu = ref(props.instance.vpu)
const ocpu = ref(props.instance.ocpu)
const mem = ref(props.instance.memGb)
const applyingVolume = ref(false)
const applyingShape = ref(false)

/**
 * 这个规格的元数据，来自 OCI 的 ListShapes。
 *
 * 之前这里靠字符串嗅探 `shape.includes('A1.Flex')` 判断"是不是弹性规格"，
 * 于是 E5.Flex / E4.Flex / E3.Flex 全被当成固定配置，滑块禁用、还给出
 * 一句错的「该规格为固定配置，无法调整」——那几种规格明明是弹性的。
 *
 * 创建向导早就在查这个接口了，改配置这边没用，同一个信息两套来源。
 */
const shapeMeta = ref<ShapeDTO | null>(null)

/** 当前实例的定位。响应回来时它变了，说明结果属于上一台。 */
const metaKey = () =>
  `${props.instance.accountId}|${props.instance.region}|${props.instance.adFull}|${props.instance.shape}`

async function loadShapeMeta() {
  const key = metaKey()
  try {
    const { shapes } = await launchApi.shapes(
      props.instance.accountId, props.instance.region, props.instance.adFull || undefined)
    if (key !== metaKey()) return
    shapeMeta.value = shapes.find(s => s.shape === props.instance.shape) ?? null
  } catch {
    if (key !== metaKey()) return
    // 查不到就回落到按名字判断。宁可少给一点能力，也不要因为一次
    // 查询失败就把本来能改的实例锁死。
    shapeMeta.value = null
  }
}

onMounted(() => void loadShapeMeta())
watch(metaKey, () => void loadShapeMeta())

/** 元数据取不到时按名字兜底：带 .Flex 的都是弹性规格，不止 A1。 */
const isFlexible = computed(() =>
  shapeMeta.value?.isFlexible ?? props.instance.shape.includes('.Flex'))

/** 每 OCPU 的内存上限。A1.Flex 是 6，E 系列要大得多，不能写死。 */
const maxPerOcpu = computed(() => shapeMeta.value?.memoryOptions?.maxPerOcpuInGBs ?? 6)

/**
 * 账号配额只读了 ARM（A1）那一项。别的规格拿它去夹滑块、拦提交都不对，
 * 交给 Oracle 在提交时判断。
 */
const isArm = computed(() => props.instance.shape.includes('A1.Flex'))

/** 突发档位。规格不支持时只有「不突发」一项，界面不显示这个选项。 */
const baseline = ref(props.instance.baseline)
const burstOptions = computed(() => [{ label: '', options: baselineOptions(shapeMeta.value?.baselineOcpuUtilizations) }])
const canBurst = computed(() => (burstOptions.value[0]?.options.length ?? 0) > 1)

const maxOcpu = computed(() => {
  const shapeMax = shapeMeta.value?.ocpuOptions?.max ?? 4
  const q = props.account.quota
  if (!isArm.value || q.unlimited.ocpu || !q.ocpuLimit) return shapeMax
  // 配额只剩这么多，滑块就不该拖得更高——拖上去也是提交时被拒。
  return Math.max(props.instance.ocpu, Math.min(shapeMax, q.ocpuLimit - q.ocpuUsed + props.instance.ocpu))
})

const maxMem = computed(() => {
  if (!isFlexible.value) return mem.value
  const byRatio = ocpu.value * maxPerOcpu.value
  const shapeCap = shapeMeta.value?.memoryOptions?.maxInGBs ?? byRatio
  const q = props.account.quota
  const byQuota = (!isArm.value || q.unlimited.mem || !q.memLimit)
    ? Number.POSITIVE_INFINITY
    : q.memLimit - q.memUsed + props.instance.memGb
  return Math.max(props.instance.memGb, Math.min(byRatio, shapeCap, byQuota))
})
const running = computed(() => props.instance.state === 'RUNNING')
const stopped = computed(() => props.instance.state === 'STOPPED')

const transitional = computed(() => !running.value && !stopped.value)

/**
 * 剩余配额文案。
 *
 * 升级号的上限是 Oracle 的哨兵值（一亿），直接相减会显示成
 * "剩余 99999998 OCPU"——一串没人看得懂的数字。
 */
const quotaText = computed(() => {
  const q = props.account.quota
  if (!isArm.value) return t.bootVol.quotaNoPrecheck
  if (overQuota.value) return t.bootVol.quotaOver
  if (q.unlimited.ocpu) return t.bootVol.quotaUnlimited(q.ocpuUsed, q.memUsed)
  if (!q.ocpuLimit) return t.bootVol.quotaUnknown
  return t.bootVol.quotaLeft(q.ocpuLimit - q.ocpuUsed, q.memLimit - q.memUsed)
})

/**
 * 块存储性能估算。
 *
 * 之前这里是三个写死的档位，只看 VPU 不看容量——但 OCI 的性能是**按 GB 线性**的。
 * 结果：VPU≥10 恒显示 3,000 IOPS，那其实是 50 GB 时的值，扩到 200 GB 实际
 * 是 12,000，而界面数字纹丝不动。滑块能拖到 120 VPU，档位判断却只到 20，
 * 21–120 全部显示成 20 的值。
 *
 * Oracle 的公式（VPU ≥ 10 时线性）：
 *   IOPS/GB       = 1.5 × VPU + 45      单卷上限 2,500 × VPU
 *   吞吐 KB/s/GB  = 12  × VPU + 360     单卷上限 20 × VPU + 280（MB/s）
 *
 * VPU = 0（低成本档）不在这条线上，单列：2 IOPS/GB、上限 3,000；
 * 240 KB/s per GB、上限 480 MB/s。
 *
 * 来源：https://docs.oracle.com/en-us/iaas/Content/Block/Concepts/blockvolumeperformance.htm
 * 核对日期：2026-08-20
 */
function volumePerf(v: number, gb: number): { iops: number; mbps: number } {
  if (v <= 0) {
    return { iops: Math.min(2 * gb, 3000), mbps: Math.min(240 * gb / 1000, 480) }
  }
  return {
    iops: Math.min((1.5 * v + 45) * gb, 2500 * v),
    mbps: Math.min((12 * v + 360) * gb / 1000, 20 * v + 280)
  }
}

const perf = computed(() => volumePerf(vpu.value, size.value))
const iops = computed(() => fmtNumber(Math.round(perf.value.iops)))
const throughput = computed(() => `${Math.round(perf.value.mbps)} MB/s`)

/** 配额上限为 0 表示读不到，此时不拦——总比因为读不到就完全用不了强。 */
const overQuota = computed(() => {
  const q = props.account.quota
  if (!isArm.value) return false
  // 升级号的上限是 Oracle 的哨兵值（一亿），谈不上"超额"。
  if (q.unlimited.ocpu) return false
  if (!q.ocpuLimit) return false
  const dOcpu = ocpu.value - props.instance.ocpu
  const dMem = mem.value - props.instance.memGb
  return q.ocpuUsed + dOcpu > q.ocpuLimit || q.memUsed + dMem > q.memLimit
})

const volumeChanged = computed(() =>
  size.value !== props.instance.bootGb || vpu.value !== props.instance.vpu
)
const baselineChanged = computed(() => canBurst.value && baseline.value !== props.instance.baseline)
const shapeChanged = computed(() =>
  ocpu.value !== props.instance.ocpu || mem.value !== props.instance.memGb || baselineChanged.value
)

// 实例被外部刷新（同步或 SSE 落定）后，滑块要跟着回到新值。
watch(() => [props.instance.bootGb, props.instance.vpu, props.instance.ocpu, props.instance.memGb], () => {
  size.value = props.instance.bootGb
  vpu.value = props.instance.vpu
  ocpu.value = props.instance.ocpu
  mem.value = props.instance.memGb
  baseline.value = props.instance.baseline
})

function onOcpu(v: number) {
  ocpu.value = v
  // 内存跟着 OCPU 的比例回夹。比例取自规格元数据，不再写死 A1 的 6:1。
  const cap = v * maxPerOcpu.value
  if (mem.value > cap) mem.value = cap
}

/**
 * 引导卷滑块上限。
 *
 * 原先写死 200 —— 那是永久免费的块存储**总额**，不是单卷上限。
 * 升级号被无理由地卡在 200 GB，免费号那边又管不住"几台加起来"。
 * 现在按账号剩余配额算；读不到或不设上限时退回界面刻度上限
 * （OCI 单卷真实上限 32 TB，做成滑块没法用）。
 */
const SLIDER_MAX_BOOT_GB = 1024

const maxBootGb = computed(() => {
  const q = props.account.quota
  if (q.unlimited.block || !q.blockLimit) return SLIDER_MAX_BOOT_GB
  const remaining = Math.max(0, q.blockLimit - q.blockUsed)
  // 当前容量本身已经占着配额，扩容能到的上限是"当前 + 剩余"。
  return Math.max(props.instance.bootGb,
    Math.min(SLIDER_MAX_BOOT_GB, props.instance.bootGb + remaining))
})

/** 按当前滑块位置算出的扩容后块存储总用量（GB）。 */
const projectedBlockGb = computed(() =>
  props.account.quota.blockUsed + (size.value - props.instance.bootGb))

/**
 * 配额条的分母是 Oracle 返回的服务上限，不是免费额度——升级号的上限
 * 往往远高于 200 GB，条子还很空，钱已经开始算了。超出免费额度时单独说一句。
 */
const overFreeBlockNote = computed(() => {
  const over = projectedBlockGb.value - ALWAYS_FREE.blockGB
  if (over <= 0) return ''
  return props.account.tier === 'trial'
    ? t.bootVol.overFreeTrial(projectedBlockGb.value, ALWAYS_FREE.blockGB, over)
    : t.bootVol.overFreePaid(projectedBlockGb.value, ALWAYS_FREE.blockGB, over)
})

function applyVolume() {
  if (!props.bootVolumeId) return

  const grew = size.value > props.instance.bootGb
  ask({
    level: 2,
    title: t.bootVol.editVolumeTitle(props.instance.name),
    body: grew
      ? t.bootVol.growBody(props.instance.bootGb, size.value)
      : t.bootVol.vpuBody(props.instance.vpu, vpu.value),
    okLabel: t.bootVol.applyChanges,
    onConfirm: async () => {
      applyingVolume.value = true
      try {
        const { job } = await storage.updateBootVolume(
          props.bootVolumeId!, props.instance.accountId, props.instance.region,
          {
            sizeInGbs: size.value !== props.instance.bootGb ? size.value : undefined,
            vpusPerGb: vpu.value !== props.instance.vpu ? vpu.value : undefined
          }
        )
        // 提交时就把命令算好：任务结束时这个组件可能已经卸载了。
        const name = props.instance.name
        const hint = grew ? growfsHint(props.instance.osFamily) : null
        trackJob(job, {
          onSuccess: done => {
            const notice = (done.result as { notice?: string } | undefined)?.notice
            // 扩容了就一直留着：命令要复制到实例里去跑，10 秒根本来不及。
            toast({
              tone: 'success',
              title: t.bootVol.volumeUpdated(name),
              body: [notice, hint?.note].filter(Boolean).join('\n') || undefined,
              command: hint?.command
            }, grew ? 0 : 10000)
          }
        })
      } catch (err) {
        toastError(t.bootVol.volumeFailed, err)
        size.value = props.instance.bootGb
        vpu.value = props.instance.vpu
      } finally {
        applyingVolume.value = false
      }
    }
  })
}

function applyShape() {
  ask({
    level: 2,
    title: t.bootVol.editShapeTitle(props.instance.name),
    body: `${props.instance.ocpu} OCPU / ${props.instance.memGb} GB → ${ocpu.value} OCPU / ${mem.value} GB. ` +
      (running.value
        ? t.bootVol.shapeRunning
        : t.bootVol.shapeStopped),
    okLabel: t.bootVol.applyShape,
    onConfirm: async () => {
      applyingShape.value = true
      try {
        const { instances } = await import('@/api')
        // 只在改了突发设置时才带上基线；改回不突发要显式传 BASELINE_1_1，
        // 留空 Oracle 会保持原样。
        // 运行中的实例改完要等 Oracle 重启一轮，任务会一直跟到落定。
        const { job } = await instances.reshape(props.instance.id, ocpu.value, mem.value,
          baselineChanged.value ? (baseline.value || 'BASELINE_1_1') : undefined)
        trackJob(job)
      } catch (err) {
        toastError(t.bootVol.shapeFailed, err)
        ocpu.value = props.instance.ocpu
        mem.value = props.instance.memGb
        baseline.value = props.instance.baseline
      } finally {
        applyingShape.value = false
      }
    }
  })
}
</script>

<template>
  <SectionCard :title="t.bootVol.bootVolume" :note="t.bootVol.bootNote(instance.bootGb, instance.vpu)">
    <div class="pad">
      <label class="slider">
        <span class="slider__head"><span>{{ t.bootVol.size }}</span><span class="mono">{{ size }} GB</span></span>
        <input type="range" :min="instance.bootGb" :max="maxBootGb" step="1" v-model.number="size" />
      </label>
      <label class="slider">
        <span class="slider__head"><span>VPU</span><span class="mono">{{ vpu }}</span></span>
        <input type="range" min="0" max="120" step="10" v-model.number="vpu" />
        <span class="slider__hint mono">{{ t.bootVol.estimate(iops, throughput) }}</span>
      </label>
      <QuotaMeter v-if="account.quota.blockLimit" :label="t.bootVol.projectedUsage"
                  :used="projectedBlockGb"
                  :limit="account.quota.blockLimit" unit=" GB" />
      <p v-if="account.quota.blockLimit" class="t-2xs dim-3 quota-note">
        {{ t.bootVol.quotaDenominator }}
      </p>
      <CheckList v-if="overFreeBlockNote" :items="[{ tone: 'warn', text: overFreeBlockNote }]" />
      <CheckList v-if="!bootVolumeId"
                 :items="[{ tone: 'info', text: t.bootVol.notSynced }]" />
      <button class="btn btn--sm" :disabled="!volumeChanged || applyingVolume || !bootVolumeId"
              @click="applyVolume()">
        {{ applyingVolume ? t.common.submitting : t.bootVol.applyVolume }}
      </button>
    </div>
  </SectionCard>

  <SectionCard :title="t.bootVol.changeShape" :note="t.bootVol.shapeNote">
    <div class="pad">
      <label class="slider">
        <span class="slider__head"><span>OCPU</span><span class="mono">{{ ocpu }}</span></span>
        <input type="range" min="1" :max="maxOcpu" step="1" :value="ocpu"
               :disabled="!isFlexible"
               @input="onOcpu(Number(($event.target as HTMLInputElement).value))" />
      </label>
      <label class="slider">
        <span class="slider__head"><span>{{ t.bootVol.memory }}</span><span class="mono">{{ mem }} GB</span></span>
        <input type="range" min="1" :max="maxMem" step="1" v-model.number="mem" :disabled="!isFlexible" />
        <span class="slider__hint">{{ isFlexible
          ? t.bootVol.shapeLimit(instance.shape, maxPerOcpu)
          : t.bootVol.shapeFixed }}</span>
      </label>
      <div v-if="canBurst" class="burst">
        <span class="burst__label">{{ t.bootVol.cpuBaseline }}</span>
        <SelectMenu v-model="baseline" :groups="burstOptions" :min-width="240" :aria-label="t.bootVol.cpuBaseline" />
      </div>
      <CheckList :items="[
        running
          ? { tone: 'warn', text: t.bootVol.checkRunning }
          : stopped
            ? { tone: 'ok', text: t.bootVol.checkStopped }
            : { tone: 'info', text: t.bootVol.checkTransition },
        { tone: overQuota ? 'fail' : 'info', text: quotaText }
      ]" />
      <button class="btn btn--sm"
              :disabled="!shapeChanged || transitional || overQuota || applyingShape || !isFlexible"
              @click="applyShape()">
        {{ applyingShape ? t.common.submitting : t.bootVol.applyShapeChanges }}
      </button>
    </div>
  </SectionCard>
</template>

<style scoped>
.pad { padding: 14px 16px; display: flex; flex-direction: column; gap: 14px; }
.slider { display: flex; flex-direction: column; gap: 8px; }
.slider__head { display: flex; justify-content: space-between; font-size: 12px; color: var(--text-secondary); }
.slider__head .mono { color: var(--text-primary); }
.slider__hint { font-size: 11px; color: var(--text-tertiary); }
input[type='range'] { width: 100%; accent-color: var(--accent); }
input[type='range']:disabled { opacity: 0.4; }
.burst { display: flex; flex-direction: column; gap: 6px; }
.burst__label { font-size: 12px; color: var(--text-secondary); }
.quota-note { margin: -4px 0 0; line-height: 1.6; }
</style>
