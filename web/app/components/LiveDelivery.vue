<script setup lang="ts">
// One delivery with every try, and its replay when it failed for good.
import type { Delivery } from '~/types/api'

const props = defineProps<{ id: string; merchant: string; jobs: boolean }>()
const emit = defineEmits<{ changed: [] }>()

const path = computed(() => `/v1/merchants/${props.merchant}/deliveries/${props.id}`)
const delivery = ref<Delivery | null>(null)
const problem = ref('')
const busy = ref(false)

async function refresh() {
  try {
    delivery.value = await platformApi<Delivery>(path.value)
  } catch (e) {
    problem.value = errorMessage(e)
  }
}
async function replay() {
  busy.value = true
  problem.value = ''
  try {
    await platformApi(`${path.value}/replay`, { method: 'POST' })
    await refresh()
    emit('changed')
  } catch (e) {
    problem.value = errorMessage(e)
  } finally {
    busy.value = false
  }
}
onMounted(refresh)
usePolling(refresh, 2000, computed(() => ['pending', 'retrying'].includes(delivery.value?.status ?? '')))
</script>

<template>
  <div class="stack">
    <div v-if="delivery" class="row">
      <StatusBadge :status="delivery.status" />
      <span>{{ delivery.event_type }}</span>
      <span class="mono muted">{{ delivery.endpoint_url }}</span>
      <span v-if="delivery.status === 'retrying'" class="small muted">next try {{ fmtTime(delivery.next_attempt_at) }}</span>
      <template v-if="delivery.status === 'failed'">
        <button v-if="jobs" class="small primary" :disabled="busy" @click="replay">Replay</button>
        <span v-else class="small muted">This stage cannot replay it; stages 5 and 6 can.</span>
      </template>
    </div>
    <p v-if="problem" class="error-text note">{{ problem }}</p>
    <table v-if="delivery?.attempts?.length">
      <thead><tr><th>Try</th><th>Started</th><th>Duration</th><th>HTTP</th><th>Answer or error</th></tr></thead>
      <tbody>
        <tr v-for="a in delivery.attempts" :key="a.attempt_number">
          <td>{{ a.attempt_number }}</td>
          <td class="mono">{{ fmtTime(a.started_at) }}</td>
          <td>{{ fmtMs(a.duration_ms) }}</td>
          <td>{{ a.status_code || '–' }}</td>
          <td class="mono">{{ a.error || a.response_body }}</td>
        </tr>
      </tbody>
    </table>
    <p v-else-if="delivery" class="muted small note">Not tried yet.</p>
  </div>
</template>

<style scoped>
.note { margin: 0; }
table { width: auto; min-width: 560px; }
</style>
