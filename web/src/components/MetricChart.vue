<script setup lang="ts">
/**
 * 监控图表（零依赖原生响应式 SVG）。
 *
 * 替代原先 ~506 KiB 的 ECharts 包，保留全部读图要素：
 *  - 带单位的纵轴刻度与水平参考网格
 *  - 自适应防重叠的时间轴 / 类目轴刻度
 *  - 折线图（首条序列附淡色面积）与分组柱状图
 *  - 多序列图例（亮暗主题自适应分类色：蓝 / 橙，兼顾色觉辨识度）
 *  - 悬停 / 触控十字线与纯 Vue 文本插值浮层（无 innerHTML，彻底消除 DOM-XSS 注入面）
 */
import { t, intlLocale } from '@/i18n'
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'

export interface MetricSeries {
  name: string
  /** 时间轴：[毫秒时间戳, 值]；类目轴：与 categories 等长的值 */
  data: [number, number][] | number[]
}

const props = withDefaults(defineProps<{
  series: MetricSeries[]
  type?: 'line' | 'bar'
  /** 类目轴的标签；给了就用类目轴，否则用时间轴 */
  categories?: string[]
  /** 纵轴与悬停读数的格式化 */
  format?: (v: number) => string
  /** 纵轴固定上限，百分比类指标传 100 */
  yMax?: number
  height?: number
  emptyText?: string
}>(), {
  type: 'line',
  categories: undefined,
  format: (v: number) => v.toLocaleString(intlLocale(), { maximumFractionDigits: 2 }),
  yMax: undefined,
  height: 200,
  emptyText: ''
})

const SERIES_COLORS = {
  light: ['#2a78d6', '#eb6834', '#059669', '#7c3aed'],
  dark: ['#3987e5', '#d95926', '#10b981', '#a78bfa']
}

const wrapEl = ref<HTMLDivElement | null>(null)
const containerWidth = ref(560)
const darkTheme = ref(true)
const hoverIndex = ref<number | null>(null)

let resizeObs: ResizeObserver | null = null
let themeObs: MutationObserver | null = null

function detectDark(): boolean {
  if (typeof document === 'undefined') return true
  const attr = document.documentElement.getAttribute('data-theme')
  if (attr) return attr === 'dark'
  return window.matchMedia?.('(prefers-color-scheme: dark)').matches ?? true
}

onMounted(() => {
  darkTheme.value = detectDark()
  if (wrapEl.value) {
    const w = wrapEl.value.clientWidth
    if (w > 0) containerWidth.value = w
    resizeObs = new ResizeObserver(entries => {
      const entry = entries[0]
      const nextW = entry ? Math.round(entry.contentRect.width) : 0
      if (nextW > 0) containerWidth.value = nextW
    })
    resizeObs.observe(wrapEl.value)
  }
  themeObs = new MutationObserver(() => {
    darkTheme.value = detectDark()
  })
  themeObs.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] })
})

onBeforeUnmount(() => {
  resizeObs?.disconnect()
  themeObs?.disconnect()
})

const hasData = computed(() => props.series.some(s => s.data.length > 0))
const palette = computed(() => (darkTheme.value ? SERIES_COLORS.dark : SERIES_COLORS.light))
const colorAt = (i: number): string => palette.value[i % palette.value.length] ?? '#3987e5'

function timeLabel(ms: number, withDate: boolean): string {
  const d = new Date(ms)
  const hm = d.toLocaleTimeString(intlLocale(), { hour: '2-digit', minute: '2-digit', hour12: false })
  if (!withDate) return hm
  return `${d.getMonth() + 1}/${d.getDate()} ${hm}`
}

function niceUpperBound(maxVal: number): number {
  if (!Number.isFinite(maxVal) || maxVal <= 0) return 1
  const exp = Math.floor(Math.log10(maxVal))
  const base = 10 ** exp
  const frac = maxVal / base
  const steps = [1, 1.2, 1.6, 2, 2.5, 3, 4, 5, 6, 8, 10]
  for (const s of steps) {
    if (frac <= s + 1e-9) return s * base
  }
  return 10 * base
}

interface NormalizedSeries {
  name: string
  color: string
  /** 与 xBuckets 一一对应的数值（缺测点为 null） */
  values: (number | null)[]
}

const model = computed(() => {
  const isCategory = Array.isArray(props.categories)
  const legendHeight = props.series.length > 1 ? 24 : 0
  const svgHeight = Math.max(80, props.height - legendHeight)
  const svgWidth = Math.max(220, containerWidth.value)

  let xNumeric: number[] = []
  let xLabels: string[] = []
  let xTooltipLabels: string[] = []
  let normalized: NormalizedSeries[] = []

  if (isCategory) {
    const cats = props.categories ?? []
    xNumeric = cats.map((_, idx) => idx)
    xLabels = cats.slice()
    xTooltipLabels = cats.slice()
    normalized = props.series.map((s, si) => {
      const arr = s.data as number[]
      return {
        name: s.name,
        color: colorAt(si),
        values: cats.map((_, idx) => {
          const v = arr[idx]
          return typeof v === 'number' && Number.isFinite(v) ? v : 0
        })
      }
    })
  } else {
    const tsSet = new Set<number>()
    for (const s of props.series) {
      for (const pt of s.data as [number, number][]) {
        if (Array.isArray(pt) && Number.isFinite(pt[0])) tsSet.add(pt[0])
      }
    }
    xNumeric = [...tsSet].sort((a, b) => a - b)
    const firstTs = xNumeric[0] ?? 0
    const lastTs = xNumeric[xNumeric.length - 1] ?? 0
    const withDate = lastTs - firstTs > 20 * 3600 * 1000
    xLabels = xNumeric.map(ms => timeLabel(ms, withDate))
    xTooltipLabels = xNumeric.map(ms => timeLabel(ms, true))
    normalized = props.series.map((s, si) => {
      const map = new Map<number, number>()
      for (const pt of s.data as [number, number][]) {
        if (Array.isArray(pt) && Number.isFinite(pt[0]) && Number.isFinite(pt[1])) {
          map.set(pt[0], pt[1])
        }
      }
      return {
        name: s.name,
        color: colorAt(si),
        values: xNumeric.map(ts => {
          const v = map.get(ts)
          return v !== undefined ? v : null
        })
      }
    })
  }

  let peak = 0
  for (const s of normalized) {
    for (const v of s.values) {
      if (v !== null && v > peak) peak = v
    }
  }
  const yTop = props.yMax !== undefined && props.yMax > 0 ? props.yMax : niceUpperBound(peak)
  const yTicks = [0, 0.25, 0.5, 0.75, 1].map(r => r * yTop)
  const yTickTexts = yTicks.map(v => props.format(v))
  const maxLabelChars = yTickTexts.reduce((m, str) => Math.max(m, str.length), 1)

  const padLeft = Math.min(88, Math.max(38, maxLabelChars * 6.6 + 10))
  const padRight = 12
  const padTop = 10
  const padBottom = 24
  const plotW = Math.max(60, svgWidth - padLeft - padRight)
  const plotH = Math.max(40, svgHeight - padTop - padBottom)

  const count = xNumeric.length
  const yToPx = (v: number): number => {
    const clamped = Math.max(0, Math.min(yTop, v))
    return padTop + plotH - (clamped / yTop) * plotH
  }

  const xToPx = (idx: number): number => {
    if (count <= 0) return padLeft
    if (props.type === 'bar') {
      return padLeft + ((idx + 0.5) / count) * plotW
    }
    if (count === 1) return padLeft + plotW / 2
    if (!isCategory) {
      const minX = xNumeric[0] ?? 0
      const maxX = xNumeric[count - 1] ?? minX
      const span = maxX - minX
      const cur = xNumeric[idx] ?? minX
      if (span > 0) return padLeft + ((cur - minX) / span) * plotW
    }
    return padLeft + (idx / (count - 1)) * plotW
  }

  const maxXTicks = Math.max(2, Math.floor(plotW / 74))
  const step = count <= maxXTicks ? 1 : Math.ceil((count - 1) / (maxXTicks - 1))
  const xTicks: { idx: number; x: number; label: string }[] = []
  for (let idx = 0; idx < count; idx += step) {
    xTicks.push({ idx, x: xToPx(idx), label: xLabels[idx] ?? '' })
  }
  if (count > 1 && (xTicks[xTicks.length - 1]?.idx ?? -1) < count - 1) {
    const lastX = xToPx(count - 1)
    const prevTick = xTicks[xTicks.length - 1]
    if (!prevTick || lastX - prevTick.x >= 46) {
      xTicks.push({ idx: count - 1, x: lastX, label: xLabels[count - 1] ?? '' })
    }
  }

  const linePaths = normalized.map((s, si) => {
    let d = ''
    let firstX = 0
    let lastX = 0
    let hasSegment = false
    const pts: { idx: number; x: number; y: number; val: number }[] = []
    s.values.forEach((v, idx) => {
      if (v === null) return
      const x = Number(xToPx(idx).toFixed(2))
      const y = Number(yToPx(v).toFixed(2))
      pts.push({ idx, x, y, val: v })
      if (!hasSegment) {
        d += `M${x},${y}`
        firstX = x
        hasSegment = true
      } else {
        d += ` L${x},${y}`
      }
      lastX = x
    })
    const baselineY = Number((padTop + plotH).toFixed(2))
    const areaD = si === 0 && pts.length >= 2
      ? `${d} L${lastX},${baselineY} L${firstX},${baselineY} Z`
      : ''
    return { ...s, d, areaD, pts }
  })

  const slotW = count > 0 ? plotW / count : plotW
  const seriesCount = Math.max(1, normalized.length)
  const groupW = Math.min(slotW * 0.76, seriesCount * 16)
  const barGap = seriesCount > 1 ? 2 : 0
  const barW = Math.max(2, Math.min(14, (groupW - barGap * (seriesCount - 1)) / seriesCount))
  const totalGroupW = barW * seriesCount + barGap * (seriesCount - 1)

  const bars: { key: string; x: number; y: number; w: number; h: number; color: string }[] = []
  if (props.type === 'bar') {
    for (let idx = 0; idx < count; idx++) {
      const center = xToPx(idx)
      const startX = center - totalGroupW / 2
      normalized.forEach((s, si) => {
        const val = s.values[idx] ?? 0
        if (val <= 0) return
        const topY = yToPx(val)
        const h = Math.max(1.5, padTop + plotH - topY)
        bars.push({
          key: `${si}:${idx}`,
          x: Number((startX + si * (barW + barGap)).toFixed(2)),
          y: Number((padTop + plotH - h).toFixed(2)),
          w: Number(barW.toFixed(2)),
          h: Number(h.toFixed(2)),
          color: s.color
        })
      })
    }
  }

  return {
    svgWidth,
    svgHeight,
    legendHeight,
    padLeft,
    padRight,
    padTop,
    padBottom,
    plotW,
    plotH,
    slotW,
    count,
    yTicks: yTicks.map((val, i) => ({
      y: Number(yToPx(val).toFixed(2)),
      label: yTickTexts[i] ?? ''
    })),
    xTicks,
    xTooltipLabels,
    normalized,
    linePaths,
    bars,
    xToPx,
    yToPx
  }
})

function onPointerMove(e: PointerEvent) {
  const m = model.value
  if (m.count === 0) {
    hoverIndex.value = null
    return
  }
  const svgEl = e.currentTarget as SVGSVGElement | null
  if (!svgEl) return
  const rect = svgEl.getBoundingClientRect()
  const relX = e.clientX - rect.left
  if (relX < m.padLeft - 8 || relX > m.padLeft + m.plotW + 8) {
    hoverIndex.value = null
    return
  }

  if (props.type === 'bar') {
    const rawIdx = Math.floor(((relX - m.padLeft) / m.plotW) * m.count)
    hoverIndex.value = Math.max(0, Math.min(m.count - 1, rawIdx))
    return
  }

  let bestIdx = 0
  let bestDist = Infinity
  for (let i = 0; i < m.count; i++) {
    const dist = Math.abs(m.xToPx(i) - relX)
    if (dist < bestDist) {
      bestDist = dist
      bestIdx = i
    }
  }
  hoverIndex.value = bestIdx
}

function onPointerLeave() {
  hoverIndex.value = null
}

const hoverState = computed(() => {
  const idx = hoverIndex.value
  const m = model.value
  if (idx === null || idx < 0 || idx >= m.count) return null
  const x = m.xToPx(idx)
  const rows = m.normalized.map(s => {
    const val = s.values[idx] ?? null
    return {
      name: s.name,
      color: s.color,
      valueText: props.format(val ?? 0),
      y: val !== null ? m.yToPx(val) : null
    }
  })
  const alignRight = x > m.padLeft + m.plotW * 0.6
  return {
    idx,
    x,
    head: m.xTooltipLabels[idx] ?? '',
    rows,
    tipStyle: alignRight
      ? { right: `${Math.max(8, Math.round(m.svgWidth - x + 12))}px` }
      : { left: `${Math.max(8, Math.round(x + 12))}px` }
  }
})
</script>

<template>
  <div class="mchart">
    <div v-show="hasData" ref="wrapEl" class="mchart__wrap" :style="{ height: height + 'px' }">
      <div v-if="series.length > 1" class="mchart__legend">
        <span v-for="(s, i) in series" :key="s.name" class="mchart__leg-item">
          <i class="mchart__leg-swatch" :style="{ background: colorAt(i) }" />
          <span>{{ s.name }}</span>
        </span>
      </div>

      <div class="mchart__stage">
        <svg class="mchart__svg"
             :width="model.svgWidth"
             :height="model.svgHeight"
             :viewBox="`0 0 ${model.svgWidth} ${model.svgHeight}`"
             @pointermove="onPointerMove"
             @pointerleave="onPointerLeave">
          <!-- 水平网格与纵轴读数 -->
          <g class="mchart__grid">
            <template v-for="(tk, i) in model.yTicks" :key="i">
              <line :x1="model.padLeft" :x2="model.padLeft + model.plotW"
                    :y1="tk.y" :y2="tk.y"
                    :class="i === 0 ? 'mchart__axis-line' : 'mchart__grid-line'" />
              <text :x="model.padLeft - 8" :y="tk.y + 3.5"
                    text-anchor="end" class="mchart__tick">{{ tk.label }}</text>
            </template>
          </g>

          <!-- 横轴读数 -->
          <g class="mchart__x-ticks">
            <text v-for="xt in model.xTicks" :key="xt.idx"
                  :x="xt.x" :y="model.padTop + model.plotH + 17"
                  text-anchor="middle" class="mchart__tick">{{ xt.label }}</text>
          </g>

          <!-- 柱状悬停背景带 -->
          <rect v-if="type === 'bar' && hoverState"
                :x="hoverState.x - model.slotW / 2"
                :y="model.padTop"
                :width="model.slotW"
                :height="model.plotH"
                class="mchart__hover-band" />

          <!-- 柱状序列 -->
          <g v-if="type === 'bar'">
            <rect v-for="b in model.bars" :key="b.key"
                  :x="b.x" :y="b.y" :width="b.w" :height="b.h"
                  rx="2" :fill="b.color" />
          </g>

          <!-- 折线序列 -->
          <g v-else>
            <template v-for="lp in model.linePaths" :key="lp.name">
              <path v-if="lp.areaD" :d="lp.areaD" :fill="lp.color" fill-opacity="0.09" />
              <path v-if="lp.d" :d="lp.d" fill="none" :stroke="lp.color"
                    stroke-width="2" stroke-linejoin="round" stroke-linecap="round" />
              <circle v-if="lp.pts.length === 1 && lp.pts[0]"
                      :cx="lp.pts[0].x" :cy="lp.pts[0].y" r="3" :fill="lp.color" />
            </template>
          </g>

          <!-- 折线悬停十字线与高亮圆点 -->
          <g v-if="type !== 'bar' && hoverState" class="mchart__pointer">
            <line :x1="hoverState.x" :x2="hoverState.x"
                  :y1="model.padTop" :y2="model.padTop + model.plotH"
                  class="mchart__crosshair" />
            <template v-for="r in hoverState.rows" :key="r.name">
              <circle v-if="r.y !== null" :cx="hoverState.x" :cy="r.y" r="3.5"
                      :fill="r.color" class="mchart__dot" />
            </template>
          </g>
        </svg>

        <!-- 纯 Vue 转义浮层（无 innerHTML） -->
        <div v-if="hoverState" class="mchart__tip" :style="hoverState.tipStyle">
          <div class="mchart__tip-head mono">{{ hoverState.head }}</div>
          <div v-for="r in hoverState.rows" :key="r.name" class="mchart__tip-row">
            <span class="mchart__tip-swatch" :style="{ background: r.color }" />
            <span class="mchart__tip-val mono">{{ r.valueText }}</span>
            <span class="mchart__tip-name">{{ r.name }}</span>
          </div>
        </div>
      </div>
    </div>

    <p v-if="!hasData" class="mchart__empty" :style="{ height: height + 'px' }">
      {{ emptyText || t.ui.noData }}
    </p>
  </div>
</template>

<style scoped>
.mchart { padding: 14px 16px 12px; }
.mchart__wrap { display: flex; flex-direction: column; width: 100%; user-select: none; }
.mchart__legend {
  display: flex; align-items: center; flex-wrap: wrap; gap: 14px;
  height: 24px; padding-bottom: 4px; font-size: 12px; color: var(--text-secondary);
}
.mchart__leg-item { display: inline-flex; align-items: center; gap: 6px; }
.mchart__leg-swatch { width: 12px; height: 4px; border-radius: 2px; display: inline-block; }
.mchart__stage { position: relative; flex: 1 1 auto; min-height: 0; }
.mchart__svg { display: block; width: 100%; height: 100%; overflow: visible; touch-action: pan-y; }
.mchart__grid-line { stroke: var(--border-subtle); stroke-width: 1; }
.mchart__axis-line { stroke: var(--border-default); stroke-width: 1; }
.mchart__tick {
  fill: var(--text-tertiary);
  font-family: var(--font-mono);
  font-size: 11px;
}
.mchart__hover-band { fill: var(--bg-hover); opacity: 0.65; pointer-events: none; }
.mchart__crosshair {
  stroke: var(--text-tertiary);
  stroke-width: 1;
  stroke-dasharray: 3 3;
  pointer-events: none;
}
.mchart__dot { stroke: var(--bg-elevated); stroke-width: 1.5; pointer-events: none; }
.mchart__tip {
  position: absolute; top: 8px; z-index: 4; pointer-events: none;
  padding: 8px 10px; border-radius: var(--radius-md);
  border: 1px solid var(--border-default); background: var(--bg-elevated);
  box-shadow: var(--shadow-2); font-size: 12px; color: var(--text-primary);
  white-space: nowrap;
}
.mchart__tip-head { font-size: 11px; color: var(--text-secondary); margin-bottom: 4px; }
.mchart__tip-row { display: flex; align-items: center; gap: 8px; margin-top: 3px; }
.mchart__tip-swatch { width: 8px; height: 8px; border-radius: 2px; flex: 0 0 auto; }
.mchart__tip-val { font-weight: 600; }
.mchart__tip-name { color: var(--text-secondary); }
.mchart__empty {
  margin: 0; display: flex; align-items: center; justify-content: center;
  font-size: 12px; color: var(--text-tertiary);
}
</style>
