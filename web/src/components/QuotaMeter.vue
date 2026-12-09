<script setup lang="ts">
/** §6.7 QuotaMeter —— ≥90% warning，=100% danger 并标注已满 */
import { t } from '@/i18n'
import { computed, onMounted, ref } from 'vue'
import { pct, usageTone } from '@/lib/format'

const props = defineProps<{
  label: string
  used: number
  limit: number
  unit?: string
  /** 没有实际上限。进度条会被画成永远 0%，不如不画 */
  unlimited?: boolean
  /**
   * 用满不算问题。永久免费额度就是拿来用满的——2 / 2 台 AMD 微型实例
   * 画成一条红色的「已满」，会让人以为出了事。只有超出才标红。
   */
  fullOk?: boolean
}>()

const tone = computed(() =>
  props.fullOk && props.used <= props.limit ? 'var(--accent)' : usageTone(props.used, props.limit))

/** 首帧宽度为 0，下一帧再给真实宽度，让进度条从左边长出来而不是直接跳到位。 */
const grown = ref(false)
onMounted(() => requestAnimationFrame(() => { grown.value = true }))
const width = computed(() => (grown.value ? pct(props.used, props.limit) : 0) + '%')
const full = computed(() => props.limit > 0 && props.used === props.limit)
/**
 * 超出多少。「已满」只适合恰好用满；用量超过上限时（升级号超出免费额度、
 * 创建表单里预估的用量）写「已满」会让人以为还差一点，实际已经超了。
 */
const over = computed(() =>
  props.limit > 0 && props.used > props.limit ? Math.round((props.used - props.limit) * 10) / 10 : 0)
</script>

<template>
  <div class="meter" :style="{ '--c': tone }">
    <span class="meter__label">{{ label }}</span>
    <template v-if="unlimited">
      <!-- 上限是 Oracle 的哨兵值（一亿），画成进度条永远贴着 0%，
           显示出来也只是一长串数字。直接说"不限"。 -->
      <span class="meter__track meter__track--none" />
      <span class="meter__value mono">{{ used }}{{ unit ?? '' }} · {{ t.ui.unlimited }}</span>
    </template>
    <template v-else>
      <span class="meter__track" role="progressbar" :aria-label="label"
            :aria-valuenow="used" :aria-valuemin="0" :aria-valuemax="limit"><span class="meter__fill" :style="{ width }" /></span>
      <span class="meter__value mono">{{ used }} / {{ limit }}{{ unit ?? '' }}<template v-if="over">{{ t.ui.over(over) }}</template><template v-else-if="full">{{ fullOk ? t.ui.usedUp : t.ui.full }}</template></span>
    </template>
  </div>
</template>

<style scoped>
.meter { display: grid; grid-template-columns: 80px 1fr 108px; gap: 10px; align-items: center; }
.meter__label { font-size: 11px; color: var(--text-secondary); min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.meter__track--none { background: transparent; border-top: 1px dashed var(--border-default); height: 0; }
.meter__track { height: 6px; min-width: 36px; border-radius: var(--radius-full); background: var(--bg-inset); overflow: hidden; }
.meter__fill {
  display: block; height: 6px; border-radius: var(--radius-full);
  background: var(--c); transition: width var(--dur-slow) var(--ease-standard);
}
.meter__value { font-size: 11px; color: var(--c); text-align: right; white-space: nowrap; }

@media (max-width: 480px) {
  .meter { grid-template-columns: 68px minmax(40px, 1fr) auto; gap: 8px; }
}
</style>
