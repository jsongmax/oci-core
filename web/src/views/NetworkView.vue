<script setup lang="ts">
/**
 * §4.5 网络：VCN / 子网 / 安全规则 / 公网 IP / 预留 IP / IPv6 聚合外壳。
 *
 * 具体各页签与跨账号 AbortController 扇出调度拆至 @/features/network/*，
 * 各页签按需异步加载，首屏只挂当前激活页签。
 */
import { computed, defineAsyncComponent, ref } from 'vue'
import { t } from '@/i18n'
import { useStore } from '@/store'
import PageTabs from '@/components/PageTabs.vue'
import LoadingBar from '@/components/LoadingBar.vue'
import { useNetworkWorkspace } from '@/features/network/useNetworkWorkspace'

const VcnTab = defineAsyncComponent(() => import('@/features/network/VcnTab.vue'))
const SubnetTab = defineAsyncComponent(() => import('@/features/network/SubnetTab.vue'))
const SecurityRulesTab = defineAsyncComponent(() => import('@/features/network/SecurityRulesTab.vue'))
const BoundPublicIpsTab = defineAsyncComponent(() => import('@/features/network/BoundPublicIpsTab.vue'))
const ReservedIpsTab = defineAsyncComponent(() => import('@/features/network/ReservedIpsTab.vue'))
const Ipv6PrefixesTab = defineAsyncComponent(() => import('@/features/network/Ipv6PrefixesTab.vue'))

const { state } = useStore()
const TABS = ['vcn', 'subnet', 'rules', 'publicIp', 'reservedIp', 'ipv6']
const active = ref('vcn')
const ws = useNetworkWorkspace(active)

const groupable = computed(() => active.value !== 'rules')
</script>

<template>
  <div class="page">
    <header class="page-head">
      <div>
        <h1 class="page-title">{{ t.networkPage.title }}</h1>
        <p class="page-sub">
          {{ t.networkPage.subtitle(ws.vcns.value.length, ws.subnets.value.length, ws.securityLists.value.length) }}
        </p>
      </div>
      <div class="net-actions">
        <button v-if="groupable" class="pill" :class="{ 'is-active': state.groupByAccount }"
                @click="state.groupByAccount = !state.groupByAccount">{{ t.networkPage.groupByAccount }}</button>
        <button class="btn" :disabled="ws.loading.value" @click="ws.loadNetwork">
          <span v-if="ws.loading.value" class="btn-spin" aria-hidden="true" />
          {{ ws.loading.value ? t.networkPage.loadingShort : t.common.refresh }}
        </button>
      </div>
    </header>

    <LoadingBar :active="ws.loading.value && ws.hasNet.value" />
    <PageTabs :tabs="TABS" :labels="t.networkPage.tabs" v-model:active="active" />

    <p v-if="ws.loadError.value" class="net-warn">{{ ws.loadError.value }}</p>

    <Transition name="swap" mode="out-in">
      <div :key="active" class="stale-able" :class="{ 'is-stale': ws.loading.value && ws.hasNet.value }">
        <VcnTab v-if="active === 'vcn'" :ws="ws" />
        <SubnetTab v-else-if="active === 'subnet'" :ws="ws" />
        <SecurityRulesTab v-else-if="active === 'rules'" :ws="ws" />
        <BoundPublicIpsTab v-else-if="active === 'publicIp'" :ws="ws" />
        <ReservedIpsTab v-else-if="active === 'reservedIp'" :ws="ws" />
        <Ipv6PrefixesTab v-else :ws="ws" />
      </div>
    </Transition>
  </div>
</template>

<style scoped>
.net-actions { display: flex; align-items: center; gap: 10px; }
.net-warn {
  margin: 0 0 12px; padding: 10px 14px; border-radius: var(--radius-md);
  border: 1px solid var(--warning); background: var(--warning-soft);
  color: var(--warning); font-size: 12px; line-height: 18px; white-space: pre-line;
}
@media (max-width: 767px) {
  .net-actions { flex-wrap: wrap; justify-content: flex-end; }
}
</style>
