<script setup lang="ts">
import type { FetchError } from 'ofetch'
import type { InstanceAction, LiveState } from '~/types/live'

definePageMeta({ alias: ['/live'] }) // the address it had before

const state = ref<LiveState | null>(null)
const unavailable = ref(false) // no live-control in this setup
const connection = ref('')
const message = ref('')

let loading = false
async function refresh() {
  if (loading) return
  loading = true
  try {
    state.value = await controlApi<LiveState>('/state', { timeout: 5000 })
    unavailable.value = false
    connection.value = ''
  } catch (e) {
    unavailable.value = !state.value && (e as FetchError).statusCode === 503
    connection.value = errorMessage(e)
  } finally {
    loading = false
  }
}
await refresh()
usePolling(refresh, 1000)

async function run(fn: () => Promise<unknown>) {
  message.value = ''
  try {
    await fn()
  } catch (e) {
    message.value = errorMessage(e)
  }
  await refresh()
}

const busy = reactive(new Set<string>())
async function act(id: string, action: InstanceAction) {
  busy.add(id)
  await run(() => switchInstance(id, action))
  busy.delete(id)
}

// Scenarios: the steps after the first run on a timer until another scenario
// or the normal state replaces them.
const stage = computed(() => (state.value ? stageInfo(state.value.settings) : null))
const list = computed(() => (state.value ? scenarios(state.value.settings) : []))
const active = ref<{ id: string; title: string; text: string; nextAt: number | null } | null>(null)
let timer: ReturnType<typeof setTimeout> | undefined
function play(sc: Scenario, index = 0) {
  clearTimeout(timer)
  const step = sc.steps[index]
  if (!step || !state.value) return
  const next = sc.steps[index + 1]
  active.value = { id: sc.id, title: sc.title, text: step.text, nextAt: next ? Date.now() + next.after * 1000 : null }
  if (next) timer = setTimeout(() => play(sc, index + 1), next.after * 1000)
  return run(() => step.run(state.value!))
}
function normal() {
  clearTimeout(timer)
  active.value = null
  return run(() => applyBaseline(state.value!, { orders: 5 }))
}
onBeforeUnmount(() => clearTimeout(timer))

const now = ref(Date.now())
usePolling(() => (now.value = Date.now()), 500)
const countdown = computed(() =>
  active.value?.nextAt ? Math.max(0, Math.ceil((active.value.nextAt - now.value) / 1000)) : null,
)

const dialog = useLiveDialog()
onBeforeUnmount(() => (dialog.value = null))
// Without the outbox, an event that was committed can be lost.
const gap = computed(() => (state.value?.totals ? state.value.totals.committed - state.value.totals.recorded : null))

const deliveries = computed(() => state.value?.merchants.reduce((n, m) => n + m.delivered_rate, 0) ?? 0)
const duplicates = computed(() => state.value?.merchants.reduce((n, m) => n + (m.server?.duplicates ?? 0), 0) ?? 0)
const SOURCES: Record<string, string> = {
  docker: 'Docker',
  nats: 'NATS',
  metrics: 'the metrics database',
  simulator: 'the merchant simulator',
  database: 'PostgreSQL',
}
const problems = computed(() => {
  const s = state.value
  if (!s) return []
  // A stopped NATS is visible in the diagram and needs no warning.
  const natsUp = s.instances.some((i) => i.service === 'nats' && i.state === 'running')
  return Object.keys(s.problems).filter((k) => k !== 'nats' || natsUp).map((k) => SOURCES[k] ?? k)
})
</script>

<template>
  <div class="live">
    <header class="status">
      <LiveScenarioMenu v-if="state && stage" :stage="stage" :scenarios="list" :active="active?.id" @choose="(sc) => (sc ? play(sc) : normal())" />
      <h1 v-else>Live system</h1>
      <template v-if="state">
        <dl>
          <div><dt>Events/s</dt><dd>{{ fmtRate(state.load.event_rate) }}<SparkLine :values="state.history.map((h) => h.event_rate)" :width="60" :height="20" /></dd></div>
          <div>
            <dt>API response time (p95)</dt>
            <dd><button class="value" title="Show the response times" @click="dialog = { kind: 'responses' }">{{ fmtMs(state.load.response_p95_ms) }}<SparkLine :values="state.history.map((h) => h.response_p95_ms)" :width="60" :height="20" /></button></dd>
          </div>
          <div><dt>Deliveries/s</dt><dd>{{ fmtRate(deliveries) }}<SparkLine :values="state.history.map((h) => h.delivery_rate)" :width="60" :height="20" /></dd></div>
          <div title="Saved together with their order"><dt>Committed events</dt><dd>{{ fmtCount(state.totals?.committed) }}</dd></div>
          <div title="Arrived on the webhook side"><dt>Recorded events</dt><dd>{{ fmtCount(state.totals?.recorded) }}</dd></div>
          <div v-if="stage?.outbox" title="Committed, not yet recorded. Must be 0 when the queues are empty.">
            <dt>On the way</dt><dd>{{ fmtCount(gap) }}</dd>
          </div>
          <div v-else title="Committed, but not recorded on the webhook side: on the way, or lost if it stays above 0 when nothing is running.">
            <dt>Not recorded</dt><dd>{{ fmtCount(gap) }}</dd>
          </div>
          <div title="Webhooks a merchant received more than once"><dt>Duplicates</dt><dd>{{ fmtCount(duplicates) }}</dd></div>
          <div :title="state.load.last_error"><dt>Failed orders</dt><dd :class="{ 'error-text': state.load.errors }">{{ fmtCount(state.load.errors) }}</dd></div>
          <div v-if="state.load.skipped" title="The API did not keep up"><dt>Orders not sent</dt><dd>{{ fmtCount(state.load.skipped) }}</dd></div>
        </dl>
        <span class="spacer" />
        <button @click="dialog = { kind: 'merchants' }">All merchants</button>
      </template>
    </header>

    <div v-if="unavailable" class="strip">
      This page needs live-control, which runs only on one computer: start a stage with <code>make live</code> or <code>make up</code> in the project folder.
    </div>
    <div v-else-if="connection" class="strip error-text">No connection to live-control: {{ connection }}</div>
    <div v-if="active" class="strip" role="status">
      <strong>{{ active.title }}.</strong> {{ active.text }}
      <span v-if="countdown != null" class="muted"> Next step in {{ countdown }} s.</span>
    </div>
    <div v-if="message" class="strip error-text">{{ message }}</div>
    <div v-if="problems.length" class="strip warn-text">No answer from {{ problems.join(', ') }}; the values from there are missing.</div>

    <template v-if="state">
      <!-- Room for the menu of a merchant, so that it does not cover the services. -->
      <LivePan class="diagram" :room="516">
        <LiveDiagram :state="state" :busy="busy" @act="act" @run="run" />
      </LivePan>
      <footer class="small muted">
        Drag the background to move, pinch or scroll with Ctrl or ⌘ to zoom, point at an item or a line for its settings and newest data, click it for the whole table. More dots mean a higher rate, red dots are failed tries.
        Rates of the instances lag about 10 seconds. Totals count from {{ new Date(state.since).toLocaleTimeString('en-GB') }}.
      </footer>

      <LiveTable v-if="dialog?.kind === 'table'" :title="dialog.title" :tabs="dialog.tabs" :start="dialog.start" :jobs="!!stage?.jobs" @close="dialog = null" />
      <LiveMerchants v-else-if="dialog?.kind === 'merchants'" :merchant="dialog.merchant" :shown="state.merchants" @close="dialog = null" />
      <LiveOrder v-else-if="dialog?.kind === 'order'" :merchant="dialog.merchant" :order="dialog.order" :jobs="!!stage?.jobs" @close="dialog = null" />
      <LiveResponses v-else-if="dialog?.kind === 'responses'" :merchants="state.merchants" @close="dialog = null" />
    </template>
  </div>
</template>

<style scoped>
/* The page fills the window: the status stays on top, the diagram scrolls. */
.live { display: flex; flex-direction: column; height: 100vh; }
.status {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 28px;
  padding: 10px 20px;
  background: var(--panel);
  border-bottom: 1px solid var(--border);
}
.status h1 { margin: 0; font-size: 16px; }
.status dl { display: flex; flex-wrap: wrap; gap: 6px 26px; margin: 0; }
.status dt { font-size: 12px; color: var(--muted); }
.status dd { display: flex; align-items: center; gap: 8px; margin: 0; font-size: 17px; font-weight: 600; font-variant-numeric: tabular-nums; }
.value { display: flex; align-items: center; gap: 8px; padding: 0 6px; margin: 0 -7px; font-weight: 600; background: none; }
.strip { padding: 8px 20px; border-bottom: 1px solid var(--border); background: var(--panel-2); }
.warn-text { color: var(--warn); }
.diagram { flex: 1; min-height: 260px; }
footer { padding: 8px 20px; border-top: 1px solid var(--border); }
</style>
