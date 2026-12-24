<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { onBeforeRouteLeave } from 'vue-router'

import PageHeader from '@/components/layout/PageHeader.vue'
import AppAlert from '@/components/ui/AppAlert.vue'
import WorkerCommandPreviewPanel, {
  type PreviewMode,
} from '@/components/worker-tool/WorkerCommandPreviewPanel.vue'
import WorkerProfileSelector from '@/components/worker-tool/WorkerProfileSelector.vue'
import WorkerSandboxConfigForm from '@/components/worker-tool/WorkerSandboxConfigForm.vue'
import WorkerSysConfigForm from '@/components/worker-tool/WorkerSysConfigForm.vue'
import { useCopyFeedback } from '@/composables/useCopyFeedback'
import { useCallTimeoutSync, useTerminalLeaseClamp } from '@/composables/useWorkerConfigConstraints'
import { consumePrefill } from '@/composables/useWorkerStartupPrefill'
import { useWorkerStartupTool } from '@/composables/useWorkerStartupTool'
import { downloadTextFile } from '@/utils/download'

const leavePromptMessage =
  'WORKER_ID and WORKER_SECRET are already filled in. This is the last time the key will be visible. Please confirm you have saved them before leaving this page.'

const prefill = consumePrefill()
const hasPrefilledCredentials = prefill !== null

const {
  workerKind,
  workerDockerConfig,
  workerBoxliteConfig,
  workerSysConfig,
  commandText,
  configTomlText,
  errorMessages,
  warningMessages,
  canCopyCommand,
  canDownloadConfigFile,
  selectTemporaryProbePreset,
} = useWorkerStartupTool(prefill ?? undefined)

const previewMode = ref<PreviewMode>('command')

const dockerAutoCallTimeoutSec = useCallTimeoutSync(workerDockerConfig)
const boxliteAutoCallTimeoutSec = useCallTimeoutSync(workerBoxliteConfig)
const sysAutoCallTimeoutSec = useCallTimeoutSync(workerSysConfig)

useTerminalLeaseClamp(workerDockerConfig)
useTerminalLeaseClamp(workerBoxliteConfig)

const copyFeedback = useCopyFeedback({ fallbackErrorMessage: 'Failed to copy startup command.' })

const copyDisabled = computed(() => !canCopyCommand.value || copyFeedback.busy.value)
const downloadDisabled = computed(() => !canDownloadConfigFile.value)

function downloadConfigFile(): void {
  if (!canDownloadConfigFile.value) {
    return
  }
  downloadTextFile('config.toml', configTomlText.value, 'application/toml')
}

function handleBeforeUnload(event: BeforeUnloadEvent): void {
  event.preventDefault()
  event.returnValue = leavePromptMessage
}

onMounted(() => {
  if (hasPrefilledCredentials) {
    window.addEventListener('beforeunload', handleBeforeUnload)
  }
})

onBeforeRouteLeave(() => {
  if (!hasPrefilledCredentials) {
    return true
  }
  return window.confirm(leavePromptMessage)
})

onBeforeUnmount(() => {
  if (hasPrefilledCredentials) {
    window.removeEventListener('beforeunload', handleBeforeUnload)
  }
})
</script>

<template>
  <div class="grid gap-6">
    <PageHeader eyebrow="Onlyboxes / Worker Tool" title="Worker Startup Tool" hide-refresh>
      <template #subtitle>
        Configure startup parameters for worker-docker, worker-boxlite, and worker-sys, then copy a
        ready-to-run startup command.
      </template>
    </PageHeader>

    <section class="grid gap-4">
      <div class="ui-rise grid gap-5 rounded-lg border border-stroke bg-surface p-5 shadow-card">
        <WorkerProfileSelector v-model="workerKind" />

        <AppAlert
          v-if="hasPrefilledCredentials"
          tone="warning"
          with-icon
          data-testid="prefilled-credentials-notice"
        >
          WORKER_ID and WORKER_SECRET are already filled in from the worker creation result.
        </AppAlert>

        <div class="h-px bg-stroke/80"></div>

        <WorkerSandboxConfigForm
          v-if="workerKind === 'worker-docker'"
          key="docker"
          kind="docker"
          :config="workerDockerConfig"
          :auto-call-timeout-sec="dockerAutoCallTimeoutSec"
          :show-prefilled-credential-hint="hasPrefilledCredentials"
        />
        <WorkerSandboxConfigForm
          v-else-if="workerKind === 'worker-boxlite'"
          key="boxlite"
          kind="boxlite"
          :config="workerBoxliteConfig"
          :auto-call-timeout-sec="boxliteAutoCallTimeoutSec"
          :show-prefilled-credential-hint="hasPrefilledCredentials"
        />
        <WorkerSysConfigForm
          v-else
          :config="workerSysConfig"
          :auto-call-timeout-sec="sysAutoCallTimeoutSec"
          :show-prefilled-credential-hint="hasPrefilledCredentials"
          @apply-temporary-probe="selectTemporaryProbePreset"
        />
      </div>

      <WorkerCommandPreviewPanel
        v-model:preview-mode="previewMode"
        :command-text="commandText"
        :config-toml-text="configTomlText"
        :errors="errorMessages"
        :warnings="warningMessages"
        :copy-status="copyFeedback.status.value"
        :copy-disabled="copyDisabled"
        :download-disabled="downloadDisabled"
        @copy="copyFeedback.copy(commandText)"
        @download="downloadConfigFile"
      />
    </section>
  </div>
</template>
