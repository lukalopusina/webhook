<script setup lang="ts">
// Small line of recent values, newest on the right; gaps where a value is missing.
const props = withDefaults(
  defineProps<{ values: (number | null)[]; width?: number; height?: number; points?: number; color?: string }>(),
  { width: 110, height: 26, points: 120, color: 'var(--accent)' },
)
const path = computed(() => {
  const max = Math.max(1, ...props.values.map((v) => v ?? 0))
  const step = props.width / (props.points - 1)
  const offset = props.points - props.values.length
  let d = ''
  let pen = false
  props.values.forEach((v, i) => {
    if (v == null) {
      pen = false
      return
    }
    const y = props.height - 1 - (v / max) * (props.height - 2)
    d += `${pen ? 'L' : 'M'}${((offset + i) * step).toFixed(1)} ${y.toFixed(1)}`
    pen = true
  })
  return d
})
</script>

<template>
  <svg :width="width" :height="height" :viewBox="`0 0 ${width} ${height}`" aria-hidden="true">
    <path :d="path" fill="none" :stroke="color" stroke-width="1.5" />
  </svg>
</template>
