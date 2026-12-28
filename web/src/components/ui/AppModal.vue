<script setup lang="ts">
import { computed, onBeforeUnmount, ref, useId, watch } from 'vue'

import AppButton from '@/components/ui/AppButton.vue'

type ModalSize = 'sm' | 'md' | 'lg' | 'xl'

const props = withDefaults(
  defineProps<{
    open?: boolean
    title: string
    description?: string
    size?: ModalSize
    /** Extra classes applied to the dialog panel. */
    panelClass?: string
    /** Disables backdrop click, escape key and the close button. */
    persistent?: boolean
  }>(),
  {
    open: true,
    size: 'md',
    persistent: false,
  },
)

const emit = defineEmits<{ close: [] }>()

const widthClass: Record<ModalSize, string> = {
  sm: 'w-[min(440px,calc(100vw-3rem))]',
  md: 'w-[min(560px,calc(100vw-3rem))]',
  lg: 'w-[min(640px,calc(100vw-3rem))]',
  xl: 'w-[min(720px,calc(100vw-3rem))]',
}

const dialogRef = ref<HTMLDialogElement | null>(null)
const titleId = useId()
const descriptionId = computed(() => (props.description ? `${titleId}-desc` : undefined))
let backdropPointerDown = false
let unmounting = false

function requestClose(): void {
  if (props.persistent) {
    return
  }
  emit('close')
}

function handleNativeClose(): void {
  if (unmounting) {
    return
  }
  if (props.persistent && props.open) {
    if (dialogRef.value && !dialogRef.value.open) {
      dialogRef.value.showModal()
    }
    return
  }
  if (props.open) {
    emit('close')
  }
}

function handlePointerDown(event: PointerEvent): void {
  backdropPointerDown = event.target === dialogRef.value
}

function handleBackdropClick(event: MouseEvent): void {
  const shouldClose = backdropPointerDown && event.target === dialogRef.value
  backdropPointerDown = false
  if (shouldClose) {
    requestClose()
  }
}

watch(
  dialogRef,
  (dialog, prev) => {
    backdropPointerDown = false
    if (prev?.open) {
      prev.close()
    }
    if (dialog && !dialog.open) {
      dialog.showModal()
    }
  },
  { flush: 'post' },
)

onBeforeUnmount(() => {
  unmounting = true
  if (dialogRef.value?.open) {
    dialogRef.value.close()
  }
})
</script>

<template>
  <Teleport to="body">
    <dialog
      v-if="open"
      ref="dialogRef"
      class="ui-modal m-auto max-h-[calc(100dvh-3rem)] rounded-lg border border-stroke bg-surface p-0 text-primary shadow-modal open:flex"
      :class="[widthClass[size], panelClass]"
      :aria-labelledby="titleId"
      :aria-describedby="descriptionId"
      @cancel.prevent="requestClose"
      @close="handleNativeClose"
      @pointerdown="handlePointerDown"
      @click="handleBackdropClick"
    >
      <div class="flex max-h-[calc(100dvh-3rem)] w-full flex-col">
        <header class="flex items-start justify-between gap-4 border-b border-stroke px-6 py-5">
          <div class="grid gap-1">
            <h2 :id="titleId" class="m-0 text-xl font-semibold">{{ title }}</h2>
            <p v-if="description" :id="descriptionId" class="m-0 text-sm text-secondary">
              {{ description }}
            </p>
          </div>
          <AppButton
            v-if="!persistent"
            variant="ghost"
            size="sm"
            icon="close"
            icon-only
            aria-label="Close dialog"
            class="-mt-1 -mr-1.5"
            @click="requestClose"
          />
        </header>

        <div class="grid gap-5 overflow-y-auto p-6">
          <slot />
        </div>

        <footer
          v-if="$slots.footer"
          class="flex justify-end gap-3 rounded-b-lg border-t border-stroke px-6 py-5 max-[600px]:flex-col-reverse max-[600px]:[&>*]:w-full"
        >
          <slot name="footer" />
        </footer>
      </div>
    </dialog>
  </Teleport>
</template>
