import type { Endpoint, Merchant } from '~/types/api'
import type { InstanceAction, LiveInstance, LiveLoadPatch, LiveMerchant, LiveSettings, LiveState } from '~/types/live'

/** live-control, proxied by the Nuxt server. */
export const controlApi = $fetch.create({ baseURL: '/api/control' })

export const MAX_LIVE_MERCHANTS = 12

/** One colour per merchant, by its position in the list. */
const MERCHANT_COLORS = [
  '#6aa2ff', '#c58cff', '#3ecfc0', '#ff9f6a', '#e87fb4', '#b7d968',
  '#8fb8c9', '#d9b36c', '#8d8cf0', '#6fcf7c', '#d98c8c', '#a5a5b8',
]
export const merchantColor = (index: number) => MERCHANT_COLORS[index % MERCHANT_COLORS.length]!

export const isUp = (i?: LiveInstance) => !!i && i.state !== 'stopped' && i.state !== 'crashed'

export function fmtRate(v: number | null | undefined): string {
  if (v == null) return '–'
  return v > 0 && v < 9.95 ? v.toFixed(1) : String(Math.round(v))
}

export function fmtCount(v: number | null | undefined): string {
  return v == null ? '–' : v.toLocaleString('en-US')
}

export const setLoad = (body: LiveLoadPatch) => controlApi('/load', { method: 'PUT', body })

export const switchInstance = (id: string, action: InstanceAction) =>
  controlApi(`/instances/${id}/${action}`, { method: 'POST', body: {} })

/** Publishes the newest processed event to NATS once more. */
export const repeatEvent = () => controlApi('/events/repeat', { method: 'POST', body: {} })

export interface ServerPatch {
  profile?: string
  latency_min_ms?: number
  latency_max_ms?: number
  failure_rate?: number
  hang?: boolean
  rate_limit_per_second?: number
}
export const setServer = (m: LiveMerchant, body: ServerPatch) =>
  simulatorApi(`/control/receivers/${m.receiver}`, { method: 'PUT', body })

/** Response time around ms, varying by a fifth either way. */
export const aroundLatency = (ms: number) => ({
  latency_min_ms: Math.round(ms * 0.8),
  latency_max_ms: Math.round(ms * 1.2),
})

export async function setMerchantEnabled(m: LiveMerchant, enabled: boolean) {
  await Promise.all(
    m.endpoint_ids.map((id) =>
      platformApi<Endpoint>(`/v1/merchants/${m.id}/endpoints/${id}`, { method: 'PATCH', body: { enabled } }),
    ),
  )
}

/** Creates a merchant with a simulated server. The prefix makes live-control show it. */
export async function addLiveMerchant(name: string, eventTypes: string[], targetUrl: string) {
  const m = await platformApi<Merchant>('/v1/merchants', { method: 'POST', body: { name } })
  await createSimulatedEndpoint({
    merchantId: m.id,
    receiver: `live-${slugify(name).slice(0, 40)}-${m.id.slice(-6)}`,
    profile: 'healthy',
    eventTypes,
    targetUrl,
  })
}

/** Instances that run in the normal state; the others are spare. */
const NORMAL_INSTANCES = new Set([
  'commerce-api-1', 'commerce-api-2', 'outbox-relay-1', 'outbox-relay-2', 'nats-1',
  'webhook-dispatcher-1', 'webhook-dispatcher-2', 'delivery-worker-1', 'delivery-worker-2',
])

interface Baseline {
  orders: number
  /** Response time of every merchant's server; the healthy preset when unset. */
  latencyMs?: number
}

/** Puts load, merchants, and instances into a known state. */
export async function applyBaseline(s: LiveState, { orders, latencyMs }: Baseline) {
  await Promise.all([
    setLoad({ orders_per_second: orders, paused: false, shares: Object.fromEntries(s.merchants.map((m) => [m.id, 1])) }),
    ...s.merchants.flatMap((m) => [
      setServer(m, { profile: 'healthy', ...(latencyMs ? aroundLatency(latencyMs) : {}) }),
      ...(m.enabled ? [] : [setMerchantEnabled(m, true)]),
    ]),
    ...s.instances
      .filter((i) => i.switchable)
      .flatMap((i) => {
        const up = isUp(i)
        if (NORMAL_INSTANCES.has(i.id) && !up) return [switchInstance(i.id, 'start')]
        if (!NORMAL_INSTANCES.has(i.id) && up) return [switchInstance(i.id, 'stop')]
        return []
      }),
  ])
}

export interface ScenarioStep {
  /** Seconds after the previous step. */
  after: number
  text: string
  run: (s: LiveState) => Promise<unknown>
}

export interface Scenario {
  id: string
  title: string
  steps: ScenarioStep[]
}

const merchantNamed = (s: LiveState, name: string) => s.merchants.find((m) => m.name === name) ?? s.merchants[0]!

/** Ready-made situations. Each step sets the controls and says what to watch. */
export function scenarios(settings: LiveSettings): Scenario[] {
  const stage = stageInfo(settings)
  const isolation = settings.isolation_mode
  const sender = `${stage.sender}-1`
  const senderName = { 'commerce-api': 'API 1', 'webhook-dispatcher': 'Dispatcher 1', 'delivery-worker': 'Worker 1' }[stage.sender]

  const slow = {
    'commerce-api':
      'Each order of Legacy Furniture now waits 3 seconds for its server. Watch the API response time (p95) at the top.',
    'webhook-dispatcher':
      'Its webhooks keep the dispatchers busy. Watch events collect in NATS, so that the webhooks of all other merchants arrive late too.',
    'delivery-worker': isolation === 'none'
      ? 'Watch its colour fill the worker slots and the delivery time of the other merchants grow. To compare, restart with make live ISOLATION_MODE=fair.'
      : `The isolation mode is "${isolation}": compare its queue and delivery time with those of the other merchants.`,
  }[stage.sender]

  const crashed = {
    'commerce-api':
      'API 1 was killed in the middle of its requests. The webhooks it was sending are cut off and nobody sends them again: "being sent" does not go back to 0, even when you pause the orders.',
    'webhook-dispatcher': stage.number === 4
      ? 'Dispatcher 1 was killed, and events collect in NATS. After 30 seconds NATS hands its unconfirmed events to dispatcher 2; the inbox recognises them and only the unfinished webhooks are sent again.'
      : 'Dispatcher 1 was killed, and events collect in NATS. After 30 seconds NATS hands its unconfirmed events to dispatcher 2, which sends all their webhooks again. A server that had already answered gets a duplicate.',
    'delivery-worker':
      `Worker 1 was killed in the middle of its work. Its jobs stay reserved until the lease expires (${settings.worker_lease_s} seconds), then another worker takes them over. Nothing is lost, but some webhooks can arrive twice.`,
  }[stage.sender]

  const list: Scenario[] = [
    {
      id: 'slow',
      title: 'Slow merchant',
      steps: [
        {
          after: 0,
          text: `The server of Legacy Furniture now needs 3 seconds per webhook. ${slow}`,
          run: async (s) => {
            await applyBaseline(s, { orders: 20 })
            await setServer(merchantNamed(s, 'Legacy Furniture'), aroundLatency(3000))
          },
        },
      ],
    },
    {
      id: 'outage',
      title: 'Server outage',
      steps: [
        {
          after: 0,
          text: stage.jobs
            ? 'The server of Offline Books answers every webhook with an error. Watch its jobs collect under "waiting for retry" while the other merchants are not affected.'
            : 'The server of Offline Books answers every webhook with an error. This stage tries each webhook once, so these are lost for the merchant.',
          run: async (s) => {
            await applyBaseline(s, { orders: 10 })
            await setServer(merchantNamed(s, 'Offline Books'), { profile: 'down' })
          },
        },
        {
          after: 30,
          text: stage.jobs
            ? 'The server works again. Watch the waiting jobs being delivered as their retry times come, without anyone sending them again.'
            : 'The server works again and receives new webhooks. Those of the last 30 seconds stay failed: open the deliveries and choose the status "failed".',
          run: (s) => setServer(merchantNamed(s, 'Offline Books'), { profile: 'healthy' }),
        },
      ],
    },
    {
      id: 'crash',
      title: { 'commerce-api': 'API crash', 'webhook-dispatcher': 'Dispatcher crash', 'delivery-worker': 'Worker crash' }[stage.sender],
      steps: [
        {
          after: 0,
          text: `Every server needs about half a second, so there is always work in progress. ${senderName} crashes in a few seconds.`,
          run: (s) => applyBaseline(s, { orders: 10, latencyMs: 500 }),
        },
        { after: 8, text: crashed, run: () => switchInstance(sender, 'crash') },
        { after: 40, text: `${senderName} starts again and takes work at once.`, run: () => switchInstance(sender, 'start') },
      ],
    },
  ]
  if (stage.broker) {
    list.push({
      id: 'nats',
      title: 'NATS outage',
      steps: [
        {
          after: 0,
          text: stage.outbox
            ? 'NATS is stopped. Orders still succeed: watch the events collect in the outbox, where they are safe.'
            : 'NATS is stopped. Orders are saved, but their events cannot be published and are lost: watch "Not recorded" grow.',
          run: async (s) => {
            await applyBaseline(s, { orders: 10 })
            await switchInstance('nats-1', 'stop')
          },
        },
        {
          after: 30,
          text: stage.outbox
            ? 'NATS runs again. Watch the relays empty the outbox and the committed and recorded events become equal.'
            : 'NATS runs again and new events arrive. "Not recorded" does not go back to 0: those events are lost for good.',
          run: () => switchInstance('nats-1', 'start'),
        },
      ],
    })
  }
  if (stage.inbox) {
    list.push({
      id: 'repeat',
      title: 'Repeated event',
      steps: [
        { after: 0, text: 'A few orders arrive. After that they stop, so that every number stands still.', run: (s) => applyBaseline(s, { orders: 5 }) },
        { after: 8, text: 'The orders are paused; the moving dots stop within 15 seconds. Remember the number of duplicates the inbox has caught.', run: () => setLoad({ paused: true }) },
        {
          after: 18,
          text: 'The newest processed event was published to NATS once more, as after a crash. The inbox knows its ID: the number of caught duplicates grows by one, but no new webhook is sent. Open the inbox to see the event.',
          run: repeatEvent,
        },
      ],
    })
  }
  list.push({
    id: 'peak',
    title: 'Order peak',
    steps: [
      {
        after: 0,
        text: `1,000 orders arrive at once, which is 2,000 events. ${{
          'commerce-api': 'Watch the API response time (p95): every request also sends its webhooks.',
          'webhook-dispatcher': 'The API answers quickly. Watch the events collect in NATS until the dispatchers catch up.',
          'delivery-worker': 'Watch them collect as jobs waiting for a worker, then start more workers if there are any and see the queue shrink faster.',
        }[stage.sender]}`,
        run: async (s) => {
          await applyBaseline(s, { orders: 5, latencyMs: 300 })
          await setLoad({ burst: 1000 })
        },
      },
    ],
  })
  return list
}
