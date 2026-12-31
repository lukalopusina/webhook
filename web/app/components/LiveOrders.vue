<script setup lang="ts">
import type { LiveLoad } from '~/types/live'

defineProps<{ load: LiveLoad }>()
const emit = defineEmits<{ run: [fn: () => Promise<unknown>]; one: [] }>()
const burst = ref(200)
</script>

<template>
  <div class="stack">
    <LiveSlider
      :model-value="load.orders_per_second"
      :min="0" :max="200" :step="1"
      label="Orders per second"
      :format="(v) => `${v} orders/s`"
      @commit="(v) => emit('run', () => setLoad({ orders_per_second: v }))"
    />
    <div class="row nowrap">
      <button class="small" :class="{ primary: load.paused }" @click="emit('run', () => setLoad({ paused: !load.paused }))">
        {{ load.paused ? 'Resume' : 'Pause' }}
      </button>
      <button class="small" @click="emit('one')">Create one order…</button>
    </div>
    <form class="row nowrap" @submit.prevent="emit('run', () => setLoad({ burst }))">
      <input v-model.number="burst" type="number" min="1" max="2000" required class="narrow" aria-label="Number of orders">
      <button class="small">Send at once</button>
    </form>
    <label class="check">
      <input type="checkbox" :checked="load.full_orders" @change="(e) => emit('run', () => setLoad({ full_orders: (e.target as HTMLInputElement).checked }))">
      Also ship and deliver every order (4 events instead of 2)
    </label>
    <span v-if="load.burst_left" class="small muted">{{ load.burst_left }} left to send</span>
  </div>
</template>

<style scoped>
button { flex: 1 1 auto; padding-block: 4px; white-space: nowrap; }
</style>
