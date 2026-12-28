<script setup lang="ts">
import { computed, ref } from 'vue'

import AppButton from '@/components/ui/AppButton.vue'

defineOptions({ inheritAttrs: false })

type InputType = 'text' | 'password' | 'number'

const props = withDefaults(
  defineProps<{
    modelValue: string | number
    type?: InputType
    /** Trims surrounding whitespace on input for text-like fields. */
    trim?: boolean
    /** Adds a show/hide toggle for password fields. */
    revealable?: boolean
    /** Constrains the control width, e.g. for short numeric inputs. */
    width?: string
  }>(),
  {
    type: 'text',
    trim: false,
    revealable: false,
  },
)

const emit = defineEmits<{ 'update:modelValue': [value: string | number] }>()

const inputRef = ref<HTMLInputElement | null>(null)
const revealed = ref(false)

const resolvedType = computed(() => {
  if (props.type === 'password' && props.revealable && revealed.value) {
    return 'text'
  }
  return props.type
})

const inputValue = computed(() => {
  if (
    props.type === 'number' &&
    typeof props.modelValue === 'number' &&
    !Number.isFinite(props.modelValue)
  ) {
    return ''
  }
  return props.modelValue
})

function focus(): void {
  inputRef.value?.focus()
}

defineExpose({ focus })

function handleInput(event: Event): void {
  const target = event.target as HTMLInputElement
  if (props.type === 'number') {
    emit('update:modelValue', target.value === '' ? Number.NaN : Number(target.value))
    return
  }
  emit('update:modelValue', props.trim ? target.value.trim() : target.value)
}
</script>

<template>
  <span class="flex min-w-0 items-center gap-2">
    <input
      ref="inputRef"
      :value="inputValue"
      :type="resolvedType"
      class="ui-input h-9 min-w-0 flex-1 rounded-md border px-3 text-sm disabled:cursor-not-allowed disabled:opacity-70"
      :style="width ? { flex: '0 0 auto', width } : undefined"
      v-bind="$attrs"
      @input="handleInput"
    />
    <AppButton
      v-if="type === 'password' && revealable"
      size="sm"
      :icon="revealed ? 'eye-off' : 'eye'"
      icon-only
      :aria-label="revealed ? 'Hide value' : 'Show value'"
      @click="revealed = !revealed"
    />
  </span>
</template>
