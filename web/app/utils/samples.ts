// Newest records of each place in the data flow, for the menus and the table.

export type SampleKind = 'orders' | 'outbox' | 'inbox' | 'nats' | 'jobs' | 'webhooks'

/** One tab of the data view. */
export interface SampleTab {
  label: string
  kind: SampleKind
  /** Only the records of this merchant. */
  merchant?: string
}

export interface SampleFilter {
  merchant?: string
  status?: string
  /** Event ID, of deliveries. */
  event?: string
}

// Rows are shown as they come, so their fields are not listed here.
// eslint-disable-next-line @typescript-eslint/no-explicit-any
export type SampleRow = Record<string, any>

interface Cell {
  text: string
  tone?: 'ok' | 'warn' | 'err'
}
interface SampleView {
  source: string
  /** Shown when there are no rows. */
  empty: string
  note?: string
  /** What the table can be limited to. */
  byMerchant: boolean
  statuses: string[]
  /** The short form in the menus. */
  columns: string[]
  key: (r: SampleRow) => string
  cells: (r: SampleRow, merchant: (id: string) => string) => Cell[]
  /** All fields, for the table, and the record as one flat object. */
  fields: string[]
  all: (r: SampleRow) => SampleRow
}

/** Rows in the large table. */
export const TABLE_ROWS = 200

const time = (iso: string): Cell => ({ text: fmtTime(iso) })

export const SAMPLES: Record<SampleKind, SampleView> = {
  orders: {
    source: 'Table commerce.orders',
    byMerchant: true,
    statuses: ['created', 'paid', 'payment_failed', 'cancelled', 'refunded', 'shipped', 'delivered'],
    empty: 'No orders yet.',
    note: 'The request is not stored; it is put together from the saved order.',
    columns: ['Created', 'Merchant', 'Amount', 'Status'],
    key: (r) => r.order.id,
    fields: ['id', 'merchant_id', 'status', 'amount_cents', 'currency', 'version', 'created_at', 'updated_at', 'request', 'body'],
    all: ({ order, request, body }) => ({ ...order, request, body }),
    cells: ({ order: o }, merchant) => [
      time(o.created_at),
      { text: merchant(o.merchant_id) },
      { text: fmtMoney(o.amount_cents, o.currency) },
      { text: o.status },
    ],
  },
  outbox: {
    source: 'Table commerce.outbox',
    byMerchant: true,
    statuses: ['waiting', 'published'],
    empty: 'No rows now: published rows are deleted after one hour. New orders add rows.',
    columns: ['seq', 'Event', 'Merchant', 'Created', 'Published'],
    key: (r) => String(r.seq),
    fields: ['seq', 'event_id', 'subject', 'created_at', 'published_at', 'payload', 'headers'],
    all: (r) => r,
    cells: (r, merchant) => [
      { text: String(r.seq) },
      { text: r.payload.type },
      { text: merchant(r.payload.merchant_id) },
      time(r.created_at),
      r.published_at ? { ...time(r.published_at), tone: 'ok' } : { text: 'waiting', tone: 'warn' },
    ],
  },
  inbox: {
    source: 'Table webhooks.inbox',
    byMerchant: true,
    statuses: ['repeated'],
    empty: 'No rows: rows are deleted after 24 hours. New events add rows.',
    note: 'The type and the merchant come from the recorded event; the inbox keeps only its ID.',
    columns: ['Received', 'Event', 'Merchant', 'Repeated'],
    key: (r) => `${r.consumer}/${r.message_id}`,
    fields: ['message_id', 'received_at', 'duplicates', 'last_duplicate_at', 'consumer', 'event_type', 'merchant_id'],
    all: (r) => r,
    cells: (r, merchant) => [
      time(r.received_at),
      { text: r.event_type },
      { text: merchant(r.merchant_id) },
      r.duplicates ? { text: `${r.duplicates}×`, tone: 'warn' } : { text: 'no' },
    ],
  },
  nats: {
    source: 'NATS stream EVENTS',
    byMerchant: false,
    statuses: [],
    empty: 'No messages in the stream.',
    columns: ['seq', 'Event', 'Merchant', 'Stored', 'Dispatcher'],
    key: (r) => String(r.stream_seq),
    fields: ['stream_seq', 'subject', 'stored_at', 'delivered', 'data', 'headers'],
    all: (r) => r,
    cells: (r, merchant) => [
      { text: String(r.stream_seq) },
      { text: r.data.type },
      { text: merchant(r.data.merchant_id) },
      time(r.stored_at),
      r.delivered ? { text: 'received', tone: 'ok' } : { text: 'waiting', tone: 'warn' },
    ],
  },
  jobs: {
    source: 'Table webhooks.deliveries',
    byMerchant: true,
    statuses: ['pending', 'retrying', 'succeeded', 'failed'],
    empty: 'No deliveries.',
    note: 'As jobs of the workers, open ones come first.',
    columns: ['Created', 'Merchant', 'Status', 'Tries', 'Last answer'],
    key: (r) => r.id,
    fields: [
      'id', 'event_type', 'status', 'attempt_count', 'last_status_code', 'last_error', 'created_at', 'next_attempt_at', 'completed_at',
      'lease_owner', 'merchant_id', 'event_id', 'endpoint_url', 'endpoint_id',
    ],
    all: (r) => r,
    cells: (r, merchant) => [
      time(r.created_at),
      { text: merchant(r.merchant_id) },
      r.lease_owner && !r.completed_at
        ? { text: 'with a worker' }
        : { text: r.status, tone: ({ succeeded: 'ok', retrying: 'warn', failed: 'err' } as const)[r.status as string] },
      { text: String(r.attempt_count) },
      { text: String(r.last_status_code ?? r.last_error ?? '–') },
    ],
  },
  webhooks: {
    source: 'Table webhooks.delivery_attempts',
    byMerchant: true,
    statuses: [],
    empty: 'No webhooks sent yet.',
    note: 'The request is put together from the stored event; its signature header is not stored.',
    columns: ['Sent', 'Merchant', 'Try', 'Answer', 'Time'],
    key: (r) => `${r.headers['webhook-id']}/${r.attempt.attempt_number}`,
    fields: [
      'delivery_id', 'attempt_number', 'started_at', 'duration_ms', 'status_code', 'error', 'response_body', 'merchant_id',
      'request', 'body', 'headers',
    ],
    all: ({ attempt, headers, ...rest }) => ({ ...rest, ...attempt, delivery_id: headers['webhook-id'], headers }),
    cells: (r, merchant) => {
      const { status_code: code, error } = r.attempt
      return [
        time(r.attempt.started_at),
        { text: merchant(r.merchant_id) },
        { text: String(r.attempt.attempt_number) },
        { text: String(code || error), tone: code >= 200 && code < 300 ? 'ok' : 'err' },
        { text: fmtMs(r.attempt.duration_ms) },
      ]
    },
  },
}

export const getSamples = (kind: SampleKind, limit: number, { merchant, status, event }: SampleFilter = {}) =>
  controlApi<SampleRow[]>(`/samples/${kind}`, {
    query: { limit, merchant: merchant || undefined, status: status || undefined, event },
    timeout: 5000,
  })
