<script setup lang="ts">
/**
 * 替换引导卷（重装系统）。
 *
 * 对应 Oracle 控制台的 Replace boot volume：实例、OCID、A1 容量都保留，只换系统盘。
 * 在 A1 紧张的区域里，这比「终止再重建」安全得多——删掉的机器很可能再也抢不回来。
 *
 * 旧引导卷默认随替换删除：Oracle 默认保留，而免费号的块存储总共只有 200 GB，
 * 一台 100 GB 的机器重装一次就满了。保留下来的旧盘在这里集中列出，方便清理。
 */
import { t } from '@/i18n'
import { computed, ref, watch } from 'vue'
import type { Account, Instance } from '@/types'
import type { ResourceVolumeDTO } from '@/api/types'
import { useStore } from '@/store'
import { accounts as accountsApi, instances as instancesApi, launch as launchApi, type ImageDTO } from '@/api'
import SectionCard from '@/components/SectionCard.vue'
import CheckList from '@/components/CheckList.vue'
import SwitchRow from '@/components/SwitchRow.vue'
import SkeletonRows from '@/components/SkeletonRows.vue'
import { ALWAYS_FREE } from '@/lib/freetier'
import { getLifecycleMeta } from '@/lib/lifecycle'
import { dateText } from '@/lib/adapt'

/** detached：引导卷已分离（或分离后删掉了）。Oracle 只能替换挂着的引导卷。 */
const props = defineProps<{ instance: Instance; account: Account; detached?: boolean }>()

const { ask, toast, toastError, trackJob, loadAccounts } = useStore()

/** Oracle 对引导卷的最小容量要求，与后端 instancesvc.MinBootVolumeGB 一致。 */
const MIN_BOOT_GB = 50

const open = ref(false)
const loading = ref(false)
const loadError = ref('')
const submitting = ref(false)
const images = ref<ImageDTO[]>([])

const imageId = ref('')
const sizeGb = ref(Math.max(props.instance.bootGb || 0, MIN_BOOT_GB))
const preserveOld = ref(false)
const sshKey = ref('')
const cloudInit = ref('')

const osFilter = ref('')

const stable = computed(() => props.instance.state === 'RUNNING' || props.instance.state === 'STOPPED')

/** 换一台实例时表单全部作废，避免把上一台选的镜像提交到这一台。 */
watch(() => props.instance.id, () => {
  open.value = false
  images.value = []
  imageId.value = ''
  sizeGb.value = Math.max(props.instance.bootGb || 0, MIN_BOOT_GB)
  preserveOld.value = false
  looseVolumes.value = []
  looseError.value = ''
  sshKey.value = ''
  cloudInit.value = ''
  osFilter.value = ''
})

async function loadImages() {
  const key = props.instance.id
  loading.value = true
  loadError.value = ''
  try {
    // 按规格过滤：ARM 与 x86 镜像不通用，选错了新盘一样起不来。
    const { images: list } = await launchApi.images(
      props.instance.accountId, props.instance.region, props.instance.shape)
    if (key !== props.instance.id) return
    images.value = list
    if (!list.some(i => i.id === imageId.value)) {
      const ubuntu = list.find(i => i.operatingSystem.includes('Ubuntu'))
      imageId.value = (ubuntu ?? list[0])?.id ?? ''
    }
  } catch (err) {
    if (key !== props.instance.id) return
    images.value = []
    loadError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (key === props.instance.id) loading.value = false
  }
}

function toggle() {
  open.value = !open.value
  if (open.value && images.value.length === 0) void loadImages()
  if (open.value) void loadLooseVolumes()
}

/* ---------- 未挂载的旧引导卷 ---------- */

/** 本区域里没挂在任何实例上的引导卷：以前重装时保留下来的旧盘多半在这里。 */
const looseVolumes = ref<ResourceVolumeDTO[]>([])
const looseError = ref('')
const deleting = ref('')

const looseGb = computed(() => looseVolumes.value.reduce((n, v) => n + v.sizeInGbs, 0))

/** refresh 为 true 时绕过后端 2 分钟的资源缓存——刚换完盘时缓存里还是旧状态。 */
async function loadLooseVolumes(refresh = false): Promise<ResourceVolumeDTO[]> {
  const { id: key, accountId, region } = props.instance
  looseError.value = ''
  try {
    const res = await accountsApi.resources(accountId, region, refresh)
    if (key !== props.instance.id) return []
    looseVolumes.value = (res.volumes ?? []).filter(v =>
      v.kind === 'boot' && v.region === region &&
      v.attachedTo.length === 0 && v.lifecycleState === 'AVAILABLE')
  } catch (err) {
    if (key !== props.instance.id) return []
    looseVolumes.value = []
    looseError.value = err instanceof Error ? err.message : String(err)
  }
  return looseVolumes.value
}

/** 删卷：L3，回传卷名，与资源清单页同一条接口。服务端会再确认卷没挂着。 */
function deleteLoose(v: ResourceVolumeDTO) {
  const name = v.displayName || v.id
  const kind = t.resources.bootVolume
  const accountId = props.instance.accountId
  ask({
    level: 3,
    title: t.resources.deleteVolTitle(kind, name),
    body: t.resources.deleteVolBody,
    noun: name, nounLabel: t.resources.volName,
    losses: [t.resources.volLoss(kind, name, v.sizeInGbs)],
    okLabel: t.resources.deletePermanently,
    onConfirm: async () => {
      deleting.value = v.id
      try {
        const { notice } = await accountsApi.deleteVolume(accountId, v.id, v.region, 'boot', name)
        looseVolumes.value = looseVolumes.value.filter(x => x.id !== v.id)
        toast({ tone: 'success', title: t.resources.volDeleted(kind, name), body: notice || undefined })
        // 额度条读的是账号上的 blockUsed，删完顺手刷新。
        void loadAccounts().catch(() => undefined)
      } catch (err) {
        toastError(t.resources.failed(t.resources.deleteVol), err)
      } finally {
        deleting.value = ''
      }
    }
  })
}

/** 去掉镜像名末尾的构建日期，同一版本只留最新一次构建。 */
const family = (im: ImageDTO) =>
  (im.displayName || '').replace(/-\d{4}\.\d{2}\.\d{2}-\d+$/, '') ||
  `${im.operatingSystem} ${im.operatingSystemVersion}`

const osFamilies = computed(() => {
  const count = new Map<string, number>()
  for (const im of images.value) count.set(im.operatingSystem, (count.get(im.operatingSystem) ?? 0) + 1)
  return [...count.entries()].sort((a, b) => b[1] - a[1]).map(([os, n]) => ({ os, n }))
})

const visibleImages = computed(() => {
  const newest = new Map<string, ImageDTO>()
  for (const im of images.value) {
    if (osFilter.value && im.operatingSystem !== osFilter.value) continue
    const k = family(im)
    const prev = newest.get(k)
    if (!prev || new Date(im.timeCreated) > new Date(prev.timeCreated)) newest.set(k, im)
  }
  return [...newest.values()]
})

const selected = computed(() => images.value.find(i => i.id === imageId.value))
const imageLabel = (im: ImageDTO) => im.displayName || `${im.operatingSystem} ${im.operatingSystemVersion}`

const sizeValid = computed(() => Number.isInteger(sizeGb.value) && sizeGb.value >= MIN_BOOT_GB)
/**
 * 块存储还剩多少额度（GB）。读不到或不设上限时为 null，不拦。
 *
 * 不管保不保留旧盘都要看：Oracle 先建好新盘、换上后才删旧盘，
 * 替换那一刻新旧两块同时存在，空余额度必须放得下整块新盘。
 */
const blockRoom = computed(() => {
  const q = props.account.quota
  if (q.unlimited.block || !q.blockLimit) return null
  return Math.max(0, q.blockLimit - q.blockUsed)
})
const noRoom = computed(() => blockRoom.value !== null && sizeGb.value > blockRoom.value)

const canSubmit = computed(() =>
  stable.value && !props.detached && !noRoom.value &&
  !!imageId.value && sizeValid.value && !submitting.value)

/**
 * 替换后块存储总用量（GB）。保留旧盘时旧盘继续占着，新盘再加上去；
 * 不保留时只是把旧盘换成新盘。blockUsed 读不到时为 0，宁可不报也不乱报。
 */
const projectedBlockGb = computed(() => {
  const used = props.account.quota.blockUsed
  if (!used) return 0
  return preserveOld.value ? used + sizeGb.value : used - (props.instance.bootGb || 0) + sizeGb.value
})

/** 保留旧盘会让总量超出永久免费额度时，说清楚超多少、什么后果。 */
const overFreeNote = computed(() => {
  const total = projectedBlockGb.value
  const over = total - ALWAYS_FREE.blockGB
  if (!preserveOld.value || over <= 0) return ''
  return props.account.tier === 'trial'
    ? t.bootVol.replaceOverFreeTrial(total, ALWAYS_FREE.blockGB, over)
    : t.bootVol.replaceOverFreePaid(total, ALWAYS_FREE.blockGB, over)
})

const checks = computed(() => {
  const items: { tone: 'ok' | 'warn' | 'info' | 'fail'; text: string }[] = []
  if (props.detached) items.push({ tone: 'fail', text: t.bootVol.replaceDetached })
  if (noRoom.value && blockRoom.value !== null) {
    items.push({ tone: 'fail', text: t.bootVol.replaceNoRoom(sizeGb.value, blockRoom.value, sizeGb.value - blockRoom.value) })
  }
  if (!stable.value) {
    items.push({ tone: 'fail', text: t.bootVol.replaceTransitional(getLifecycleMeta(props.instance.state).label) })
  } else if (props.instance.state === 'RUNNING') {
    items.push({ tone: 'warn', text: t.bootVol.replaceRunning })
  }
  items.push({ tone: 'warn', text: t.bootVol.replaceFresh })
  if (!preserveOld.value) {
    items.push({ tone: 'warn', text: t.bootVol.replaceDeleteOld })
  } else if (overFreeNote.value) {
    items.push({ tone: 'warn', text: overFreeNote.value })
  } else {
    items.push({ tone: 'info', text: t.bootVol.replaceKeepOld(ALWAYS_FREE.blockGB) })
  }
  items.push({ tone: 'info', text: t.bootVol.replaceKeeps })
  return items
})

function submit() {
  if (!canSubmit.value || !selected.value) return
  const name = props.instance.name
  const label = imageLabel(selected.value)
  const losses = [t.bootVol.lossSystem]
  if (!preserveOld.value) losses.push(t.bootVol.lossOldVolume)

  ask({
    level: 3,
    title: t.bootVol.replaceConfirmTitle(name),
    body: t.bootVol.replaceConfirmBody(label, sizeGb.value),
    noun: name,
    nounLabel: t.rowActions.instanceName,
    losses,
    okLabel: t.bootVol.replaceButton,
    onConfirm: async () => {
      submitting.value = true
      try {
        const { job } = await instancesApi.replaceBootVolume(props.instance.id, {
          imageId: imageId.value,
          bootVolumeGb: sizeGb.value,
          preserveBootVolume: preserveOld.value,
          sshPublicKey: sshKey.value.trim() || undefined,
          cloudInit: cloudInit.value.trim() || undefined,
          confirm: name
        })
        const kept = preserveOld.value
        trackJob(job, {
          onSuccess: done => {
            toast({ tone: 'success', title: t.store.jobDone(done.title), body: done.summary })
            void loadAccounts().catch(() => undefined)
            // 保留了旧盘的话，换完马上把未挂载的盘列出来，提醒清理。
            if (kept) {
              void loadLooseVolumes(true).then(list => {
                if (!list.length) return
                const gb = list.reduce((n, v) => n + v.sizeInGbs, 0)
                toast({ tone: 'warning', title: t.bootVol.replaceDoneLoose(name, list.length, gb) }, 12000)
              })
            }
          }
        })
        open.value = false
      } catch (err) {
        toastError(t.bootVol.replaceFailed, err)
      } finally {
        submitting.value = false
      }
    }
  })
}
</script>

<template>
  <SectionCard :title="t.bootVol.replaceTitle" :note="t.bootVol.replaceNote">
    <div v-if="!open" class="pad">
      <p class="t-xs dim-3 lead">
        {{ t.bootVol.replaceLead }}
      </p>
      <button class="btn btn--sm btn--warning" @click="toggle()">{{ t.bootVol.pickSystem }}</button>
    </div>

    <template v-else>
      <SkeletonRows v-if="loading" :rows="3" />
      <div v-else-if="loadError" class="pad">
        <CheckList :items="[{ tone: 'fail', text: t.bootVol.imagesFailed(loadError) }]" />
        <button class="btn btn--sm" @click="loadImages()">{{ t.common.retry }}</button>
      </div>
      <p v-else-if="images.length === 0" class="pad t-xs dim-3">{{ t.bootVol.noImages }}</p>
      <template v-else>
        <div class="imgbar">
          <button class="chip" :class="{ 'is-on': osFilter === '' }" @click="osFilter = ''">
            {{ t.common.all }} <span class="chip__n">{{ images.length }}</span>
          </button>
          <button v-for="f in osFamilies" :key="f.os" class="chip" :class="{ 'is-on': osFilter === f.os }"
                  @click="osFilter = osFilter === f.os ? '' : f.os">
            {{ f.os }} <span class="chip__n">{{ f.n }}</span>
          </button>
        </div>
        <div class="imglist">
          <button v-for="im in visibleImages" :key="im.id" class="opt"
                  :class="{ 'is-picked': imageId === im.id }" @click="imageId = im.id">
            <span class="opt__radio" />
            <span class="opt__text">
              <span class="opt__title">{{ imageLabel(im) }}</span>
              <span class="opt__sub">{{ im.operatingSystem }} {{ im.operatingSystemVersion }}</span>
            </span>
          </button>
        </div>
      </template>

      <div class="pad">
        <div class="field">
          <label for="rbv-size">{{ t.bootVol.bootSizeGb }}</label>
          <input id="rbv-size" v-model.number="sizeGb" type="number" :min="MIN_BOOT_GB" step="1" class="input mono" />
          <p v-if="!sizeValid" class="hint hint--bad">{{ t.bootVol.minGb(MIN_BOOT_GB) }}</p>
        </div>
        <div class="field">
          <label for="rbv-ssh">{{ t.bootVol.sshKey }}</label>
          <textarea id="rbv-ssh" v-model="sshKey" class="textarea" style="height: 68px"
                    spellcheck="false" placeholder="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5…" />
          <p class="hint">{{ t.bootVol.sshKeepHint }}</p>
        </div>
        <div class="field">
          <label for="rbv-ci">{{ t.bootVol.cloudInit }}</label>
          <textarea id="rbv-ci" v-model="cloudInit" class="textarea" style="height: 90px"
                    spellcheck="false" placeholder="#cloud-config" />
        </div>
      </div>
      <SwitchRow v-model="preserveOld" :title="t.bootVol.keepOld" :sub="t.bootVol.keepOldSub" />
      <div class="pad">
        <CheckList :items="checks" />
        <div class="actions">
          <button class="btn btn--sm btn--danger" :disabled="!canSubmit" @click="submit()">
            {{ submitting ? t.common.submitting : t.bootVol.replaceButton }}
          </button>
          <button class="btn btn--sm" :disabled="submitting" @click="toggle()">{{ t.common.cancel }}</button>
        </div>
      </div>
    </template>

    <div v-if="looseError" class="pad loose">
      <CheckList :items="[{ tone: 'fail', text: t.bootVol.looseFailed(looseError) }]" />
    </div>
    <div v-else-if="looseVolumes.length" class="loose">
      <div class="pad">
        <CheckList :items="[{ tone: 'warn', text: t.bootVol.looseTitle(looseVolumes.length, looseGb) }]" />
        <p class="hint">{{ t.bootVol.looseSub }}</p>
      </div>
      <div v-for="v in looseVolumes" :key="v.id" class="vol">
        <span class="opt__text">
          <span class="opt__title">{{ v.displayName || v.id }}</span>
          <span class="opt__sub">{{ t.bootVol.looseItem(v.sizeInGbs, dateText(v.timeCreated)) }}</span>
        </span>
        <button class="btn btn--xs btn--danger" :disabled="!!deleting" @click="deleteLoose(v)">
          {{ deleting === v.id ? t.common.submitting : t.common.delete }}
        </button>
      </div>
    </div>
  </SectionCard>
</template>

<style scoped>
.pad { padding: 14px 16px; display: flex; flex-direction: column; gap: 14px; }
.lead { margin: 0; line-height: 1.7; }
.imgbar {
  display: flex; flex-wrap: wrap; gap: 6px;
  padding: 12px 16px; border-bottom: 1px solid var(--border-subtle);
}
.chip {
  display: inline-flex; align-items: center; gap: 5px;
  padding: 3px 9px; border-radius: var(--radius-full);
  border: 1px solid var(--border-default); background: transparent;
  color: var(--text-secondary); font-size: 11px; cursor: pointer;
}
.chip:hover { background: var(--bg-hover); }
.chip.is-on { border-color: var(--accent); color: var(--accent); }
.chip__n { font-size: 10px; color: var(--text-tertiary); }
.chip.is-on .chip__n { color: var(--accent); }
.imglist { max-height: 280px; overflow-y: auto; }
.opt {
  display: flex; align-items: center; gap: 11px; width: 100%; padding: 11px 16px;
  border: 0; border-bottom: 1px solid var(--border-subtle); background: transparent;
  color: var(--text-primary); cursor: pointer; text-align: left;
}
.opt:hover { background: var(--bg-hover); }
.opt.is-picked { background: var(--accent-soft); }
.opt__radio { width: 15px; height: 15px; flex: 0 0 auto; border-radius: var(--radius-full); border: 1px solid var(--border-strong); }
.opt.is-picked .opt__radio { border-color: var(--accent); background: var(--accent); }
.opt__text { flex: 1 1 auto; min-width: 0; display: flex; flex-direction: column; }
.opt__title { font-size: 13px; font-weight: 500; }
.opt__sub { font-size: 11px; color: var(--text-tertiary); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.hint { margin: 0; font-size: 11px; color: var(--text-tertiary); line-height: 16px; }
.hint--bad { color: var(--danger); }
.actions { display: flex; gap: 8px; }
.loose { border-top: 1px solid var(--border-subtle); }
.vol {
  display: flex; align-items: center; gap: 11px; padding: 10px 16px;
  border-top: 1px solid var(--border-subtle);
}
</style>
