<script setup lang="ts">
// Range input that is not moved by the refresh every second: it follows
// modelValue except while the user drags it and shortly after.
const props = defineProps<{
  modelValue: number
  min: number
  max: number
  step: number
  label: string
  format: (v: number) => string
}>()
const emit = defineEmits<{ commit: [value: number] }>()

const local = ref(props.modelValue)
let heldUntil = 0
watch(
  () => props.modelValue,
  (v) => {
    if (Date.now() >= heldUntil) local.value = v
  },
)
function onInput(e: Event) {
  local.value = Number((e.target as HTMLInputElement).value)
  heldUntil = Date.now() + 10_000
}
function onChange() {
  heldUntil = Date.now() + 2_500
  emit('commit', local.value)
}
</script>

<template>
  <span class="slider">
    <input
      type="range"
      :min="min"
      :max="max"
      :step="step"
      :value="local"
      :aria-label="label"
      :aria-valuetext="format(local)"
      @input="onInput"
      @change="onChange"
    />
    <span class="slider-value">{{ format(local) }}</span>
  </span>
</template>

<style scoped>
.slider { display: inline-flex; align-items: center; gap: 8px; width: 100%; }
.slider input { flex: 1 1 56px; width: 56px; min-width: 0; padding: 0; accent-color: var(--accent); }
.slider-value { min-width: 48px; font-size: 12px; font-variant-numeric: tabular-nums; white-space: nowrap; }
</style>
