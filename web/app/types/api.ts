// Mirrors the JSON returned by the commerce API and the merchant simulator.

export interface List<T> {
  data: T[]
}

export interface PlatformConfig {
  pipeline_mode: string
  event_types: string[]
  order_actions: Record<string, string[]>
}

export interface Merchant {
  id: string
  name: string
  created_at: string
}

export interface Endpoint {
  id: string
  merchant_id: string
  url: string
  description: string
  secret: string
  enabled: boolean
  event_types: string[]
  created_at: string
}

export interface Order {
  id: string
  merchant_id: string
  status: string
  amount_cents: number
  currency: string
  version: number
  created_at: string
  updated_at: string
}

export interface PlatformEvent {
  id: string
  type: string
  merchant_id: string
  occurred_at: string
  sequence: number
  data: Record<string, unknown>
}

export interface DeliveryOutcome {
  delivery_id: string
  endpoint_id: string
  status: string
  status_code?: number
  error?: string
  duration_ms: number
}

export interface PipelineResult {
  mode: string
  event_id: string
  status: 'delivered' | 'queued' | 'stored' | 'failed'
  duration_ms: number
  stream_sequence?: number
  deliveries: DeliveryOutcome[]
  error?: string
}

export interface OrderResponse {
  order: Order
  event: PlatformEvent
  webhooks: PipelineResult
}

export interface Attempt {
  attempt_number: number
  started_at: string
  duration_ms: number
  status_code?: number
  error?: string
  response_body?: string
}

export interface Delivery {
  id: string
  event_id: string
  event_type: string
  endpoint_id: string
  endpoint_url: string
  merchant_id: string
  status: 'pending' | 'retrying' | 'succeeded' | 'failed'
  attempt_count: number
  last_status_code: number | null
  last_error: string | null
  created_at: string
  completed_at: string | null
  next_attempt_at?: string
  attempts?: Attempt[]
}

export interface ReceiverConfig {
  profile: string
  latency_min_ms: number
  latency_max_ms: number
  failure_rate: number
  failure_status: number
  rate_limit_per_second: number
  hang: boolean
  secret?: string
}

export interface ReceiverStats {
  requests: number
  accepted: number
  rejected: number
  rate_limited: number
  duplicates: number
  invalid_signatures: number
  effects: number
}

export interface Received {
  webhook_id: string
  event_id: string
  event_type: string
  received_at: string
  status: number
  latency_ms: number
  duplicate: boolean
  signature_valid: boolean | null
}

export interface ChartPoint {
  x: number
  y: number
  series: string
  error?: boolean
}

export interface Receiver {
  name: string
  config: ReceiverConfig
  stats: ReceiverStats
  received?: Received[]
}
