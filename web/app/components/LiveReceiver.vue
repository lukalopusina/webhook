<script setup lang="ts">
// The simulated server behind an endpoint: exact settings, counters, and the
// webhooks it received with the result of the signature check.
import type { Receiver, ReceiverConfig } from '~/types/api'

const props = defineProps<{ name: string }>()

const receiver = ref<Receiver | null>(null)
const draft = ref<ReceiverConfig | null>(null) // kept apart, so a refresh does not overwrite typing
const problem = ref('')
const path = computed(() => `/control/receivers/${props.name}`)

async function refresh() {
  try {
    receiver.value = await simulatorApi<Receiver>(path.value, { query: { limit: 30 } })
    draft.value ??= { ...receiver.value.config }
    problem.value = ''
  } catch (e) {
    problem.value = errorMessage(e)
  }
}
onMounted(refresh)
usePolling(refresh, 2000)

async function save(body: Partial<ReceiverConfig>) {
  try {
    draft.value = { ...(await simulatorApi<Receiver>(path.value, { method: 'PUT', body })).config }
    await refresh()
  } catch (e) {
    problem.value = errorMessage(e)
  }
}
function saveDraft() {
  const d = draft.value!
  return save({
    latency_min_ms: d.latency_min_ms, latency_max_ms: d.latency_max_ms, failure_rate: d.failure_rate,
    failure_status: d.failure_status, rate_limit_per_second: d.rate_limit_per_second, hang: d.hang,
  })
}
const signature = (v: boolean | null) => (v === null ? 'not checked' : v ? 'valid' : 'INVALID')
</script>

<template>
  <div class="stack receiver">
    <p v-if="problem" class="error-text note">{{ problem }}</p>
    <template v-if="receiver && draft">
      <form class="row fields" @submit.prevent="saveDraft">
        <label class="field">Preset
          <select :value="receiver.config.profile" @change="save({ profile: ($event.target as HTMLSelectElement).value })">
            <option v-if="!(PROFILES as readonly string[]).includes(receiver.config.profile)" :value="receiver.config.profile" disabled>{{ receiver.config.profile }}</option>
            <option v-for="p in PROFILES" :key="p">{{ p }}</option>
          </select>
        </label>
        <label class="field">Response from (ms)<input v-model.number="draft.latency_min_ms" type="number" min="0" class="narrow"></label>
        <label class="field">to (ms)<input v-model.number="draft.latency_max_ms" type="number" min="0" class="narrow"></label>
        <label class="field">Failures (0 to 1)<input v-model.number="draft.failure_rate" type="number" min="0" max="1" step="0.05" class="narrow"></label>
        <label class="field">Error code<input v-model.number="draft.failure_status" type="number" min="400" max="599" class="narrow"></label>
        <label class="field">Limit per second<input v-model.number="draft.rate_limit_per_second" type="number" min="0" class="narrow"></label>
        <label class="check"><input v-model="draft.hang" type="checkbox"> Never answers</label>
        <button>Save</button>
      </form>
      <div class="row small counters">
        <span>{{ fmtCount(receiver.stats.requests) }} received</span>
        <span>{{ fmtCount(receiver.stats.accepted) }} accepted</span>
        <span>{{ fmtCount(receiver.stats.rejected) }} rejected</span>
        <span>{{ fmtCount(receiver.stats.rate_limited) }} over the limit</span>
        <span>{{ fmtCount(receiver.stats.duplicates) }} duplicates</span>
        <span :class="{ 'error-text': receiver.stats.invalid_signatures }">{{ fmtCount(receiver.stats.invalid_signatures) }} invalid signatures</span>
      </div>
      <div v-if="receiver.received?.length" class="received">
        <table>
          <thead><tr><th>Received</th><th>Webhook</th><th>Event</th><th>Answer</th><th>Time</th><th>Signature</th><th>Duplicate</th></tr></thead>
          <tbody>
            <tr v-for="x in receiver.received" :key="x.webhook_id + x.received_at">
              <td class="mono">{{ fmtTime(x.received_at) }}</td>
              <td class="mono">{{ shortId(x.webhook_id) }}</td>
              <td>{{ x.event_type }}</td>
              <td><StatusBadge :status="x.status" /></td>
              <td>{{ fmtMs(x.latency_ms) }}</td>
              <td :class="{ 'error-text': x.signature_valid === false }">{{ signature(x.signature_valid) }}</td>
              <td>{{ x.duplicate ? 'yes' : '' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-else class="small muted note">Nothing received yet.</p>
    </template>
  </div>
</template>

<style scoped>
.receiver { gap: 12px; }
.fields { align-items: flex-end; gap: 10px 14px; }
.fields .check { padding-bottom: 7px; }
.counters { gap: 4px 18px; color: var(--muted); }
.received { max-height: 260px; overflow: auto; }
.received th { position: sticky; top: 0; background: var(--panel-2); }
.note { margin: 0; }
</style>
