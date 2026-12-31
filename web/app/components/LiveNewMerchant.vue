<script setup lang="ts">
// Empty place below the merchants: type a name and add it.
const emit = defineEmits<{ run: [fn: () => Promise<unknown>] }>()

const { data: config } = usePlatformConfig()
const runtime = useRuntimeConfig()
const name = ref('')
const adding = ref(false)

function add() {
  const value = name.value.trim()
  if (!value || adding.value) return
  adding.value = true
  emit('run', async () => {
    try {
      // Without event types the merchant would never receive a webhook.
      if (!config.value) throw new Error('The API configuration is not loaded yet; try again.')
      await addLiveMerchant(value, config.value.event_types, runtime.public.webhookTargetUrl)
      name.value = ''
    } finally {
      adding.value = false
    }
  })
}
</script>

<template>
  <form class="new-merchant" @submit.prevent="add">
    <input v-model="name" placeholder="New merchant" aria-label="New merchant name" maxlength="60" :readonly="adding" />
    <button type="submit" :disabled="adding || !name.trim()">{{ adding ? 'Adding…' : 'Add' }}</button>
  </form>
</template>

<style scoped>
.new-merchant {
  display: flex;
  align-items: center;
  gap: 8px;
  height: 100%;
  padding: 6px 12px;
  border: 1px dashed #465069;
  border-left-width: 4px;
  border-radius: 6px;
}
.new-merchant:focus-within { border-color: var(--accent); }
input { flex: 1; min-width: 0; padding: 4px 8px; }
button { padding: 4px 12px; }
</style>
