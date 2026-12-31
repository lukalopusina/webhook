<script setup lang="ts">
const props = defineProps<{ status: string | number }>()

const tone = computed(() => {
  const s = props.status
  if (typeof s === 'number') {
    if (s >= 200 && s < 300) return 'ok'
    if (s === 429) return 'warn'
    return 'err'
  }
  if (['succeeded', 'delivered', 'paid', 'healthy', 'success'].includes(s)) return 'ok'
  if (['failed', 'down', 'cancelled', 'payment_failed', 'timeout'].includes(s)) return 'err'
  if (['pending', 'retrying', 'slow', 'unstable', 'rate-limited', 'refunded', 'custom'].includes(s)) return 'warn'
  return 'info'
})
</script>

<template>
  <span class="badge" :class="tone">{{ status }}</span>
</template>
