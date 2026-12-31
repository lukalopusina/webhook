<script setup lang="ts">
// Creates one order, takes it through its steps, and follows its webhooks.
import type { List, Order, OrderResponse } from '~/types/api'

const props = defineProps<{ merchant?: string; order?: string; jobs: boolean }>()
const emit = defineEmits<{ close: [] }>()

const { data: config } = usePlatformConfig()
const { merchants, load } = useMerchants()
const merchantId = ref(props.merchant ?? '')
const amount = ref(149.99)
const currency = ref('EUR')

const order = ref<Order | null>(null)
const last = ref<{ result: OrderResponse; roundTripMs: number; label: string } | null>(null)
const pending = ref('')
const problem = ref('')

interface Step {
  eventId: string
  type: string
  at: string
  sequence: number
  /** Unknown for steps taken before the window was opened. */
  ms?: number
  deliveries: SampleRow[]
}
const steps = ref<Step[]>([])

async function send(label: string, path: string, body?: object) {
  problem.value = ''
  pending.value = label
  const start = performance.now()
  try {
    const result = await platformApi<OrderResponse>(path, { method: 'POST', body })
    const ms = performance.now() - start
    if (result.order.id !== order.value?.id) steps.value = []
    order.value = result.order
    last.value = { result, roundTripMs: ms, label }
    const e = result.event
    steps.value.push({ eventId: e.id, type: e.type, at: e.occurred_at, sequence: e.sequence, ms, deliveries: [] })
    await refresh()
  } catch (e) {
    problem.value = errorMessage(e)
  } finally {
    pending.value = ''
  }
}
const create = () =>
  send('create order', `/v1/merchants/${merchantId.value}/orders`, {
    amount_cents: Math.round(amount.value * 100),
    currency: currency.value,
  })
const act = (action: string) => send(action, `/v1/merchants/${order.value!.merchant_id}/orders/${order.value!.id}/${action}`)

async function refresh() {
  await Promise.all(
    steps.value.map(async (s) => {
      try {
        s.deliveries = await getSamples('jobs', 50, { event: s.eventId })
      } catch {
        // The next refresh tries again.
      }
    }),
  )
}
usePolling(refresh, 1000)

/** An order from the table: its state and the events recorded so far. */
async function open(merchant: string, id: string) {
  try {
    const [orders, events] = await Promise.all([
      platformApi<List<Order>>(`/v1/merchants/${merchant}/orders`, { query: { limit: 500 } }),
      platformApi<List<SampleRow>>(`/v1/merchants/${merchant}/events`, { query: { limit: 500 } }),
    ])
    order.value = orders.data.find((o) => o.id === id) ?? null
    if (!order.value) {
      problem.value = 'The merchant has more than 500 newer orders, so this one cannot be opened.'
      return
    }
    steps.value = events.data
      .filter((e) => e.payload.data?.order_id === id)
      .map((e) => ({ eventId: e.id, type: e.type, at: e.occurred_at, sequence: e.payload.sequence, deliveries: [] }))
      .sort((a, b) => a.sequence - b.sequence)
    await refresh()
  } catch (e) {
    problem.value = errorMessage(e)
  }
}

const merchantName = computed(() => merchants.value.find((m) => m.id === order.value?.merchant_id)?.name ?? '')
const actions = computed(() => (order.value ? config.value?.order_actions[order.value.status] ?? [] : []))
onMounted(async () => {
  if (props.merchant && props.order) open(props.merchant, props.order)
  try {
    await load()
    merchantId.value ||= merchants.value[0]?.id ?? ''
  } catch (e) {
    problem.value = errorMessage(e)
  }
})
</script>

<template>
  <LiveDialog title="One order" @close="emit('close')">
    <div class="body">
      <form class="row" @submit.prevent="create">
        <select v-model="merchantId" aria-label="Merchant">
          <option v-for="m in merchants" :key="m.id" :value="m.id">{{ m.name }}</option>
        </select>
        <input v-model.number="amount" type="number" step="0.01" min="0" class="narrow" aria-label="Amount">
        <select v-model="currency" aria-label="Currency"><option>EUR</option><option>USD</option><option>RSD</option></select>
        <button class="primary" :disabled="!!pending || !merchantId">Create order</button>
        <span v-if="pending" class="small muted">Waiting for the API: {{ pending }}…</span>
      </form>
      <p v-if="problem" class="error-text note">{{ problem }}</p>

      <div v-if="order" class="columns">
        <section>
          <div class="row">
            <strong>{{ merchantName }}</strong>
            <span>{{ fmtMoney(order.amount_cents, order.currency) }}</span>
            <StatusBadge :status="order.status" />
            <span class="mono muted">{{ order.id }}</span>
          </div>
          <div class="row">
            <span class="small muted">{{ actions.length ? 'Next step' : 'No further steps.' }}</span>
            <button v-for="a in actions" :key="a" class="small" :disabled="!!pending" @click="act(a)">{{ a }}</button>
          </div>

          <div v-for="s in steps" :key="s.eventId" class="step">
            <div class="row">
              <strong>{{ s.sequence }}. {{ s.type }}</strong>
              <span class="small muted">{{ fmtTime(s.at) }}<template v-if="s.ms != null">, the API answered in {{ fmtMs(s.ms) }}</template></span>
            </div>
            <LiveDelivery v-for="d in s.deliveries" :id="d.id" :key="`${d.id}/${d.status}/${d.attempt_count}`" :merchant="d.merchant_id" :jobs="jobs" @changed="refresh" />
            <p v-if="!s.deliveries.length" class="small muted note">No webhook yet: the event is on its way, or no endpoint takes this event type.</p>
          </div>
          <p v-if="!steps.length && !problem" class="small muted note">No events of this order are recorded yet.</p>
        </section>
        <section v-if="last">
          <h3>Last request: {{ last.label }}</h3>
          <WebhookResult :result="last.result" :round-trip-ms="last.roundTripMs" />
        </section>
      </div>
      <p v-else-if="!problem && !order" class="muted note">Create an order to follow it from the API to the server of its merchant.</p>
    </div>
  </LiveDialog>
</template>

<style scoped>
.body { flex: 1; min-height: 0; overflow: auto; padding: 16px; display: flex; flex-direction: column; gap: 14px; }
.columns { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(480px, 100%), 1fr)); gap: 16px 28px; align-items: start; }
section { display: flex; flex-direction: column; gap: 12px; min-width: 0; }
.step { display: flex; flex-direction: column; gap: 8px; padding: 10px 12px; background: var(--panel-2); border: 1px solid var(--border); border-radius: 6px; overflow-x: auto; }
.note, h3 { margin: 0; }
</style>
