<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { t } from '@/i18n'
import { useStore } from '@/store'
import { mask } from '@/lib/mask'
import { errorText, storage } from '@/api'
import type * as D from '@/api/types'
import BootVolumeEditor from '@/components/BootVolumeEditor.vue'
import ReplaceBootVolume from '@/components/ReplaceBootVolume.vue'
import SectionCard from '@/components/SectionCard.vue'
import CheckList from '@/components/CheckList.vue'
import CodeBlock from '@/components/CodeBlock.vue'
import SelectMenu from '@/components/SelectMenu.vue'
import SkeletonRows from '@/components/SkeletonRows.vue'
import type { InstanceDetailWorkspace } from './useInstanceDetail'

const props = defineProps<{ ctx: InstanceDetailWorkspace }>()
const { state, ask, toast, toastError } = useStore()

const looseVolumes = ref<D.BootVolumeDTO[]>([])
const looseLoading = ref(false)
const looseError = ref('')
const chosenVolume = ref('')
const rescueTarget = ref('')
const rescueBusy = ref(false)

async function detachBoot() {
  const attachmentId = props.ctx.detail.value?.bootVolumeAttachmentId
  const inst = props.ctx.inst.value
  if (!inst || !attachmentId) return

  ask({
    level: 2,
    title: t.instDrawer.detachBootTitle(inst.name),
    body: t.instDrawer.detachBootBody,
    okLabel: t.instDrawer.detachBoot,
    onConfirm: async () => {
      try {
        await storage.detachBootVolume(attachmentId, inst.accountId, inst.region)
        toast({ tone: 'warning', title: t.instDrawer.bootDetached, body: t.instDrawer.bootDetachedBody })
        await props.ctx.loadDetail()
      } catch (err) {
        toastError(t.instDrawer.detachBootFailed, err)
      }
    }
  })
}

async function loadLooseVolumes() {
  const i = props.ctx.inst.value
  if (!i) return
  looseLoading.value = true
  looseError.value = ''
  try {
    const res = await storage.bootVolumes(i.accountId, i.region, i.adFull)
    looseVolumes.value = (res.bootVolumes ?? []).filter(v => v.lifecycleState === 'AVAILABLE')
    const known = props.ctx.detail.value?.bootVolume?.id
    const byName = looseVolumes.value.find(v => v.displayName === i.name)
    chosenVolume.value = known || byName?.id || ''
  } catch (err) {
    looseVolumes.value = []
    looseError.value = errorText(err)
  } finally {
    looseLoading.value = false
  }
}

watch(props.ctx.bootDetached, on => {
  if (on) void loadLooseVolumes()
}, { immediate: true })

const looseVolumeGroups = computed(() => [{
  label: t.instDrawer.bootsOf(props.ctx.inst.value?.ad ?? ''),
  options: looseVolumes.value.map(v => ({
    value: v.id,
    label: `${v.displayName} · ${v.sizeInGBs} GB`
  }))
}])

const rescueTargets = computed(() => {
  const i = props.ctx.inst.value
  if (!i) return []
  return state.instances.filter(cand =>
    cand.id !== i.id &&
    cand.accountId === i.accountId &&
    cand.region === i.region &&
    cand.adFull === i.adFull &&
    cand.state === 'RUNNING'
  )
})

const rescueTargetGroups = computed(() => [{
  label: t.instDrawer.sameAdRunning,
  options: rescueTargets.value.map(x => {
    const shownIp = x.publicIp
      ? (state.privacyMode ? mask(x.publicIp, 'ip') : x.publicIp)
      : t.instDrawer.noPublicIp
    return { value: x.id, label: `${x.name} · ${shownIp}` }
  })
}])

const rescueSteps = computed(() => [
  t.instDrawer.rescue1,
  'lsblk',
  '',
  t.instDrawer.rescue2,
  'DEV=/dev/sdb',
  'sudo mkdir -p /mnt/rescue',
  'sudo mount ${DEV}1 /mnt/rescue',
  t.instDrawer.rescueUser,
  '',
  t.instDrawer.rescue3,
  'USER=ubuntu',
  'sudo mkdir -p /mnt/rescue/home/$USER/.ssh',
  t.instDrawer.rescueKey,
  'sudo chmod 700 /mnt/rescue/home/$USER/.ssh',
  'sudo chmod 600 /mnt/rescue/home/$USER/.ssh/authorized_keys',
  t.instDrawer.rescueUid,
  'sudo chown -R 1000:1000 /mnt/rescue/home/$USER/.ssh',
  '',
  t.instDrawer.rescue4,
  'sudo umount /mnt/rescue'
].join('\n'))

function attachToRescue() {
  const i = props.ctx.inst.value
  const volumeId = chosenVolume.value
  const target = rescueTargets.value.find(cand => cand.id === rescueTarget.value)
  if (!i || !volumeId || !target) return

  ask({
    level: 2,
    title: t.instDrawer.attachRescueTitle(i.name, target.name),
    body: t.instDrawer.attachRescueBody(target.name),
    okLabel: t.instDrawer.attachAsData,
    onConfirm: async () => {
      rescueBusy.value = true
      try {
        const res = await storage.attachVolume(
          i.accountId, i.region, target.id, volumeId, `rescue-${i.name}`
        )
        toast({ tone: 'success', title: t.instDrawer.attachedTo(target.name), body: res.notice })
        await props.ctx.loadDetail()
      } catch (err) {
        toastError(t.instDrawer.attachFailed, err)
      } finally {
        rescueBusy.value = false
      }
    }
  })
}

function detachData(attachmentId: string, name: string) {
  const i = props.ctx.inst.value
  if (!i) return
  ask({
    level: 2,
    title: t.instDrawer.detachTitle(name),
    body: t.instDrawer.detachBody,
    okLabel: t.instDrawer.detach,
    onConfirm: async () => {
      try {
        const res = await storage.detachVolume(attachmentId, i.accountId, i.region)
        toast({ tone: 'success', title: t.instDrawer.detached, body: res.notice })
        await props.ctx.loadDetail()
      } catch (err) {
        toastError(t.instDrawer.detachFailed, err)
      }
    }
  })
}

function reattachBoot() {
  const i = props.ctx.inst.value
  const volumeId = chosenVolume.value
  if (!i || !volumeId) return
  ask({
    level: 2,
    title: t.instDrawer.reattachTitle(i.name),
    body: t.instDrawer.reattachBody,
    okLabel: t.instDrawer.reattach,
    onConfirm: async () => {
      rescueBusy.value = true
      try {
        await storage.attachBootVolume(i.accountId, i.region, i.id, volumeId)
        toast({ tone: 'success', title: t.instDrawer.reattached, body: t.instDrawer.reattachedBody })
        await props.ctx.loadDetail()
      } catch (err) {
        toastError(t.instDrawer.reattachFailed, err)
      } finally {
        rescueBusy.value = false
      }
    }
  })
}
</script>

<template>
  <div v-if="ctx.inst.value && ctx.account.value" class="tab-stack">
    <BootVolumeEditor :instance="ctx.inst.value" :account="ctx.account.value"
                      :boot-volume-id="ctx.detail.value?.bootVolume?.id" />
    <ReplaceBootVolume :instance="ctx.inst.value" :account="ctx.account.value"
                       :detached="ctx.bootDetached.value && !!ctx.detail.value" />

    <SectionCard :title="t.instDrawer.blockVolumes">
      <SkeletonRows v-if="ctx.detailLoading.value" :rows="2" />
      <template v-else-if="(ctx.detail.value?.blockVolumes?.length ?? 0) > 0">
        <div v-for="v in ctx.detail.value?.blockVolumes ?? []" :key="v.volumeId" class="rule">
          <span class="rule__bar" :style="{ background: ctx.color.value }" />
          <span class="mono t-xs">{{ v.displayName }} · {{ v.sizeInGbs }} GB · VPU {{ v.vpusPerGb }}</span>
          <span class="rule__desc mono t-2xs dim-3">{{ v.device || v.state }}</span>
          <button v-if="v.attachmentId" class="btn btn--xs btn--warning"
                  @click="detachData(v.attachmentId, v.displayName)">{{ t.instDrawer.detach }}</button>
        </div>
      </template>
      <CheckList v-else :items="[{ tone: 'info', text: t.instDrawer.noBlockVolumes }]" />
    </SectionCard>

    <SectionCard :title="t.instDrawer.rescueMode" :note="t.instDrawer.rescueNote">
      <div v-if="!ctx.bootDetached.value" class="pad">
        <CheckList :items="[
          { tone: ctx.inst.value.state === 'STOPPED' ? 'ok' : 'warn',
            text: ctx.inst.value.state === 'STOPPED'
              ? t.instDrawer.canDetach
              : t.instDrawer.needStop },
          { tone: 'info', text: t.instDrawer.rescueUse }
        ]" />
        <button class="btn btn--sm btn--warning"
                :disabled="ctx.inst.value.state !== 'STOPPED' || !ctx.detail.value?.bootVolumeAttachmentId"
                @click="detachBoot()">{{ t.instDrawer.detachBoot }}</button>
      </div>

      <div v-else class="pad">
        <CheckList :items="[
          { tone: 'warn', text: t.instDrawer.detachedWarn },
          ...(rescueTargets.length
            ? [{ tone: 'info' as const,
                 text: t.instDrawer.rescueTargets(rescueTargets.length, ctx.inst.value.ad) }]
            : [{ tone: 'warn' as const,
                 text: t.instDrawer.noRescueTargets(ctx.inst.value.region, ctx.inst.value.ad) }])
        ]" />

        <div class="rescue">
          <span class="t-2xs dim-3">{{ t.instDrawer.volumeToRescue }}</span>
          <SelectMenu v-model="chosenVolume" :groups="looseVolumeGroups"
                      :placeholder="looseLoading ? t.common.loading : t.instDrawer.pickBoot"
                      :aria-label="t.instDrawer.bootToRescue" />
          <button class="btn btn--xs" :disabled="looseLoading" @click="loadLooseVolumes()">{{ t.instDrawer.reread }}</button>
        </div>
        <CheckList v-if="looseError"
                   :items="[{ tone: 'fail', text: t.instDrawer.looseFailed(looseError) }]" />
        <CheckList v-else-if="!looseLoading && !looseVolumes.length"
                   :items="[{ tone: 'warn', text: t.instDrawer.noLoose(ctx.inst.value.ad) }]" />

        <div v-if="rescueTargets.length" class="rescue">
          <span class="t-2xs dim-3">{{ t.instDrawer.attachTo }}</span>
          <SelectMenu v-model="rescueTarget" :groups="rescueTargetGroups"
                      :placeholder="t.instDrawer.pickRescue" :aria-label="t.instDrawer.rescueTarget" />
          <button class="btn btn--sm btn--primary"
                  :disabled="!rescueTarget || !chosenVolume || rescueBusy"
                  @click="attachToRescue()">{{ t.instDrawer.attachAsData }}</button>
        </div>

        <details class="rescue__how">
          <summary class="t-xs dim-2">{{ t.instDrawer.howToFix }}</summary>
          <CodeBlock :code="rescueSteps" />
        </details>

        <div class="rescue__back">
          <span class="t-2xs dim-3">{{ t.instDrawer.afterFix }}</span>
          <button class="btn btn--sm" :disabled="rescueBusy || !chosenVolume"
                  @click="reattachBoot()">{{ t.instDrawer.reattach }}</button>
        </div>
      </div>
    </SectionCard>
  </div>
</template>

<style scoped>
.tab-stack { display: flex; flex-direction: column; gap: 12px; }
.pad { padding: 14px 16px; display: flex; flex-direction: column; gap: 12px; }
.rule { display: flex; align-items: center; gap: 12px; padding: 10px 16px; border-bottom: 1px solid var(--border-subtle); }
.rule__bar { width: 3px; height: 22px; flex: 0 0 auto; border-radius: var(--radius-full); }
.rule__desc { margin-left: auto; text-align: right; white-space: nowrap; }
.rescue {
  display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-top: 10px;
}
.rescue__how { margin-top: 12px; }
.rescue__how summary { cursor: pointer; user-select: none; padding: 4px 0; }
.rescue__back {
  display: flex; align-items: center; gap: 8px; flex-wrap: wrap;
  margin-top: 14px; padding-top: 12px; border-top: 1px solid var(--border-subtle);
}
@media (max-width: 767px) {
  .pad { padding: 12px 14px; }
  .rule { flex-wrap: wrap; padding: 10px 14px; gap: 8px 10px; }
  .rule__desc { white-space: normal; text-align: left; }
}
</style>
