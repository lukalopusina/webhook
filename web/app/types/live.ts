// Mirrors the JSON returned by live-control (services/live-control).

export type InstanceState = 'running' | 'starting' | 'unhealthy' | 'stopping' | 'stopped' | 'crashed'
export type InstanceAction = 'start' | 'stop' | 'crash'

export interface LiveInstance {
  id: string
  service: string
  number: number
  state: InstanceState
  switchable: boolean
  rate: number | null
  slots?: Record<string, number>
}

export interface LiveSettings {
  /** File name in deploy/stages; empty when unknown. */
  stage: string
  pipeline_mode: string
  load_balancer: boolean
  worker_concurrency: number
  worker_lease_s: number
  isolation_mode: string
}

export interface LiveLoad {
  orders_per_second: number
  paused: boolean
  shares: Record<string, number>
  burst_left: number
  full_orders: boolean
  event_rate: number
  error_rate: number
  response_p95_ms: number | null
  orders: number
  errors: number
  skipped: number
  last_error?: string
}

export interface LiveLoadPatch {
  orders_per_second?: number
  paused?: boolean
  shares?: Record<string, number>
  burst?: number
  full_orders?: boolean
}

/** One request of the order generator to the API. */
export interface LiveResponse {
  t: number
  merchant_id: string
  ms: number
  ok: boolean
}

export interface LiveServer {
  profile: string
  latency_min_ms: number
  latency_max_ms: number
  failure_rate: number
  rate_limit_per_second: number
  hang: boolean
  invalid_signatures: number
  requests: number
  rejected: number
  duplicates: number
  request_rate: number
  rejected_rate: number
}

export interface LiveMerchant {
  id: string
  name: string
  endpoint_ids: string[]
  enabled: boolean
  receiver: string
  due: number
  waiting: number
  in_progress: number
  delivered_rate: number
  given_up_rate: number
  delivery_time_s: number | null
  server: LiveServer | null
}

export interface LiveQueues {
  outbox: number | null
  nats: number | null
  nats_unacked: number | null
  due: number | null
  waiting: number | null
  in_progress: number | null
  /** Events the inbox remembers, and the repeated copies it recognised. */
  inbox: number | null
  inbox_duplicates: number | null
}

export interface LivePoint {
  t: number
  outbox: number | null
  nats: number | null
  due: number | null
  waiting: number | null
  event_rate: number
  delivery_rate: number
  response_p95_ms: number | null
}

export interface LiveState {
  at: string
  since: string
  settings: LiveSettings
  load: LiveLoad
  instances: LiveInstance[]
  queues: LiveQueues
  merchants: LiveMerchant[]
  totals: { committed: number; recorded: number } | null
  history: LivePoint[]
  problems: Record<string, string>
}
