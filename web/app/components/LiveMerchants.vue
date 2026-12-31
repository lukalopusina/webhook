<script setup lang="ts">
// All merchants of the platform; a click opens one with its endpoints.
import type { LiveMerchant } from '~/types/live'

const props = defineProps<{ merchant?: string; shown: LiveMerchant[] }>()
const emit = defineEmits<{ close: [] }>()

const runtime = useRuntimeConfig()
const { data: config } = usePlatformConfig()
const { merchants, load } = useMerchants()

const chosen = ref(props.merchant ?? '')
const current = computed(() => merchants.value.find((m) => m.id === chosen.value))
const search = ref('')
const found = computed(() => {
  const q = search.value.trim().toLowerCase()
  return merchants.value.filter((m) => !q || m.name.toLowerCase().includes(q) || m.id.includes(q))
})
const isShown = (id: string) => props.shown.some((m) => m.id === id)
const missingDemo = computed(() => DEMO_MERCHANTS.some((d) => !merchants.value.some((m) => m.name === d.name)))

const name = ref('')
const busy = ref(false)
const problem = ref('')
const loaded = ref(false)
async function run(fn: () => Promise<unknown>) {
  busy.value = true
  problem.value = ''
  try {
    await fn()
    await load()
  } catch (e) {
    problem.value = errorMessage(e)
  } finally {
    busy.value = false
    loaded.value = true
  }
}
const eventTypes = () => {
  if (!config.value) throw new Error('The API configuration is not loaded yet; try again.')
  return config.value.event_types
}
const add = () =>
  run(async () => {
    await addLiveMerchant(name.value.trim(), eventTypes(), runtime.public.webhookTargetUrl)
    name.value = ''
  })
const addDemo = () => run(async () => seedDemo(eventTypes(), runtime.public.webhookTargetUrl))
const resetCounters = () => {
  if (window.confirm('Set the counters of all simulated servers to 0 and forget the webhooks they received?')) {
    run(() => simulatorApi('/control/reset', { method: 'POST' }))
  }
}
onMounted(() => run(async () => {}))
</script>

<template>
  <LiveDialog :title="current?.name ?? 'All merchants'" @close="emit('close')">
    <template #header>
      <template v-if="chosen">
        <button class="small" @click="chosen = ''">← All merchants</button>
        <span class="mono muted">{{ chosen }}</span>
      </template>
      <span v-else-if="loaded" class="small muted">{{ fmtCount(merchants.length) }}</span>
    </template>
    <div class="body">
      <p v-if="problem" class="error-text note">{{ problem }}</p>
      <LiveMerchantDetails v-if="chosen" :id="chosen" :key="chosen" :name="current?.name ?? ''" />
      <template v-else>
        <div class="row">
          <input v-model="search" type="search" placeholder="Search by name or ID" aria-label="Search">
          <span class="spacer" />
          <form class="row" @submit.prevent="add">
            <input v-model="name" placeholder="New merchant" aria-label="New merchant name" maxlength="60">
            <button class="primary" :disabled="busy || !name.trim()">Add</button>
          </form>
          <button v-if="loaded && missingDemo" :disabled="busy" @click="addDemo">Load demo merchants</button>
          <button class="danger" :disabled="busy" @click="resetCounters">Reset counters</button>
        </div>
        <table v-if="found.length">
          <thead><tr><th>Name</th><th>ID</th><th>Created</th><th>In the diagram</th></tr></thead>
          <tbody>
            <tr v-for="m in found" :key="m.id" class="clickable" @click="chosen = m.id">
              <td><button class="link" @click.stop="chosen = m.id">{{ m.name }}</button></td>
              <td class="mono">{{ m.id }}</td>
              <td class="muted">{{ fmtDateTime(m.created_at).slice(0, 16) }}</td>
              <td>{{ isShown(m.id) ? 'yes' : '' }}</td>
            </tr>
          </tbody>
        </table>
        <p v-else-if="loaded" class="muted note">{{ merchants.length ? 'Nothing matches.' : 'No merchants yet. Load the demo merchants or add one.' }}</p>
        <p class="small muted note">The diagram shows the demo merchants and those added on this page, up to {{ MAX_LIVE_MERCHANTS }}. Orders are sent only for them.</p>
      </template>
    </div>
  </LiveDialog>
</template>

<style scoped>
.body { flex: 1; min-height: 0; overflow: auto; padding: 16px; display: flex; flex-direction: column; gap: 14px; }
.note { margin: 0; }
.link { padding: 0; background: none; border: none; color: var(--accent); text-align: left; }
.link:hover { text-decoration: underline; }
input[type='search'] { width: 260px; }
</style>
