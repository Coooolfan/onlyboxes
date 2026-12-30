<script setup lang="ts">
import { computed } from 'vue'

import AppAlert from '@/components/ui/AppAlert.vue'
import AppButton from '@/components/ui/AppButton.vue'
import AppSegmented from '@/components/ui/AppSegmented.vue'
import CopyButton from '@/components/ui/CopyButton.vue'
import type { CopyStatus } from '@/composables/useCopyFeedback'

export type PreviewMode = 'command' | 'config-file'

defineProps<{
  commandText: string
  configTomlText: string
  errors: string[]
  warnings: string[]
  copyStatus: CopyStatus
  copyDisabled: boolean
  downloadDisabled: boolean
}>()

const previewMode = defineModel<PreviewMode>('previewMode', { required: true })

const emit = defineEmits<{
  copy: []
  download: []
}>()

const previewModeOptions = [
  { value: 'command', label: 'Startup Command', testId: 'preview-mode-command-btn' },
  { value: 'config-file', label: 'config.toml', testId: 'preview-mode-config-file-btn' },
] as const satisfies ReadonlyArray<{ value: PreviewMode; label: string; testId: string }>

const isCommandMode = computed(() => previewMode.value === 'command')
</script>

<template>
  <div class="flex flex-col rounded-lg border border-stroke bg-surface shadow-card">
    <div class="flex flex-wrap items-center justify-between gap-3 border-b border-stroke px-4 py-3">
      <div>
        <p class="m-0 text-sm font-medium text-primary">
          {{ isCommandMode ? 'Startup Command Preview' : 'config.toml Preview' }}
        </p>
        <p class="m-0 text-xs text-secondary">
          {{
            isCommandMode
              ? 'Rendered in multiline shell format.'
              : 'Place the file next to the worker binary. Environment variables override it.'
          }}
        </p>
      </div>
      <div class="flex items-center gap-2">
        <AppSegmented
          v-model="previewMode"
          :options="previewModeOptions"
          size="sm"
          aria-label="Preview mode"
        />
        <CopyButton
          v-if="isCommandMode"
          variant="primary"
          label="Copy Startup Command"
          data-testid="copy-startup-command"
          :status="copyStatus"
          :disabled="copyDisabled"
          @copy="emit('copy')"
        />
        <AppButton
          v-else
          variant="primary"
          size="sm"
          icon="download"
          data-testid="download-config-file"
          :disabled="downloadDisabled"
          @click="emit('download')"
        >
          Download config.toml
        </AppButton>
      </div>
    </div>

    <div class="grid gap-3 p-4">
      <code
        v-if="isCommandMode"
        data-testid="startup-command-preview"
        class="block rounded-default border border-code-border bg-code-bg p-4 font-mono text-[13px] leading-[1.6] text-code-fg break-all whitespace-pre-wrap"
        >{{ commandText }}</code
      >
      <code
        v-else
        data-testid="config-file-preview"
        class="block rounded-default border border-code-border bg-code-bg p-4 font-mono text-[13px] leading-[1.6] text-code-fg break-all whitespace-pre-wrap"
        >{{ configTomlText || 'config.toml is not available for this startup preset.' }}</code
      >

      <AppAlert
        v-if="errors.length > 0 || warnings.length > 0"
        :tone="errors.length > 0 ? 'error' : 'warning'"
        title="Validation"
        class="text-xs"
      >
        <ul class="m-0 grid list-disc gap-1 pl-4">
          <li v-for="message in errors" :key="`error-${message}`" class="text-offline">
            {{ message }}
          </li>
          <li v-for="message in warnings" :key="`warning-${message}`" class="text-stale">
            {{ message }}
          </li>
        </ul>
      </AppAlert>
    </div>
  </div>
</template>
