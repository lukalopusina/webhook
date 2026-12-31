<script setup lang="ts">
defineProps<{ id: string; merchant: string }>()
const dialog = useLiveDialog()
</script>

<template>
  <button class="small primary" @click="dialog = { kind: 'order', merchant, order: id }">Follow this order</button>
  <span class="small muted"> its events, webhooks and next steps</span>
</template>
