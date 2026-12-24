<script setup lang="ts">
import AppField from '@/components/ui/AppField.vue'
import AppInput from '@/components/ui/AppInput.vue'
import WorkerAdvancedSection from '@/components/worker-tool/WorkerAdvancedSection.vue'
import WorkerCoreConfigFields from '@/components/worker-tool/WorkerCoreConfigFields.vue'
import WorkerFieldGrid from '@/components/worker-tool/WorkerFieldGrid.vue'
import {
  boxliteAdvancedFields,
  dockerAdvancedFields,
} from '@/components/worker-tool/workerFieldSpecs'
import type {
  WorkerBoxliteStartupConfig,
  WorkerDockerStartupConfig,
} from '@/types/worker-startup-tool'

defineProps<{
  kind: 'docker' | 'boxlite'
  config: WorkerDockerStartupConfig | WorkerBoxliteStartupConfig
  autoCallTimeoutSec: number
  showPrefilledCredentialHint: boolean
}>()
</script>

<template>
  <div class="grid gap-4">
    <h2 class="m-0 text-base font-semibold">Core Configuration</h2>

    <WorkerCoreConfigFields
      :config="config"
      :auto-call-timeout-sec="autoCallTimeoutSec"
      :show-prefilled-credential-hint="showPrefilledCredentialHint"
      :binary-path-placeholder="`./onlyboxes-worker-${kind}`"
    >
      <AppField
        v-if="kind === 'boxlite'"
        label="WORKER_BOXLITE_HOME"
        hint="Optional home directory for local Boxlite state."
        span
      >
        <AppInput
          v-model="(config as WorkerBoxliteStartupConfig).boxliteHome"
          trim
          placeholder="/var/lib/onlyboxes/boxlite"
        />
      </AppField>
    </WorkerCoreConfigFields>

    <WorkerAdvancedSection :test-id="`${kind}-advanced-section`">
      <WorkerFieldGrid
        :config="config"
        :fields="kind === 'docker' ? dockerAdvancedFields : boxliteAdvancedFields"
      />
    </WorkerAdvancedSection>
  </div>
</template>
