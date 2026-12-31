import type { LiveSettings } from '~/types/live'

/** What the running stage consists of, and how to describe it. */
export interface StageInfo {
  number: number
  title: string
  text: string
  broker: boolean
  outbox: boolean
  /** The dispatcher remembers the events it has processed. */
  inbox: boolean
  jobs: boolean
  /** The service that sends the webhooks. */
  sender: 'commerce-api' | 'webhook-dispatcher' | 'delivery-worker'
}

const STAGES: Omit<StageInfo, 'number'>[] = [
  {
    title: 'Synchronous delivery',
    text: 'The API sends the webhooks inside the order request, so an order takes as long as the slowest server of its merchant. A failed webhook is not sent again.',
    broker: false, outbox: false, inbox: false, jobs: false, sender: 'commerce-api',
  },
  {
    title: 'Asynchronous delivery',
    text: 'The API saves the order, then publishes its event to NATS, and the dispatcher sends the webhooks. These are two separate writes: a crash or a NATS outage between them loses the event.',
    broker: true, outbox: false, inbox: false, jobs: false, sender: 'webhook-dispatcher',
  },
  {
    title: 'Transactional outbox',
    text: 'The API saves the order and its event in one transaction and the relay publishes the event. A NATS outage only delays events, but an event can be published, and its webhook sent, twice.',
    broker: true, outbox: true, inbox: false, jobs: false, sender: 'webhook-dispatcher',
  },
  {
    title: 'Outbox and inbox',
    text: 'As stage 3, and the dispatcher remembers every event in an inbox, so a repeated event is not processed twice. A crash during the HTTP call can still repeat that one webhook.',
    broker: true, outbox: true, inbox: true, jobs: false, sender: 'webhook-dispatcher',
  },
  {
    title: 'Durable delivery jobs',
    text: 'The dispatcher only records jobs. Workers take them under a lease and repeat failed webhooks with growing delays. The jobs of a crashed worker are taken over when their lease expires.',
    broker: true, outbox: true, inbox: true, jobs: true, sender: 'delivery-worker',
  },
  {
    title: 'Scaling and isolation',
    text: 'As stage 5, with several workers and a choice of isolation between merchants (ISOLATION_MODE=none, concurrency or fair).',
    broker: true, outbox: true, inbox: true, jobs: true, sender: 'delivery-worker',
  },
]
const MODES = ['sync', 'async-direct', 'outbox', 'outbox-inbox', 'durable-jobs']

export function stageInfo(s: LiveSettings): StageInfo {
  // Stages 5 and 6 share a mode; the name of the stage file tells them apart.
  const named = Number(/^stage(\d)/.exec(s.stage)?.[1] ?? 0)
  const number = named || MODES.indexOf(s.pipeline_mode) + 1 || 6
  return { number, ...STAGES[number - 1]! }
}
