<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { t } from '@/i18n'
import { useStore } from '@/store'
import { byteScale, formatBitRate, formatBits, formatBytes, formatPercent } from '@/lib/format'
import { errorText, instances as instancesApi, type InstanceTrafficDTO, type MetricsDTO } from '@/api'
import MetricChart, { type MetricSeries } from '@/components/MetricChart.vue'
import SectionCard from '@/components/SectionCard.vue'
import CheckList from '@/components/CheckList.vue'
import SkeletonRows from '@/components/SkeletonRows.vue'
import type { InstanceDetailWorkspace } from './useInstanceDetail'

const props = defineProps<{ ctx: InstanceDetailWorkspace }>()
const { toastError } = useStore()

const HIGH_USAGE = 90

const metrics = ref<MetricsDTO | null>(null)
const metricsLoading = ref(false)
const metricHours = ref(24)
let metricsSeq = 0

async function loadMetrics() {
  const seq = ++metricsSeq
  metricsLoading.value = true
  try {
    const res = await instancesApi.metrics(props.ctx.getId(), metricHours.value)
    if (seq === metricsSeq) metrics.value = res
  } catch (err) {
    if (seq === metricsSeq) toastError(t.instDrawer.metricsFailed, err)
  } finally {
    if (seq === metricsSeq) metricsLoading.value = false
  }
}

const pointsOf = (name: string) =>
  metrics.value?.series.find(s => s.metric === name)?.datapoints ?? []

const chartData = (name: string, scale = 1): [number, number][] =>
  pointsOf(name).map(d => [new Date(d.timestamp).getTime(), d.value * scale])

function statsOf(name: string): { last: number; avg: number; peak: number } | null {
  const pts = pointsOf(name)
  const lastPt = pts[pts.length - 1]
  if (!lastPt) return null
  let sum = 0
  let peak = 0
  for (const p of pts) {
    sum += p.value
    peak = Math.max(peak, p.value)
  }
  return { last: lastPt.value, avg: sum / pts.length, peak }
}

const cpuStats = computed(() => statsOf('CpuUtilization'))
const memStats = computed(() => statsOf('MemoryUtilization'))
const outStats = computed(() => statsOf('NetworksBytesOut'))
const inStats = computed(() => statsOf('NetworksBytesIn'))

const memUsedGb = computed<number | null>(() => {
  const memGb = props.ctx.inst.value?.memGb
  if (!memStats.value || !memGb) return null
  return Math.round((memGb * memStats.value.last) / 10) / 10
})

const rateSeries = computed<MetricSeries[]>(() => [
  { name: t.instDrawer.outbound, data: chartData('NetworksBytesOut', 8) },
  { name: t.instDrawer.inbound, data: chartData('NetworksBytesIn', 8) }
])

const usageSeries = computed<MetricSeries[]>(() => [
  { name: 'CPU', data: chartData('CpuUtilization') },
  { name: t.instDrawer.memory, data: chartData('MemoryUtilization') }
])

const resolutionText = computed(() => {
  const r = metrics.value?.resolution
  if (!r) return ''
  const m = /^(\d+)([mhd])$/.exec(r)
  if (!m || !m[1] || !m[2]) return r
  const unit = { m: t.instDrawer.unitMin, h: t.instDrawer.unitHour, d: t.instDrawer.unitDay }[m[2] as 'm' | 'h' | 'd']
  return t.instDrawer.perPoint(m[1], unit)
})

const rangeText = computed(() =>
  metricHours.value < 24 ? t.instDrawer.lastHours(metricHours.value) : t.instDrawer.lastDays(metricHours.value / 24)
)

const metricErrors = computed(() =>
  (metrics.value?.series ?? []).filter(s => s.error).map(s => `${s.metric}: ${s.error}`)
)

const noMetricData = computed(() =>
  !!metrics.value && metrics.value.series.every(s => (s.datapoints?.length ?? 0) === 0)
)

const traffic = ref<InstanceTrafficDTO | null>(null)
const trafficLoading = ref(false)
const trafficError = ref('')
let trafficSeq = 0

async function loadTraffic() {
  const seq = ++trafficSeq
  trafficLoading.value = true
  trafficError.value = ''
  try {
    const res = await instancesApi.traffic(props.ctx.getId())
    if (seq === trafficSeq) traffic.value = res
  } catch (err) {
    if (seq === trafficSeq) trafficError.value = errorText(err)
  } finally {
    if (seq === trafficSeq) trafficLoading.value = false
  }
}

const trafficDays = computed(() => (traffic.value?.series ?? []).map(d => d.date.slice(5)))
const trafficScale = computed(() =>
  byteScale((traffic.value?.series ?? []).reduce((m, d) => Math.max(m, d.outBytes, d.inBytes), 0))
)
const trafficSeries = computed<MetricSeries[]>(() => {
  const f = trafficScale.value.factor
  return [
    { name: t.instDrawer.outbound, data: (traffic.value?.series ?? []).map(d => d.outBytes / f) },
    { name: t.instDrawer.inbound, data: (traffic.value?.series ?? []).map(d => d.inBytes / f) }
  ]
})

function refreshMonitoring() {
  void loadMetrics()
  void loadTraffic()
}

onMounted(() => { refreshMonitoring() })
watch(metricHours, () => { void loadMetrics() })
watch(() => props.ctx.getId(), () => {
  metrics.value = null
  traffic.value = null
  refreshMonitoring()
})
</script>

<template>
  <div v-if="ctx.inst.value" class="tab-stack">
    <SectionCard :title="t.instDrawer.timeRange">
      <div class="pad pad--row">
        <div class="range">
          <button v-for="h in [6, 24, 72, 168]" :key="h" class="btn btn--sm"
                  :class="{ 'is-on': metricHours === h }" @click="metricHours = h">
            {{ h < 24 ? t.instDrawer.hours(h) : t.instDrawer.days(h / 24) }}
          </button>
        </div>
        <button class="btn btn--sm" :disabled="metricsLoading || trafficLoading" @click="refreshMonitoring()">
          {{ metricsLoading || trafficLoading ? t.instDrawer.loading : t.common.refresh }}
        </button>
      </div>
    </SectionCard>

    <CheckList v-if="noMetricData"
               :items="[{ tone: 'warn', text: metrics?.notice ?? t.instDrawer.noMetrics }]" />
    <CheckList v-else-if="metricErrors.length"
               :items="metricErrors.map(text => ({ tone: 'warn' as const, text }))" />

    <div v-if="metrics" class="tiles">
      <div class="tile">
        <span class="tile__k">{{ t.instDrawer.cpuLatest }}</span>
        <span class="tile__v mono" :class="{ 'is-high': (cpuStats?.last ?? 0) >= HIGH_USAGE }">
          {{ cpuStats ? formatPercent(cpuStats.last) : '—' }}
        </span>
        <span v-if="cpuStats" class="tile__sub mono">
          {{ t.instDrawer.avgPeak(formatPercent(cpuStats.avg), formatPercent(cpuStats.peak)) }}
        </span>
        <span v-if="(cpuStats?.last ?? 0) >= HIGH_USAGE" class="tile__flag">{{ t.instDrawer.high }}</span>
      </div>
      <div class="tile">
        <span class="tile__k">{{ t.instDrawer.memLatest }}</span>
        <span class="tile__v mono" :class="{ 'is-high': (memStats?.last ?? 0) >= HIGH_USAGE }">
          {{ memStats ? formatPercent(memStats.last) : '—' }}
        </span>
        <span v-if="memStats" class="tile__sub mono">
          <template v-if="memUsedGb !== null">{{ t.instDrawer.memApprox(memUsedGb, ctx.inst.value.memGb) }}</template>{{ t.instDrawer.peak(formatPercent(memStats.peak)) }}
        </span>
        <span v-if="(memStats?.last ?? 0) >= HIGH_USAGE" class="tile__flag">{{ t.instDrawer.high }}</span>
      </div>
      <div class="tile">
        <span class="tile__k"><i class="dot dot--1" />{{ t.instDrawer.outLatest }}</span>
        <span class="tile__v mono">{{ outStats ? formatBitRate(outStats.last) : '—' }}</span>
        <span v-if="outStats" class="tile__sub mono">
          {{ t.instDrawer.avgPeak(formatBitRate(outStats.avg), formatBitRate(outStats.peak)) }}
        </span>
      </div>
      <div class="tile">
        <span class="tile__k"><i class="dot dot--2" />{{ t.instDrawer.inLatest }}</span>
        <span class="tile__v mono">{{ inStats ? formatBitRate(inStats.last) : '—' }}</span>
        <span v-if="inStats" class="tile__sub mono">
          {{ t.instDrawer.avgPeak(formatBitRate(inStats.avg), formatBitRate(inStats.peak)) }}
        </span>
      </div>
    </div>
    <p v-if="metrics" class="t-2xs dim-3 tiles__foot">
      {{ t.instDrawer.statsOf(rangeText) }}{{ resolutionText ? ' · ' + resolutionText : '' }}{{ t.instDrawer.agentSource }}
    </p>

    <SectionCard :title="t.instDrawer.netRate" :note="t.instDrawer.netRateNote(rangeText)">
      <SkeletonRows v-if="metricsLoading && !metrics" :rows="3" />
      <MetricChart v-else :series="rateSeries" :format="formatBits" :height="220"
                   :empty-text="t.instDrawer.noTraffic" />
    </SectionCard>

    <SectionCard :title="t.instDrawer.cpuMem" :note="t.instDrawer.cpuMemNote(rangeText)">
      <SkeletonRows v-if="metricsLoading && !metrics" :rows="3" />
      <MetricChart v-else :series="usageSeries" :format="formatPercent" :y-max="100" :height="220"
                   :empty-text="t.instDrawer.noCpuMem" />
    </SectionCard>

    <SectionCard :title="t.instDrawer.monthTraffic"
                 :note="traffic ? t.instDrawer.monthTrafficNote(traffic.month, traffic.vnics) : t.instDrawer.vcnVnicStats">
      <SkeletonRows v-if="trafficLoading && !traffic" :rows="2" />
      <p v-else-if="trafficError" class="pad t-xs traffic__err">{{ trafficError }}</p>
      <template v-else-if="traffic">
        <div class="tiles tiles--inset">
          <div class="tile">
            <span class="tile__k"><i class="dot dot--1" />{{ t.instDrawer.outMonth }}</span>
            <span class="tile__v mono">{{ formatBytes(traffic.outBytes) }}</span>
            <span class="tile__sub mono">{{ t.instDrawer.last24h(formatBytes(traffic.last24hOutBytes)) }}</span>
          </div>
          <div class="tile">
            <span class="tile__k"><i class="dot dot--2" />{{ t.instDrawer.inMonth }}</span>
            <span class="tile__v mono">{{ formatBytes(traffic.inBytes) }}</span>
            <span class="tile__sub mono">{{ t.instDrawer.last24h(formatBytes(traffic.last24hInBytes)) }}</span>
          </div>
        </div>
        <MetricChart type="bar" :categories="trafficDays" :series="trafficSeries"
                     :format="trafficScale.format" :height="200" :empty-text="t.instDrawer.noMonthTraffic" />
        <div class="pad pad--tight">
          <p v-if="traffic.error" class="t-2xs traffic__err">{{ t.instDrawer.partialVnics(traffic.error) }}</p>
          <p class="t-2xs dim-3 traffic__note">{{ traffic.notice }}</p>
        </div>
      </template>
    </SectionCard>
  </div>
</template>

<style scoped>
.tab-stack { display: flex; flex-direction: column; gap: 12px; }
.pad { padding: 14px 16px; display: flex; flex-direction: column; gap: 12px; }
.pad--row { flex-direction: row; align-items: center; justify-content: space-between; }
.range { display: flex; gap: 6px; }
.pad--tight { padding-top: 0; gap: 6px; }
.tiles { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
@media (max-width: 480px) { .tiles { grid-template-columns: 1fr; } }
.tiles--inset { padding: 14px 16px 0; }
.tiles__foot { margin: -4px 0 0; }
.tile {
  display: flex; flex-direction: column; gap: 4px; min-width: 0;
  padding: 12px 14px; border-radius: var(--radius-md);
  background: var(--bg-surface); border: 1px solid var(--border-subtle);
}
.tiles--inset .tile { background: var(--bg-inset); border-color: transparent; }
.tile__k { display: flex; align-items: center; gap: 6px; font-size: 11px; color: var(--text-secondary); }
.tile__v { font-size: 20px; font-weight: 600; line-height: 1.25; color: var(--text-primary); }
.tile__v.is-high { color: var(--warning); }
.tile__sub { font-size: 11px; color: var(--text-tertiary); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.tile__flag { font-size: 11px; font-weight: 600; color: var(--warning); }
.dot { width: 8px; height: 8px; border-radius: 2px; flex: 0 0 auto; }
.dot--1 { background: #2a78d6; }
.dot--2 { background: #eb6834; }
:root[data-theme='dark'] .dot--1 { background: #3987e5; }
:root[data-theme='dark'] .dot--2 { background: #d95926; }
.traffic__err { color: var(--danger); margin: 0; }
.traffic__note { margin: 0; line-height: 1.7; }
.range .btn.is-on { border-color: var(--accent); color: var(--accent); background: var(--accent-soft); }
@media (max-width: 767px) {
  .pad { padding: 12px 14px; }
  .pad--row { flex-wrap: wrap; gap: 10px; }
  .range { flex-wrap: wrap; }
}
</style>
