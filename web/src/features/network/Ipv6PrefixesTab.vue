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

const ipv6Prefixes = computed(() =>
  props.ws.vcns.value
    .filter(v => (v.item.ipv6CidrBlocks?.length ?? 0) > 0)
    .flatMap(v => (v.item.ipv6CidrBlocks ?? []).map(prefix => ({
      accountId: v.accountId,
      region: v.region,
      vcn: v.item.displayName,
      prefix,
      assigned: props.ws.subnets.value.filter(s => s.item.vcnId === v.item.id && s.item.ipv6CidrBlock).length
    })))
)

const ipv6Groups = computed(() =>
  groupByAccount(ipv6Prefixes.value, state.groupByAccount, accountById)
)
</script>

<template>
  <SectionCard :title="t.networkPage.v6Title" :note="t.networkPage.v6Note">
    <SkeletonRows v-if="ws.loading.value && !ws.hasNet.value" :rows="2" />
    <EmptyState v-else-if="ipv6Prefixes.length === 0" :title="t.networkPage.noV6"
                :sub="t.networkPage.noV6Body" />
    <template v-else>
      <div class="table-scroll"><div class="table-scroll__inner" style="min-width: 720px">
        <div class="head cols-ipv6">
          <span>{{ t.networkPage.colPrefix }}</span>
          <span>{{ t.networkPage.colAccount }}</span>
          <span>{{ t.networkPage.colRegion }}</span>
          <span>VCN</span>
          <span>{{ t.networkPage.colAssigned }}</span>
        </div>
        <template v-for="g in ipv6Groups" :key="g.key">
          <AccountGroupRow v-if="g.account" :account="g.account" :count="g.rows.length" unit="prefix" />
          <div v-for="p in g.rows" :key="p.prefix" class="row cols-ipv6">
            <span class="acct-bar" :style="{ background: acctColor(accountById(p.accountId).colorIndex) }" />
            <span class="mono t-xs">{{ p.prefix }}</span>
            <AccountChip :account="accountById(p.accountId)" />
            <span class="mono t-xs dim">{{ p.region }}</span>
            <span class="mono t-xs dim">{{ p.vcn }}</span>
            <span class="t-xs dim">{{ t.networkPage.countPrefix(p.assigned) }}</span>
          </div>
        </template>
      </div></div>
    </template>
  </SectionCard>
</template>

<style scoped src="./network.css"></style>
