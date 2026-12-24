<script setup lang="ts" generic="T extends string">
export type SegmentedOption<T extends string> = {
  value: T
  label: string
  testId?: string
}

type Size = 'sm' | 'md'

withDefaults(
  defineProps<{
    options: ReadonlyArray<SegmentedOption<T>>
    size?: Size
    ariaLabel?: string
  }>(),
  { size: 'md' },
)

const modelValue = defineModel<T>({ required: true })

const sizeClass: Record<Size, string> = {
  sm: 'px-3 py-1 text-[13px]',
  md: 'px-4 py-1.5 text-[13px]',
}
</script>

<template>
  <div
    class="inline-flex w-fit items-center gap-1 rounded-default border border-stroke bg-surface p-1"
    role="tablist"
    :aria-label="ariaLabel"
  >
    <button
      v-for="option in options"
      :key="option.value"
      type="button"
      role="tab"
      :aria-selected="modelValue === option.value"
      :data-testid="option.testId"
      class="ui-focusable cursor-pointer rounded-[6px] font-medium transition-[background-color,color] duration-200"
      :class="[
        sizeClass[size],
        modelValue === option.value
          ? 'bg-accent text-accent-contrast'
          : 'bg-transparent text-secondary hover:bg-surface-soft hover:text-primary',
      ]"
      @click="modelValue = option.value"
    >
      {{ option.label }}
    </button>
  </div>
</template>
