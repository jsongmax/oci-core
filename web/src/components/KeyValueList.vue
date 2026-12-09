<script setup lang="ts">
import { t } from '@/i18n'
import { copy } from '@/lib/format'
import { useStore } from '@/store'
import type { KvItem } from '@/types'
import MaskedText from '@/components/MaskedText.vue'

const props = defineProps<{ items: KvItem[] }>()
const { toast } = useStore()

/**
 * 复制的永远是**原文**，不是打过码的显示值。
 *
 * 详情抽屉里的 OCID、IP 复制出来就是要拿去用的。给一串星号等于把
 * 隐私功能变成了故意添堵。
 */
async function onCopy(item: KvItem) {
  if (!item.copyable) return
  await copy(item.v)
  toast({ tone: 'accent', title: t.common.copied })
}
</script>

<template>
  <dl class="kv">
    <template v-for="item in props.items" :key="item.k">
      <dt :title="item.title" :class="{ 'has-title': item.title }">{{ item.k }}</dt>
      <!-- 带 secret 的走 MaskedText：它自己管打码与展开，
           复制也由它处理，所以这里不再挂 click -->
      <dd v-if="item.secret" :class="{ mono: item.mono, 'has-action': item.action }" :title="item.title"
          :style="{ color: item.tone ?? 'var(--text-primary)' }">
        <MaskedText :value="item.v" :kind="item.secret" :copyable="item.copyable" />
        <button v-if="item.action" class="kv__act" :class="{ 'is-warning': item.action.tone === 'warning' }"
                :disabled="item.action.disabled" @click.stop="item.action.onClick()">{{ item.action.label }}</button>
      </dd>
      <dd v-else-if="item.href" :class="{ mono: item.mono }">
        <a :href="item.href" target="_blank" rel="noopener noreferrer">{{ item.v }}</a>
      </dd>
      <dd v-else :class="{ mono: item.mono, 'is-copyable': item.copyable }"
          :style="{ color: item.tone ?? 'var(--text-primary)' }"
          :role="item.copyable ? 'button' : undefined"
          :tabindex="item.copyable ? 0 : undefined"
          @click="onCopy(item)"
          @keydown.enter.prevent="onCopy(item)"
          @keydown.space.prevent="onCopy(item)">{{ item.v }}</dd>
    </template>
  </dl>
</template>

<style scoped>
.kv { margin: 0; padding: 6px 16px 10px; display: grid; grid-template-columns: 116px 1fr; }
dt, dd {
  margin: 0; padding: 7px 0; border-bottom: 1px solid var(--border-subtle);
  font-size: 12px; align-self: baseline; word-break: break-all;
}
dt { color: var(--text-secondary); }
dt.has-title { cursor: help; }
dd.is-copyable { cursor: copy; }
dd.is-copyable:hover, dd.is-copyable:focus-visible { color: var(--accent); outline: none; }
dd a { color: var(--accent); text-decoration: none; }
dd a:hover { text-decoration: underline; }
/* 行内操作（比如 IPv6 地址旁的「移除」）：值与按钮各占一端 */
dd.has-action { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.kv__act {
  flex: 0 0 auto; height: 22px; padding: 0 8px; border-radius: var(--radius-sm);
  border: 1px solid var(--border-default); background: transparent;
  color: var(--text-secondary); font-size: 11px; font-family: inherit; cursor: pointer;
}
.kv__act:hover:not(:disabled) { color: var(--text-primary); background: var(--bg-hover); }
.kv__act.is-warning { border-color: var(--warning); color: var(--warning); }
.kv__act:disabled { opacity: 0.45; cursor: not-allowed; }

@media (max-width: 480px) {
  .kv { padding: 6px 14px 10px; grid-template-columns: 94px 1fr; column-gap: 8px; }
  dd.has-action { flex-wrap: wrap; }
  .kv__act { height: 28px; padding: 0 10px; }
}
</style>
