<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { onBeforeRouteLeave } from 'vue-router'

import PageHeader from '@/components/layout/PageHeader.vue'
import AppAlert from '@/components/ui/AppAlert.vue'
import AppField from '@/components/ui/AppField.vue'
import AppInput from '@/components/ui/AppInput.vue'
import WorkerAdvancedSection from '@/components/worker-tool/WorkerAdvancedSection.vue'
import WorkerCommandPreviewPanel, {
  type PreviewMode,
} from '@/components/worker-tool/WorkerCommandPreviewPanel.vue'
import WorkerCoreConfigFields from '@/components/worker-tool/WorkerCoreConfigFields.vue'
import WorkerFieldGrid from '@/components/worker-tool/WorkerFieldGrid.vue'
import WorkerProfileSelector from '@/components/worker-tool/WorkerProfileSelector.vue'
import WorkerSysConfigForm from '@/components/worker-tool/WorkerSysConfigForm.vue'
import {
  boxliteAdvancedFields,
  dockerAdvancedFields,
} from '@/components/worker-tool/workerFieldSpecs'
import { useCopyFeedback } from '@/composables/useCopyFeedback'
import {
  consumePrefill,
  useCallTimeoutSync,
  useTerminalLeaseClamp,
  useWorkerStartupTool,
} from '@/composables/useWorkerStartupTool'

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
  if (typeof document === 'undefined' || typeof URL.createObjectURL !== 'function') {
    throw new Error('File download is unavailable in this environment.')
  }
  const blob = new Blob([configTomlText.value], { type: 'application/toml;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = 'config.toml'
  anchor.style.display = 'none'
  document.body.appendChild(anchor)
  anchor.click()
  document.body.removeChild(anchor)
  URL.revokeObjectURL(url)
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

        <div v-if="workerKind === 'worker-docker'" key="docker" class="grid gap-4">
          <h2 class="m-0 text-base font-semibold">Core Configuration</h2>

          <WorkerCoreConfigFields
            :config="workerDockerConfig"
            :auto-call-timeout-sec="dockerAutoCallTimeoutSec"
            :show-prefilled-credential-hint="hasPrefilledCredentials"
            binary-path-placeholder="./onlyboxes-worker-docker"
          />

          <WorkerAdvancedSection test-id="docker-advanced-section">
            <WorkerFieldGrid :config="workerDockerConfig" :fields="dockerAdvancedFields" />
          </WorkerAdvancedSection>
        </div>

        <div v-else-if="workerKind === 'worker-boxlite'" key="boxlite" class="grid gap-4">
          <h2 class="m-0 text-base font-semibold">Core Configuration</h2>

          <WorkerCoreConfigFields
            :config="workerBoxliteConfig"
            :auto-call-timeout-sec="boxliteAutoCallTimeoutSec"
            :show-prefilled-credential-hint="hasPrefilledCredentials"
            binary-path-placeholder="./onlyboxes-worker-boxlite"
          >
            <AppField
              label="WORKER_BOXLITE_HOME"
              hint="Optional home directory for local Boxlite state."
              span
            >
              <AppInput
                v-model="workerBoxliteConfig.boxliteHome"
                trim
                placeholder="/var/lib/onlyboxes/boxlite"
              />
            </AppField>
          </WorkerCoreConfigFields>

          <WorkerAdvancedSection test-id="boxlite-advanced-section">
            <WorkerFieldGrid :config="workerBoxliteConfig" :fields="boxliteAdvancedFields" />
          </WorkerAdvancedSection>
        </div>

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
