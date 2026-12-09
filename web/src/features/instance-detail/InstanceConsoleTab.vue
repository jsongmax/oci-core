<script setup lang="ts">
import { ref } from 'vue'
import { t } from '@/i18n'
import { useStore } from '@/store'
import { instances as instancesApi } from '@/api'
import SectionCard from '@/components/SectionCard.vue'
import CheckList from '@/components/CheckList.vue'
import CodeBlock from '@/components/CodeBlock.vue'
import type { InstanceDetailWorkspace } from './useInstanceDetail'

const props = defineProps<{ ctx: InstanceDetailWorkspace }>()
const { toast, toastError } = useStore()

const sshPublicKey = ref('')
const consoleCreating = ref(false)
const consoleResult = ref<{ serialConsoleCommand: string; vncConsoleCommand: string } | null>(null)

async function createConsole() {
  const key = sshPublicKey.value.trim()
  if (!key) {
    toast({ tone: 'warning', title: t.instDrawer.needSshKey })
    return
  }
  if (!key.startsWith('ssh-rsa')) {
    toast({
      tone: 'warning',
      title: t.instDrawer.rsaOnlyTitle,
      body: t.instDrawer.rsaOnlyBody,
      command: 'ssh-keygen -t rsa -b 4096 -f ~/.ssh/oci_console'
    })
    return
  }
  consoleCreating.value = true
  try {
    const result = await instancesApi.console(props.ctx.getId(), key)
    consoleResult.value = result
    toast({ tone: 'success', title: t.instDrawer.consoleCreated, body: result.notice })
  } catch (err) {
    toastError(t.instDrawer.consoleFailed, err)
  } finally {
    consoleCreating.value = false
  }
}
</script>

<template>
  <div class="tab-stack">
    <SectionCard :title="t.instDrawer.serialConsole" :note="t.instDrawer.serialNote">
      <CheckList :items="[
        { tone: 'info', text: t.instDrawer.serialInfo1 },
        { tone: 'info', text: t.instDrawer.serialInfo2 }
      ]" />
    </SectionCard>

    <SectionCard :title="t.instDrawer.createConn">
      <div class="pad">
        <div class="field">
          <label for="conkey">{{ t.instDrawer.rsaKey }}</label>
          <textarea id="conkey" v-model="sshPublicKey" class="textarea" style="height: 68px"
                    spellcheck="false" placeholder="ssh-rsa AAAAB3NzaC1yc2E…" />
          <p class="hint">
            {{ t.instDrawer.rsaHint }}
            <code>ssh-keygen -t rsa -b 4096 -f ~/.ssh/oci_console</code>
          </p>
        </div>
        <button class="btn btn--sm" :disabled="consoleCreating" @click="createConsole()">
          {{ consoleCreating ? t.instDrawer.creating : t.instDrawer.createConsole }}
        </button>
      </div>
    </SectionCard>

    <template v-if="consoleResult">
      <SectionCard :title="t.instDrawer.serialCmd" :note="t.instDrawer.runLocally">
        <CodeBlock copyable :code="consoleResult.serialConsoleCommand" />
      </SectionCard>
      <SectionCard :title="t.instDrawer.vncCmd" :note="t.instDrawer.vncNote">
        <CodeBlock copyable :code="consoleResult.vncConsoleCommand" />
      </SectionCard>
    </template>
  </div>
</template>

<style scoped>
.tab-stack { display: flex; flex-direction: column; gap: 12px; }
.pad { padding: 14px 16px; display: flex; flex-direction: column; gap: 12px; }
@media (max-width: 767px) {
  .pad { padding: 12px 14px; }
}
</style>
