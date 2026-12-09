<script setup lang="ts">
import { computed } from 'vue'
import { t } from '@/i18n'
import { useStore } from '@/store'
import { acctColor } from '@/lib/format'
import { groupByAccount } from '@/lib/grouping'
import SectionCard from '@/components/SectionCard.vue'
import AccountChip from '@/components/AccountChip.vue'
import AccountGroupRow from '@/components/AccountGroupRow.vue'
import EmptyState from '@/components/EmptyState.vue'
import SkeletonRows from '@/components/SkeletonRows.vue'
import type { NetworkWorkspace } from './useNetworkWorkspace'

const props = defineProps<{ ws: NetworkWorkspace }>()
const { state, accountById } = useStore()

const vcnGroups = computed(() =>
  groupByAccount(props.ws.vcns.value, state.groupByAccount, accountById)
)

const subnetsOfVcn = (vcnId: string): number =>
  props.ws.subnets.value.filter(s => s.item.vcnId === vcnId).length

const instancesIn = (accountId: string, region: string): number =>
  state.instances.filter(i => i.accountId === accountId && i.region === region && i.state !== 'TERMINATED').length
</script>

<template>
  <SectionCard title="VCN" :note="t.networkPage.vcnNote">
    <SkeletonRows v-if="ws.loading.value && !ws.hasNet.value" :rows="3" />
    <EmptyState v-else-if="ws.vcns.value.length === 0" :title="t.networkPage.noVcns"
                :sub="t.networkPage.noVcnsBody" />
    <template v-else>
      <div class="table-scroll"><div class="table-scroll__inner" style="min-width: 760px">
        <div class="head cols-vcn">
          <span>{{ t.networkPage.colName }}</span>
          <span>{{ t.networkPage.colAccount }}</span>
          <span>{{ t.networkPage.colRegion }}</span>
          <span>CIDR</span>
          <span>{{ t.networkPage.colSubnets }}</span>
          <span>{{ t.networkPage.colInstances }}</span>
        </div>
        <template v-for="g in vcnGroups" :key="g.key">
          <AccountGroupRow v-if="g.account" :account="g.account" :count="g.rows.length" unit="vcn" />
          <div v-for="v in g.rows" :key="v.accountId + v.item.id" class="row cols-vcn">
            <span class="acct-bar" :style="{ background: acctColor(accountById(v.accountId).colorIndex) }" />
            <span class="mono t-xs">{{ v.item.displayName }}</span>
            <AccountChip :account="accountById(v.accountId)" />
            <span class="mono t-xs dim">{{ v.region }}</span>
            <span class="mono t-xs">{{ v.item.cidrBlock }}</span>
            <span class="mono t-xs dim">{{ t.networkPage.countSubnets(subnetsOfVcn(v.item.id)) }}</span>
            <span class="mono t-xs dim">{{ t.networkPage.countInstances(instancesIn(v.accountId, v.region)) }}</span>
          </div>
        </template>
      </div></div>
    </template>
  </SectionCard>
</template>

<style scoped src="./network.css"></style>
