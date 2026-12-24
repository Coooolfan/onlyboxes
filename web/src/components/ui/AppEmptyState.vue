<script setup lang="ts">
import AppIcon from '@/components/ui/AppIcon.vue'
import type { IconName } from '@/components/ui/icons'

defineProps<{
  title: string
  description?: string
  icon?: IconName
  dashed?: boolean
}>()
</script>

<template>
  <div
    class="grid justify-items-center gap-2 rounded-default border border-stroke bg-surface-soft px-6 py-10 text-center text-secondary"
    :class="dashed ? 'border-dashed' : ''"
  >
    <AppIcon v-if="icon" :name="icon" :size="22" class="text-tertiary" />
    <p class="m-0 text-sm font-medium text-primary">{{ title }}</p>
    <p v-if="description" class="m-0 max-w-[46ch] text-[13px] text-secondary">
      {{ description }}
    </p>
  </div>
</template>
