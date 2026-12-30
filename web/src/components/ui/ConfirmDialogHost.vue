<script setup lang="ts">
import AppButton from '@/components/ui/AppButton.vue'
import AppModal from '@/components/ui/AppModal.vue'
import { useConfirmHost } from '@/composables/useConfirm'

const { pending, accept, dismiss } = useConfirmHost()
</script>

<template>
  <AppModal v-if="pending" :title="pending.title" size="sm" @close="dismiss">
    <p class="m-0 text-sm leading-normal text-secondary">{{ pending.message }}</p>
    <code
      v-if="pending.detail"
      class="block rounded-default border border-stroke bg-surface-soft px-3 py-2 font-mono text-[13px] text-primary break-all"
      >{{ pending.detail }}</code
    >

    <template #footer>
      <AppButton size="sm" data-testid="confirm-dialog-cancel" @click="dismiss">Cancel</AppButton>
      <AppButton
        size="sm"
        :variant="pending.destructive ? 'danger' : 'primary'"
        data-testid="confirm-dialog-accept"
        autofocus
        @click="accept"
      >
        {{ pending.confirmLabel ?? 'Confirm' }}
      </AppButton>
    </template>
  </AppModal>
</template>
