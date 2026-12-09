<script setup lang="ts">
/** §4.4.3 实例详情抽屉（720）：概览 / 网络 / 存储 / 监控 / 控制台 / 操作记录 */
import { defineAsyncComponent, ref } from 'vue'
import { t } from '@/i18n'
import { useStore } from '@/store'
import { mask } from '@/lib/mask'
import AppDrawer from '@/components/AppDrawer.vue'
import DrawerHeader from '@/components/DrawerHeader.vue'
import DrawerTabs from '@/components/DrawerTabs.vue'
import DrawerBody from '@/components/DrawerBody.vue'
import StateBadge from '@/components/StateBadge.vue'
import { useInstanceDetail } from '@/features/instance-detail/useInstanceDetail'

const InstanceOverviewTab = defineAsyncComponent(() => import('@/features/instance-detail/InstanceOverviewTab.vue'))
const InstanceNetworkTab = defineAsyncComponent(() => import('@/features/instance-detail/InstanceNetworkTab.vue'))
const InstanceStorageRescueTab = defineAsyncComponent(() => import('@/features/instance-detail/InstanceStorageRescueTab.vue'))
const InstanceMetricsTab = defineAsyncComponent(() => import('@/features/instance-detail/InstanceMetricsTab.vue'))
const InstanceConsoleTab = defineAsyncComponent(() => import('@/features/instance-detail/InstanceConsoleTab.vue'))
const InstanceHistoryTab = defineAsyncComponent(() => import('@/features/instance-detail/InstanceHistoryTab.vue'))

const props = defineProps<{ id: string; tab?: string }>()
const {
  state, closeDrawer, ask,
  start, stop, restart, requestForceRestart, terminate, dismissInstanceError
} = useStore()

const TABS = ['overview', 'network', 'storage', 'metrics', 'console', 'history']
const active = ref(props.tab && TABS.includes(props.tab) ? props.tab : 'overview')

const ctx = useInstanceDetail(() => props.id)
const { inst, account, color, locked, runningJobs, detail, detailError } = ctx

function askTerminate() {
  const i = inst.value
  if (!i) return
  ask({
    level: 3,
    title: t.instDrawer.terminateTitle(i.name),
    body: t.instDrawer.terminateBody,
    noun: i.name,
    nounLabel: t.rowActions.instanceName,
    losses: [
      t.rowActions.lossInstance,
      t.instDrawer.lossBoot(i.bootGb),
      i.publicIp !== '—' ? t.rowActions.lossIp(state.privacyMode ? mask(i.publicIp, 'ip') : i.publicIp) : t.instDrawer.lossNet
    ],
    okLabel: t.rowActions.terminatePermanently,
    onConfirm: () => {
      closeDrawer()
      terminate(i.id)
    }
  })
}
</script>

<template>
  <AppDrawer v-if="inst && account" width="wide" @close="closeDrawer()">
    <DrawerHeader :color="color" :code="account.code" :title="inst.name"
                  :sub="`${inst.region} · ${inst.shape} · ocid1…${inst.ocidTail}`"
                  @close="closeDrawer()">
      <template #badge>
        <StateBadge :state="inst.state" :settled="!!inst.settledAt" />
      </template>
      <template #actions>
        <button v-if="inst.state === 'STOPPED'" class="btn btn--sm"
                style="border-color: var(--success); color: var(--success)"
                :disabled="locked" @click="start(inst.id)">{{ t.instDrawer.start }}</button>
        <button v-else class="btn btn--sm" :disabled="locked" @click="stop(inst.id)">{{ t.instDrawer.stop }}</button>
        <button class="btn btn--sm" :disabled="locked || inst.state !== 'RUNNING'"
                @click="restart(inst.id)">{{ t.instDrawer.softReboot }}</button>
        <button class="btn btn--sm" :disabled="locked || inst.state !== 'RUNNING'"
                @click="requestForceRestart(inst.id)">{{ t.rowActions.forceReboot }}</button>
        <button class="btn btn--sm btn--danger" :disabled="locked || !state.options.allowTerminate"
                :title="state.options.allowTerminate ? '' : t.rowActions.disabledInSettings"
                @click="askTerminate()">{{ t.instDrawer.terminate }}</button>
      </template>
    </DrawerHeader>

    <DrawerTabs :tabs="TABS" :labels="t.instDrawer.tabs" v-model:active="active" />

    <DrawerBody>
      <RouterLink v-for="j in runningJobs" :key="j.id" to="/jobs" class="job-banner" @click="closeDrawer()">
        <span class="job-banner__spin" />
        <span class="job-banner__text">{{ j.status === 'queued' ? t.instDrawer.queued : t.instDrawer.running }}: {{ j.title }}</span>
        <span class="mono job-banner__pct">{{ j.progress }}%</span>
      </RouterLink>
      <div v-if="inst.lastError" class="err err--dismissible" role="alert">
        <span class="err__text">{{ inst.lastError }}</span>
        <button type="button" class="err__close" :aria-label="t.common.close"
                @click="dismissInstanceError(inst.id)">✕</button>
      </div>
      <p v-if="detailError" class="err">{{ detailError }}</p>
      <p v-for="w in detail?.warnings ?? []" :key="w" class="warn">{{ w }}</p>

      <Transition name="swap" mode="out-in">
        <div :key="active">
          <InstanceOverviewTab v-if="active === 'overview'" :ctx="ctx" />
          <InstanceNetworkTab v-else-if="active === 'network'" :ctx="ctx" />
          <InstanceStorageRescueTab v-else-if="active === 'storage'" :ctx="ctx" />
          <InstanceMetricsTab v-else-if="active === 'metrics'" :ctx="ctx" />
          <InstanceConsoleTab v-else-if="active === 'console'" :ctx="ctx" />
          <InstanceHistoryTab v-else :ctx="ctx" />
        </div>
      </Transition>
    </DrawerBody>
  </AppDrawer>
</template>

<style scoped>
.err, .warn {
  margin: 12px 16px 0; padding: 10px 12px; border-radius: var(--radius-md);
  font-size: 12px; line-height: 18px;
}
.err { border: 1px solid var(--danger); background: var(--danger-soft); color: var(--danger); }
.warn { border: 1px solid var(--warning); background: var(--warning-soft); color: var(--warning); }
.err--dismissible {
  display: flex; align-items: flex-start; justify-content: space-between; gap: 10px;
}
.err__text { flex: 1 1 auto; min-width: 0; word-break: break-word; }
.err__close {
  flex: 0 0 auto; border: 0; background: transparent; color: inherit;
  opacity: 0.75; cursor: pointer; padding: 0 2px; font-size: 12px; line-height: 18px;
}
.err__close:hover { opacity: 1; }
.job-banner {
  display: flex; align-items: center; gap: 10px; margin: 0 0 10px; padding: 9px 12px;
  border-radius: var(--radius-md); border: 1px solid var(--accent);
  background: var(--bg-inset); color: var(--text-primary); font-size: 12px; text-decoration: none;
}
.job-banner:hover { background: var(--bg-hover); }
.job-banner__spin {
  width: 10px; height: 10px; flex: 0 0 auto; border-radius: var(--radius-full);
  border: 2px solid var(--accent); border-right-color: transparent; animation: job-spin 0.9s linear infinite;
}
.job-banner__text { flex: 1 1 auto; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.job-banner__pct { color: var(--text-secondary); }
@keyframes job-spin { to { transform: rotate(360deg); } }
</style>
