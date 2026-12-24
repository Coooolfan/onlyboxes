<script setup lang="ts">
const modelValue = defineModel<string>({ required: true })
</script>

<template>
  <textarea
    v-model="modelValue"
    rows="3"
    class="ui-input rounded-md border px-3 py-2 text-sm disabled:cursor-not-allowed disabled:opacity-60"
  ></textarea>
</template>
