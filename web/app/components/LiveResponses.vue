<script setup lang="ts">
// Response times of the API as the order generator measured them.
import type { LiveMerchant, LiveResponse } from '~/types/live'

const props = defineProps<{ merchants: LiveMerchant[] }>()
const emit = defineEmits<{ close: [] }>()

const MINUTES = [1, 5]
const minutes = ref(1)
const all = shallowRef<LiveResponse[] | null>(null)
const problem = ref('')
const live = ref(true)
async function refresh() {
  try {
    all.value = await controlApi<LiveResponse[]>('/responses', { timeout: 5000 })
    problem.value = ''
  } catch (e) {
    problem.value = errorMessage(e)
  }
}
onMounted(refresh)
usePolling(refresh, 2000, live)

// Counted back from the newest request, so a pause does not empty the window.
const end = computed(() => all.value?.at(-1)?.t ?? 0)
const start = computed(() => Math.max(end.value - minutes.value * 60_000, all.value?.[0]?.t ?? 0))
const shown = computed(() => (all.value ?? []).filter((r) => r.t >= start.value))
const row = (name: string, list: LiveResponse[]) => ({ name, failed: list.filter((r) => !r.ok).length, ...summarize(list.map((r) => r.ms)) })
const rows = computed(() => [
  row('All merchants', shown.value),
  ...props.merchants.map((m) => row(m.name, shown.value.filter((r) => r.merchant_id === m.id))).filter((r) => r.count),
])
const names = computed(() => props.merchants.map((m) => m.name))
const colors = computed(() => props.merchants.map((_, i) => merchantColor(i)))
const POINTS = 1500
const points = computed(() => {
  const name = new Map(props.merchants.map((m) => [m.id, m.name]))
  return shown.value.slice(-POINTS).map((r) => ({
    x: (r.t - start.value) / 1000, y: r.ms, series: name.get(r.merchant_id) ?? '', error: !r.ok,
  }))
})
</script>

<template>
  <LiveDialog title="API response times" @close="emit('close')">
    <template #header>
      <div class="row">
        <button v-for="m in MINUTES" :key="m" class="small" :class="{ chosen: m === minutes }" :aria-pressed="m === minutes" @click="minutes = m">
          Last {{ m }} min
        </button>
      </div>
    </template>
    <template #actions>
      <span class="small" :class="live ? 'live' : 'muted'">{{ live ? 'Live' : 'Paused' }}</span>
      <button class="small" @click="live = !live">{{ live ? 'Pause' : 'Continue' }}</button>
    </template>
    <div class="body">
      <p v-if="problem" class="error-text">{{ problem }}</p>
      <template v-if="shown.length">
        <ScatterChart :points="points" :series="names" :colors="colors" x-label="time (s), newest on the right" y-label="API response time" />
        <table>
          <thead>
            <tr>
              <th>Merchant</th><th class="num">Requests</th><th class="num">p50</th><th class="num">p95</th>
              <th class="num">p99</th><th class="num">max</th><th class="num">Failed</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="r in rows" :key="r.name">
              <td>{{ r.name }}</td>
              <td class="num">{{ fmtCount(r.count) }}</td>
              <td class="num">{{ fmtMs(r.p50) }}</td>
              <td class="num">{{ fmtMs(r.p95) }}</td>
              <td class="num">{{ fmtMs(r.p99) }}</td>
              <td class="num">{{ fmtMs(r.max) }}</td>
              <td class="num" :class="{ 'error-text': r.failed }">{{ r.failed }}</td>
            </tr>
          </tbody>
        </table>
        <p class="small muted">Requests of the order generator only, at most the last 3,000. The chart shows at most the last 1,500.</p>
      </template>
      <p v-else-if="all" class="muted">No requests yet. Resume the orders to measure.</p>
    </div>
  </LiveDialog>
</template>

<style scoped>
.body { flex: 1; min-height: 0; overflow: auto; padding: 16px; display: flex; flex-direction: column; gap: 16px; }
.chosen { border-color: var(--accent); color: var(--accent); }
.live { color: var(--ok); }
p { margin: 0; }
</style>
