<script setup lang="ts">
import type { LiveDialogState } from '~/composables/useLiveDialog'
import type { InstanceAction, LiveInstance, LiveMerchant, LiveState } from '~/types/live'

const props = defineProps<{ state: LiveState; busy: Set<string> }>()
const emit = defineEmits<{ act: [id: string, action: InstanceAction]; run: [fn: () => Promise<unknown>] }>()

// Layout: one column per step of the data flow of the running stage, left to
// right, each centred on the same line. Positions are in pixels; the page
// scrolls sideways.
type Point = [number, number]
interface Box {
  x: number
  y: number
  w: number
  h: number
}
/** The space before each column and its width. */
const COLUMNS = {
  orders: [24, 104],
  gateway: [48, 104],
  'commerce-api': [76, 160],
  outbox: [88, 176],
  'outbox-relay': [88, 160],
  nats: [88, 160],
  'webhook-dispatcher': [88, 180],
  jobs: [88, 196],
  'delivery-worker': [88, 184],
  stored: [88, 176],
  merchants: [140, 290],
} as const
type ColumnId = keyof typeof COLUMNS
const stage = computed(() => stageInfo(props.state.settings))
const has = computed<Record<ColumnId, boolean>>(() => {
  const { broker, outbox, jobs } = stage.value
  return {
    orders: true, gateway: props.state.settings.load_balancer, 'commerce-api': true, outbox, 'outbox-relay': outbox,
    nats: broker, 'webhook-dispatcher': broker, jobs, 'delivery-worker': jobs, stored: !jobs, merchants: true,
  }
})
const columns = computed(() => {
  let x = 0
  const out = {} as Record<ColumnId, { x: number; w: number }>
  for (const id of Object.keys(COLUMNS) as ColumnId[]) {
    const [gap, w] = COLUMNS[id]
    if (has.value[id]) x += gap
    out[id] = { x, w }
    if (has.value[id]) x += w
  }
  return out
})
const width = computed(() => columns.value.merchants.x + columns.value.merchants.w + COLUMNS.orders[0])
const hubX = computed(() => columns.value.merchants.x - 86) // where the lines of all senders meet
const GAP = 14
const SERVICES = {
  'commerce-api': { title: 'Commerce API', short: 'API', unit: 'req/s', h: 48 },
  'outbox-relay': { title: 'Outbox relay', short: 'Relay', unit: 'ev/s', h: 48 },
  'webhook-dispatcher': { title: 'Dispatcher', short: 'Dispatcher', unit: 'ev/s', h: 48 },
  'delivery-worker': { title: 'Delivery workers', short: 'Worker', unit: 'sent/s', h: 82 },
} as const
type Service = keyof typeof SERVICES
const MERCHANT_H = 58
const TITLE_H = 26
const PAD = 20
const STORE_H = 74
const STORE_Y = 106 // below the middle, clear of the lines to the next step

// One more place below the merchants to add a new one.
const canAdd = computed(() => props.state.merchants.length < MAX_LIVE_MERCHANTS)
const merchantPlaces = computed(() => props.state.merchants.length + (canAdd.value ? 1 : 0))

const stack = (n: number, h: number) => n * h + Math.max(0, n - 1) * GAP
const count = (s: Service) => props.state.instances.filter((i) => i.service === s).length
const height = computed(
  () =>
    2 * PAD + TITLE_H +
    Math.max(
      stack(merchantPlaces.value, MERCHANT_H),
      ...(Object.keys(SERVICES) as Service[]).map((s) => stack(count(s), SERVICES[s].h)),
      stores.value.length ? 2 * (STORE_Y + STORE_H) : 180,
    ),
)
const middle = computed(() => (height.value + TITLE_H) / 2)
const single = (c: { x: number; w: number }, h: number): Box => ({ x: c.x, y: middle.value - h / 2, w: c.w, h })
const inColumn = (c: { x: number; w: number }, i: number, n: number, h: number): Box => ({
  x: c.x,
  y: middle.value - stack(n, h) / 2 + i * (h + GAP),
  w: c.w,
  h,
})

const orders = computed(() => single(columns.value.orders, 96))
const gateway = computed(() => single(columns.value.gateway, 96))
const outbox = computed(() => single(columns.value.outbox, 112))
const natsBox = computed(() => single(columns.value.nats, 112))
const jobs = computed(() => single(columns.value.jobs, 172))

// Tables that a service writes on the side, while the event itself goes
// elsewhere. With the outbox and the jobs the table is a step of its own.
interface Store {
  id: string
  column: ColumnId
  writer: Service
  title: string
  note: string
  tabs: SampleTab[]
  /** Below its writer, in the same column, instead of a step further. */
  below?: boolean
}
const ORDERS: SampleTab = { label: 'Orders', kind: 'orders' }
const DELIVERIES: SampleTab = { label: 'Deliveries', kind: 'jobs' }
const caughtText = computed(() => (props.state.queues.inbox_duplicates === 1 ? 'duplicate caught' : 'duplicates caught'))
const INBOX: SampleTab = { label: 'Inbox', kind: 'inbox' }
const stores = computed<Store[]>(() => {
  const { number, sender, jobs } = stage.value
  // The inbox is not a step on the way: nothing waits in it.
  if (jobs) return [{ id: 'store-inbox', column: 'webhook-dispatcher', writer: 'webhook-dispatcher', title: 'Inbox', note: '', tabs: [INBOX], below: true }]
  if (sender === 'commerce-api') {
    return [{ id: 'store-api', column: 'stored', writer: sender, title: 'Orders, deliveries', note: 'saved first', tabs: [ORDERS, DELIVERIES] }]
  }
  const deliveries: Store = {
    id: 'store-dispatcher', column: 'stored', writer: sender, title: number === 4 ? 'Inbox, deliveries' : 'Deliveries',
    note: number === 4 ? `${fmtCount(props.state.queues.inbox_duplicates)} ${caughtText.value}` : 'saved first',
    tabs: number === 4 ? [INBOX, DELIVERIES] : [DELIVERIES],
  }
  if (number > 2) return [deliveries]
  return [{ id: 'store-api', column: 'nats', writer: 'commerce-api', title: 'Orders', note: 'a separate write', tabs: [ORDERS] }, deliveries]
})
const storeBox = (s: Store): Box => ({ x: columns.value[s.column].x, y: middle.value + STORE_Y, w: columns.value[s.column].w, h: STORE_H })

interface Placed {
  instance: LiveInstance
  service: Service
  name: string
  index: number
  of: number
  box: Box
}
const placed = computed<Placed[]>(() =>
  (Object.keys(SERVICES) as Service[]).filter((service) => has.value[service]).flatMap((service) => {
    const list = props.state.instances.filter((i) => i.service === service)
    const s = SERVICES[service]
    return list.map((instance, index) => ({
      instance, service, index, of: list.length, name: `${s.short} ${instance.number}`,
      box: inColumn(columns.value[service], index, list.length, s.h),
    }))
  }),
)
const merchants = computed(() =>
  props.state.merchants.map((merchant, i) => ({
    merchant,
    color: merchantColor(i),
    box: inColumn(columns.value.merchants, i, merchantPlaces.value, MERCHANT_H),
  })),
)
const newMerchantBox = computed(() => inColumn(columns.value.merchants, merchantPlaces.value - 1, merchantPlaces.value, MERCHANT_H))
const nats = computed(() => props.state.instances.find((i) => i.service === 'nats'))
const postgres = computed(() => props.state.instances.find((i) => i.service === 'postgres'))
const databaseNote = computed(() =>
  postgres.value && postgres.value.state !== 'running' ? postgres.value.state : 'same database',
)

const titles = computed(() => {
  const above = (c: { x: number; w: number }, box: Box | undefined, text: string, note = '') => ({ text, note, x: c.x, w: c.w, y: (box?.y ?? middle.value) - TITLE_H })
  const at = columns.value
  return [
    ...(Object.keys(SERVICES) as Service[]).filter((s) => has.value[s]).map((s) => {
      const all = placed.value.filter((p) => p.service === s)
      return above(at[s], all[0]?.box, SERVICES[s].title, `${all.filter((p) => isUp(p.instance)).length} of ${all.length}`)
    }),
    ...(has.value.outbox ? [above(at.outbox, outbox.value, 'PostgreSQL', databaseNote.value)] : []),
    ...(has.value.jobs ? [above(at.jobs, jobs.value, 'PostgreSQL', databaseNote.value)] : []),
    ...(has.value.nats ? [above(at.nats, natsBox.value, 'Message broker')] : []),
    ...stores.value.map((s) => above(at[s.column], storeBox(s), 'PostgreSQL', databaseNote.value)),
    above(at.merchants, merchants.value[0]?.box ?? newMerchantBox.value, 'Merchants'),
  ]
})
const px = (b: Box) => ({ left: `${b.x}px`, top: `${b.y}px`, width: `${b.w}px`, height: `${b.h}px` })
const midY = (b: Box) => b.y + b.h / 2
const right = (b: Box) => b.x + b.w

const colorOf = (id: string) => {
  const i = props.state.merchants.findIndex((m) => m.id === id)
  return i < 0 ? 'var(--muted)' : merchantColor(i)
}
const slotsOf = (i: LiveInstance) => {
  const taken = Object.entries(i.slots ?? {}).flatMap(([id, n]) => Array.from({ length: n }, () => colorOf(id)))
  return Array.from({ length: Math.max(props.state.settings.worker_concurrency, taken.length) }, (_, k) => taken[k])
}
const busySlots = (i: LiveInstance) => Object.values(i.slots ?? {}).reduce((a, b) => a + b, 0)
const dueShares = computed(() => {
  const total = props.state.queues.due ?? 0
  return props.state.merchants
    .map((m, i) => ({ id: m.id, color: merchantColor(i), share: total ? (m.due / total) * 100 : 0 }))
    .filter((s) => s.share > 0)
})
const serverText = (m: LiveMerchant) => {
  if (!m.enabled) return 'webhooks off'
  if (!m.server) return 'no data'
  if (m.server.hang) return 'does not answer'
  if (m.server.failure_rate >= 1) return 'server down'
  const failing = m.server.failure_rate > 0 ? `, ${Math.round(m.server.failure_rate * 100)}% fail` : ''
  return `${fmtMs((m.server.latency_min_ms + m.server.latency_max_ms) / 2)}${failing}`
}
const serverTone = (m: LiveMerchant) => {
  if (!m.enabled) return 'var(--muted)'
  if (!m.server || m.server.hang || m.server.failure_rate >= 1) return 'var(--err)'
  return m.server.failure_rate > 0 || m.server.latency_max_ms >= 1000 ? 'var(--warn)' : 'var(--ok)'
}

// Connections. The rate sets how many dots travel along each one.
interface Edge {
  id: string
  points: Point[]
  on: boolean
  rate: number
  color: string
  line?: string
  arrow: boolean
  both?: boolean // arrows and dots in both directions; the line is a loop on the right
  label: string
  data: SampleTab // what travels along it
  failed?: number // share of dots drawn as failed
}
const ACCENT = '#6aa2ff'

// What each step takes, what it gives to the next one, and what it saves.
const DATA = computed<Record<Service, SampleTab[]>>(() => {
  const { broker, outbox, jobs } = stage.value
  const webhook: SampleTab = { label: 'Sends: webhook', kind: 'webhooks' }
  const message: SampleTab = { label: 'Publishes: message', kind: 'nats' }
  const delivery: SampleTab = { label: 'Saves: delivery', kind: 'jobs' }
  return {
    'commerce-api': [
      { label: 'Takes: order', kind: 'orders' },
      ...(outbox ? [{ label: 'Writes: outbox row', kind: 'outbox' } as const] : broker ? [message] : [webhook, delivery]),
    ],
    'outbox-relay': [{ label: 'Reads: outbox row', kind: 'outbox' }, message],
    'webhook-dispatcher': [
      { label: 'Receives: message', kind: 'nats' },
      ...(jobs ? [{ label: 'Writes: job', kind: 'jobs' } as const, { label: 'Writes: inbox', kind: 'inbox' } as const] : [webhook, delivery]),
    ],
    'delivery-worker': [{ label: 'Takes: job', kind: 'jobs' }, webhook],
  }
})

/** S-curve that leaves and arrives horizontally, as short straight pieces. */
function curve([ax, ay]: Point, [bx, by]: Point): Point[] {
  if (ay === by) return [[ax, ay], [bx, by]]
  const cx = (ax + bx) / 2
  return Array.from({ length: 25 }, (_, i) => {
    const t = i / 24
    const u = 1 - t
    return [
      u * u * u * ax + 3 * u * u * t * cx + 3 * u * t * t * cx + t * t * t * bx,
      u * u * u * ay + 3 * u * u * t * ay + 3 * u * t * t * by + t * t * t * by,
    ]
  })
}
/** Line that leaves to the right and comes back from the right, further down. */
const loop = ([ax, ay]: Point, [bx, by]: Point, reach: number): Point[] =>
  Array.from({ length: 25 }, (_, i) => {
    const t = i / 24
    const u = 1 - t
    return [
      u * u * u * ax + 3 * u * t * (Math.max(ax, bx) + reach) + t * t * t * bx,
      u * u * (u + 3 * t) * ay + t * t * (3 * u + t) * by,
    ]
  })
/** Spreads the ends of n lines over the side of a node. */
const port = (b: Box, i: number, n: number) => midY(b) + (i - (n - 1) / 2) * Math.min(22, (b.h - 20) / n)

const edges = computed<Edge[]>(() => {
  const out: Edge[] = []
  if (has.value.gateway) {
    out.push({
      id: 'orders-line', on: true, arrow: true, color: ACCENT, rate: props.state.load.event_rate,
      label: 'Orders → Load balancer', data: { label: 'Orders', kind: 'orders' },
      points: curve([right(orders.value), middle.value], [gateway.value.x, middle.value]),
    })
  }
  const natsUp = isUp(nats.value)
  const { broker, outbox: usesOutbox, jobs: usesJobs } = stage.value
  // Without a next place the service sends to the merchants.
  const between: Record<Service, [Box, Box | null, string, string]> = {
    'commerce-api': [
      has.value.gateway ? gateway.value : orders.value,
      usesOutbox ? outbox.value : broker ? natsBox.value : null,
      has.value.gateway ? 'Load balancer' : 'Orders',
      usesOutbox ? 'Outbox' : broker ? 'NATS' : 'Merchants',
    ],
    'outbox-relay': [outbox.value, natsBox.value, 'Outbox', 'NATS'],
    'webhook-dispatcher': [natsBox.value, usesJobs ? jobs.value : null, 'NATS', usesJobs ? 'Jobs' : 'Merchants'],
    'delivery-worker': [jobs.value, null, 'Jobs', 'Merchants'],
  }
  for (const p of placed.value) {
    const [from, to, fromName, toName] = between[p.service]
    const y = midY(p.box)
    const add = (id: 'in' | 'out', points: Point[], on: boolean, arrow = true) =>
      out.push({
        id: `${p.instance.id}-${id}`, points, on, arrow, color: ACCENT, rate: on ? (p.instance.rate ?? 0) : 0,
        label: id === 'in' ? `${fromName} → ${p.name}` : `${p.name} → ${toName}`,
        data: DATA.value[p.service][id === 'in' ? 0 : 1]!,
      })
    const on = isUp(p.instance)
    add('in', curve([right(from), port(from, p.index, p.of)], [p.box.x, y]), on && (from !== natsBox.value || natsUp))
    if (to) add('out', curve([right(p.box), y], [to.x, port(to, p.index, p.of)]), on && (to !== natsBox.value || natsUp))
    else add('out', curve([right(p.box), y], [hubX.value, middle.value]), on, false)
    const store = stores.value.find((s) => s.writer === p.service && !s.below)
    if (store) {
      const box = storeBox(store)
      out.push({
        id: `${p.instance.id}-store`, on, arrow: true, color: ACCENT, rate: on ? (p.instance.rate ?? 0) : 0,
        label: `${p.name} → ${store.title}`, data: store.tabs.at(-1)!,
        points: curve([right(p.box), y + 9], [box.x, port(box, p.index, p.of)]),
      })
    }
  }
  // Both ways: the dispatcher writes the ID of an event and learns whether it
  // was there before.
  for (const s of stores.value.filter((s) => s.below)) {
    const box = storeBox(s)
    for (const p of placed.value.filter((p) => p.service === s.writer)) {
      const on = isUp(p.instance)
      out.push({
        id: `${p.instance.id}-${s.id}`, on, arrow: true, both: true, color: ACCENT, rate: on ? (p.instance.rate ?? 0) : 0,
        label: `${p.name} ↔ ${s.title}`, data: s.tabs[0]!,
        points: loop([right(p.box), midY(p.box) + 13], [right(box), port(box, p.of - 1 - p.index, p.of)], 32 + 28 * (p.of - 1 - p.index)),
      })
    }
  }
  for (const { merchant: m, color, box } of merchants.value) {
    const rate = m.server?.request_rate ?? 0
    out.push({
      id: `merchant-${m.id}`, on: m.enabled, arrow: true, rate, color, line: color,
      label: `${SERVICES[stage.value.sender].title} → ${m.name}`, data: { label: 'Webhooks', kind: 'webhooks', merchant: m.id },
      points: curve([hubX.value, middle.value], [box.x, midY(box)]),
      failed: rate ? (m.server?.rejected_rate ?? 0) / rate : 0,
    })
  }
  return out
})
const linePath = (p: Point[]) => 'M' + p.map(([x, y]) => `${x.toFixed(1)} ${y.toFixed(1)}`).join('L')
const arrowHead = (e: Edge) => {
  const [x, y] = e.points[e.points.length - 1]!
  if (!e.both) return `M${x - 9} ${y - 5}L${x - 1} ${y}L${x - 9} ${y + 5}z`
  return [e.points[0]!, [x, y]].map(([x, y]) => `M${x! + 9} ${y! - 5}L${x! + 1} ${y}L${x! + 9} ${y! + 5}z`).join('')
}

// Moving dots, drawn on a canvas above the lines.
const SPEED = 150 // pixels per second
const FAILED = '#f0616d'
interface Dot {
  points: Point[]
  travelled: number
  color: string
}
const canvas = useTemplateRef<HTMLCanvasElement>('canvas')
let dots: Dot[] = []
const due = new Map<string, number>()
let frame = 0
let last = 0

/** Up to 4 per second one dot is one event; above that the density grows slowly. */
const dotsPerSecond = (rate: number) => (rate <= 4 ? rate : 4 * (1 + Math.log2(rate / 4) / 2))

function position(points: Point[], distance: number): Point | null {
  for (let i = 1; i < points.length; i++) {
    const [ax, ay] = points[i - 1]!
    const [bx, by] = points[i]!
    const length = Math.hypot(bx - ax, by - ay)
    if (distance <= length && length > 0) {
      const f = distance / length
      return [ax + (bx - ax) * f, ay + (by - ay) * f]
    }
    distance -= length
  }
  return null
}

function draw(now: number) {
  frame = requestAnimationFrame(draw)
  const ctx = canvas.value?.getContext('2d')
  if (!ctx) return
  const dt = Math.min((now - last) / 1000, 0.1)
  last = now
  for (const e of edges.value) {
    let n = (due.get(e.id) ?? Math.random()) + dotsPerSecond(e.rate) * dt
    for (; n >= 1; n--) {
      dots.push({ points: e.points, travelled: 0, color: Math.random() < (e.failed ?? 0) ? FAILED : e.color })
      if (e.both) dots.push({ points: e.points.toReversed(), travelled: 0, color: e.color })
    }
    due.set(e.id, n)
  }
  ctx.setTransform(2, 0, 0, 2, 0, 0)
  ctx.clearRect(0, 0, width.value, height.value)
  dots = dots.filter((d) => {
    d.travelled += SPEED * dt
    const p = position(d.points, d.travelled)
    if (!p) return false
    ctx.fillStyle = d.color
    ctx.beginPath()
    ctx.arc(p[0], p[1], 3.5, 0, Math.PI * 2)
    ctx.fill()
    return true
  })
}
watch([height, width], () => (dots = [])) // the lines moved
onMounted(() => {
  if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) return
  last = performance.now()
  frame = requestAnimationFrame(draw)
})

// Menus: open while the pointer is over an item, a line, or the menu itself,
// or on Enter or Space. A click opens the large table; without a mouse, a tap
// opens the menu, which leads to the table.
const canHover = window.matchMedia('(hover: hover)').matches
type MenuKind = 'orders' | 'gateway' | 'outbox' | 'instance' | 'jobs' | 'store' | 'merchant' | 'line'
type Anchor = Pick<Element, 'getBoundingClientRect'>
const menu = shallowRef<{ kind: MenuKind; id: string; el: Anchor; focus: boolean } | null>(null)
let menuTimer: ReturnType<typeof setTimeout> | undefined
const keepMenu = () => clearTimeout(menuTimer)
function openMenu(kind: MenuKind, id: string, el: Anchor, focus = false) {
  keepMenu()
  menu.value = { kind, id, el, focus }
}
function closeMenu() {
  keepMenu()
  const el = menu.value?.el
  if (el instanceof HTMLElement && document.activeElement?.closest('[role=dialog]')) el.focus({ preventScroll: true })
  menu.value = null
}
function leaveMenu() {
  keepMenu()
  menuTimer = setTimeout(closeMenu, 250)
}
const trigger = (kind: MenuKind, id: string, label: string) => ({
  role: 'button',
  tabindex: 0,
  'aria-haspopup': 'dialog' as const,
  'aria-expanded': menu.value?.id === id,
  'aria-label': `${label}, details`,
  'data-menu': id,
  class: ['item', { open: menu.value?.id === id }],
  onPointerenter: (e: PointerEvent) => {
    if (e.pointerType === 'touch' || e.buttons) return
    const el = e.currentTarget as HTMLElement
    keepMenu()
    menuTimer = setTimeout(() => openMenu(kind, id, el), 120)
  },
  onPointerleave: leaveMenu,
  onClick: (e: MouseEvent) => (canHover ? openTable(kind, id) : openMenu(kind, id, e.currentTarget as HTMLElement)),
  onKeydown: (e: KeyboardEvent) => {
    if (e.key === 'Escape') closeMenu()
    if (e.key !== 'Enter' && e.key !== ' ') return
    e.preventDefault()
    openMenu(kind, id, e.currentTarget as HTMLElement, true)
  },
})
// A line has no useful box of its own: its menu opens next to the pointer.
let pointer = new DOMRect()
const onLineMove = (e: PointerEvent) => (pointer = new DOMRect(e.clientX, e.clientY + 12, 0, 0))
const openLine = (id: string) => {
  const at = pointer
  openMenu('line', id, { getBoundingClientRect: () => at })
}
const lineTrigger = (id: string) => ({
  onPointerenter: (e: PointerEvent) => {
    if (e.pointerType === 'touch' || e.buttons) return
    onLineMove(e)
    keepMenu()
    menuTimer = setTimeout(() => openLine(id), 200)
  },
  onPointermove: onLineMove,
  onPointerleave: leaveMenu,
  onClick: (e: MouseEvent) => {
    if (canHover) return openTable('line', id)
    pointer = new DOMRect(e.clientX, e.clientY + 12, 0, 0)
    openLine(id)
  },
})
const menuInstance = computed(() => {
  if (menu.value?.kind !== 'instance') return null
  return props.state.instances.find((i) => i.id === menu.value!.id) ?? null
})
const menuMerchant = computed(() =>
  menu.value?.kind === 'merchant' ? props.state.merchants.find((m) => m.id === menu.value!.id) : undefined,
)

/** Name and data of an item or line. */
function describe(kind: MenuKind, id: string): { title: string; tabs: SampleTab[] } {
  switch (kind) {
    case 'orders': return { title: 'Orders', tabs: [ORDERS] }
    case 'gateway': return { title: 'Load balancer', tabs: [ORDERS] }
    case 'outbox': return { title: 'Outbox', tabs: [{ label: 'Rows', kind: 'outbox' }] }
    case 'jobs': return { title: 'Delivery jobs', tabs: [{ label: 'Rows', kind: 'jobs' }] }
    case 'store': {
      const store = stores.value.find((x) => x.id === id)
      return { title: store?.title ?? '', tabs: store?.tabs ?? [] }
    }
    case 'merchant': {
      const name = props.state.merchants.find((m) => m.id === id)?.name ?? ''
      return { title: name, tabs: [{ label: 'Webhooks', kind: 'webhooks', merchant: id }] }
    }
    case 'instance': {
      const p = placed.value.find((x) => x.instance.id === id)
      return p ? { title: p.name, tabs: DATA.value[p.service] } : { title: 'NATS', tabs: [{ label: 'Messages', kind: 'nats' }] }
    }
    case 'line': {
      const e = edges.value.find((x) => x.id === id)
      return { title: e?.label ?? '', tabs: e ? [e.data] : [] }
    }
  }
}
const menuInfo = computed(() => (menu.value ? describe(menu.value.kind, menu.value.id) : null))

// The large table, opened with a click. It keeps what it was opened with.
const dialog = useLiveDialog()
function openTable(kind: MenuKind, id: string, start = 0) {
  const info = describe(kind, id)
  closeMenu()
  if (info.tabs.length) dialog.value = { kind: 'table', ...info, start }
}
function openDialog(state: LiveDialogState) {
  closeMenu()
  dialog.value = state
}
// Kept from one merchant to the next.
const merchantTab = ref<'settings' | 'data'>('settings')

onBeforeUnmount(() => {
  cancelAnimationFrame(frame)
  keepMenu()
})
</script>

<template>
  <div class="stage" :style="{ width: `${width}px`, height: `${height}px` }">
    <svg class="lines" :width="width" :height="height" aria-hidden="true">
      <g v-for="e in edges" :key="e.id" :class="{ idle: !e.on, open: menu?.id === e.id }" :style="e.line ? { '--line': e.line } : {}">
        <path class="line-path" :d="linePath(e.points)" />
        <path v-if="e.arrow" class="arrow" :d="arrowHead(e)" />
        <path class="hit" :data-line="e.id" :d="linePath(e.points)" v-bind="lineTrigger(e.id)" />
      </g>
      <circle :cx="hubX" :cy="middle" r="5" class="hub" />
    </svg>
    <canvas ref="canvas" class="lines" :width="width * 2" :height="height * 2" :style="{ width: `${width}px`, height: `${height}px` }" />

    <div v-for="t in titles" :key="`${t.x}/${t.text}`" class="title" :style="{ left: `${t.x}px`, top: `${t.y}px`, width: `${t.w}px` }">
      {{ t.text }} <span class="muted">{{ t.note }}</span>
    </div>

    <div v-bind="trigger('orders', 'orders', 'Orders')" :style="px(orders)">
      <div class="node center">
        <strong>Orders</strong>
        <span class="big">{{ fmtRate(state.load.event_rate) }}</span>
        <span class="muted">{{ state.load.paused ? 'paused' : 'events/s' }}</span>
        <span v-if="state.load.error_rate > 0" class="error-text">{{ fmtRate(state.load.error_rate) }} err/s</span>
      </div>
    </div>
    <div v-if="has.gateway" v-bind="trigger('gateway', 'gateway', 'Load balancer')" :style="px(gateway)">
      <div class="node center">
        <strong>Load balancer</strong>
        <span class="muted">nginx</span>
      </div>
    </div>

    <div v-for="p in placed" :key="p.instance.id" v-bind="trigger('instance', p.instance.id, p.name)" :style="px(p.box)">
      <LiveInstance :instance="p.instance" :name="p.name" :unit="SERVICES[p.service].unit">
        <template v-if="p.service === 'delivery-worker'">
          <div class="slots" :class="{ held: !isUp(p.instance) }">
            <span v-for="(color, k) in slotsOf(p.instance)" :key="k" :style="color ? { background: color, borderColor: color } : {}" />
          </div>
          <div class="muted slot-text">
            <template v-if="isUp(p.instance)">{{ busySlots(p.instance) }} of {{ state.settings.worker_concurrency }} slots busy</template>
            <template v-else-if="busySlots(p.instance)">{{ busySlots(p.instance) }} jobs held by lease</template>
            <template v-else>no jobs</template>
          </div>
        </template>
      </LiveInstance>
    </div>

    <div v-if="has.outbox" v-bind="trigger('outbox', 'outbox', 'Outbox')" :style="px(outbox)">
      <div class="node database queue">
        <span><strong>Outbox</strong> <span class="muted">to publish</span></span>
        <span class="big">{{ fmtCount(state.queues.outbox) }}</span>
        <SparkLine :values="state.history.map((h) => h.outbox)" :width="150" />
      </div>
    </div>

    <div v-for="s in stores" :key="s.id" v-bind="trigger('store', s.id, s.title)" :style="px(storeBox(s))">
      <div class="node database queue">
        <template v-if="s.below">
          <span><strong>{{ s.title }}</strong> <span class="muted">{{ fmtCount(state.queues.inbox) }} events seen</span></span>
          <span><span class="big">{{ fmtCount(state.queues.inbox_duplicates) }}</span> <span class="muted">{{ caughtText }}</span></span>
        </template>
        <strong v-else>{{ s.title }}</strong>
        <span v-if="s.writer === stage.sender"><span class="count">{{ fmtCount(state.queues.in_progress) }}</span> <span class="muted">being sent</span></span>
        <span v-if="s.note" class="muted">{{ s.note }}</span>
      </div>
    </div>

    <div v-if="nats" v-bind="trigger('instance', nats.id, 'NATS')" :style="px(natsBox)">
      <LiveInstance :instance="nats" name="NATS">
        <div class="queue">
          <span><span class="big">{{ fmtCount(state.queues.nats) }}</span> <span class="muted">events waiting</span></span>
          <span v-if="!stage.jobs" class="muted">{{ fmtCount(state.queues.nats_unacked) }} with a dispatcher</span>
          <SparkLine :values="state.history.map((h) => h.nats)" :width="134" />
        </div>
      </LiveInstance>
    </div>

    <div v-if="has.jobs" v-bind="trigger('jobs', 'jobs', 'Delivery jobs')" :style="px(jobs)">
      <div class="node database queue">
        <span><strong>Jobs</strong> <span class="muted">for a worker</span></span>
        <span class="row nowrap">
          <span class="big">{{ fmtCount(state.queues.due) }}</span>
          <SparkLine :values="state.history.map((h) => h.due)" />
        </span>
        <span class="shares"><span v-for="s in dueShares" :key="s.id" :style="{ width: `${s.share}%`, background: s.color }" /></span>
        <span class="muted">waiting for retry</span>
        <span class="row nowrap">
          <span class="big">{{ fmtCount(state.queues.waiting) }}</span>
          <SparkLine :values="state.history.map((h) => h.waiting)" color="var(--warn)" />
        </span>
      </div>
    </div>

    <div v-for="{ merchant: m, color, box } in merchants" :key="m.id" v-bind="trigger('merchant', m.id, m.name)" :style="px(box)" :data-merchant="m.name">
      <div class="node merchant" :class="{ disabled: !m.enabled }" :style="{ borderLeftColor: color }">
        <div class="line">
          <span class="dot" :style="{ background: serverTone(m) }" />
          <strong class="name">{{ m.name }}</strong>
          <span class="spacer" />
          <span class="muted">{{ serverText(m) }}</span>
        </div>
        <div class="line">
          <span>{{ fmtRate(m.delivered_rate) }} delivered/s</span>
          <span class="muted">{{ m.delivery_time_s == null ? '' : `in ${fmtMs(m.delivery_time_s * 1000)}` }}</span>
          <span class="spacer" />
          <span v-if="stage.jobs" :class="m.due + m.waiting ? '' : 'muted'">{{ fmtCount(m.due + m.waiting) }} waiting</span>
          <span v-else :class="m.in_progress ? '' : 'muted'">{{ fmtCount(m.in_progress) }} being sent</span>
        </div>
      </div>
    </div>

    <div v-if="canAdd" :style="px(newMerchantBox)">
      <LiveNewMerchant @run="(fn) => emit('run', fn)" />
    </div>

    <LiveMenu v-if="menu && menuInfo" :key="menu.id" wide :anchor="menu.el" :label="menuInfo.title" :focus="menu.focus" @enter="keepMenu" @leave="leaveMenu" @close="closeMenu">
      <strong>{{ menuInfo.title }}</strong>
      <LiveOrders v-if="menu.kind === 'orders'" :load="state.load" @run="(fn) => emit('run', fn)" @one="openDialog({ kind: 'order' })" />

      <template v-else-if="menuInstance">
        <div class="muted">
          {{ menuInstance.state }}<template v-if="menuInstance.service === 'delivery-worker'">, {{ state.settings.worker_concurrency }} slots, lease {{ state.settings.worker_lease_s }} s</template>
        </div>
        <div class="actions">
          <button :disabled="busy.has(menu.id) || isUp(menuInstance)" @click="emit('act', menu.id, 'start')">Start</button>
          <button
            title="Finishes its current work first"
            :disabled="busy.has(menu.id) || !isUp(menuInstance) || menuInstance.state === 'stopping'"
            @click="emit('act', menu.id, 'stop')"
          >
            Stop
          </button>
          <button class="danger" title="Killed at once" :disabled="busy.has(menu.id) || !isUp(menuInstance)" @click="emit('act', menu.id, 'crash')">
            Crash
          </button>
        </div>
      </template>

      <template v-else-if="menu.kind === 'jobs'">
        <div class="muted">Isolation mode {{ state.settings.isolation_mode }}, lease {{ state.settings.worker_lease_s }} s</div>
        <table>
          <thead><tr><th>Merchant</th><th class="num">For a worker</th><th class="num">For retry</th></tr></thead>
          <tbody>
            <tr v-for="{ merchant: m, color } in merchants" :key="m.id">
              <td><span class="swatch" :style="{ background: color }" />{{ m.name }}</td>
              <td class="num">{{ fmtCount(m.due) }}</td>
              <td class="num">{{ fmtCount(m.waiting) }}</td>
            </tr>
          </tbody>
        </table>
      </template>

      <div v-else-if="menuMerchant" class="actions">
        <button :class="{ chosen: merchantTab === 'settings' }" :aria-pressed="merchantTab === 'settings'" @click="merchantTab = 'settings'">Settings</button>
        <button :class="{ chosen: merchantTab === 'data' }" :aria-pressed="merchantTab === 'data'" @click="merchantTab = 'data'">Webhooks</button>
        <button @click="openDialog({ kind: 'merchants', merchant: menuMerchant.id })">All settings</button>
      </div>

      <LiveMerchantMenu v-if="menuMerchant && merchantTab === 'settings'" :merchant="menuMerchant" :share="state.load.shares[menuMerchant.id] ?? 1" :jobs="stage.jobs" @run="(fn) => emit('run', fn)" />
      <template v-else>
        <LiveData v-if="menuInfo.tabs.length" :tabs="menuInfo.tabs" :merchants="state.merchants" @open="(i) => openTable(menu!.kind, menu!.id, i)" />
        <p v-if="menuInstance && menuInstance.service !== 'nats'" class="small muted note">
          All instances of this service together: the records do not say which one handled them.
        </p>
      </template>
    </LiveMenu>
  </div>
</template>

<style scoped>
.stage { position: relative; font-size: 13px; line-height: 1.3; }
.stage > * { position: absolute; }
.lines { inset: 0; pointer-events: none; }
.lines g { --line: #66718f; }
.line-path { fill: none; stroke: var(--line); stroke-width: 2; opacity: 0.75; }
.arrow { fill: var(--line); }
.idle { opacity: 0.45; }
/* Wider than the visible line, so that it is easy to point at. */
.hit { fill: none; stroke: transparent; stroke-width: 16; pointer-events: stroke; cursor: pointer; }
.lines g:hover .line-path, .lines g.open .line-path { stroke-width: 4; opacity: 1; }
.lines g:hover, .lines g.open { opacity: 1; }
.idle .line-path { stroke-dasharray: 4 6; }
.hub { fill: #66718f; }
.title { font-weight: 600; white-space: nowrap; }
.title .muted { font-weight: 400; font-size: 12px; }
.item { cursor: pointer; border-radius: 6px; }
.item:hover, .item.open, .item:focus-visible { outline: 2px solid var(--accent); outline-offset: 1px; }
.node { height: 100%; padding: 10px 12px; background: var(--panel-2); border: 1px solid var(--border); border-radius: 6px; }
.center { display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 3px; padding: 6px; text-align: center; }
.database { background: #162231; border-color: #35567c; border-radius: 12px; }
.count { font-size: 15px; font-weight: 600; font-variant-numeric: tabular-nums; }
.big { font-size: 20px; font-weight: 600; font-variant-numeric: tabular-nums; min-width: 48px; }
.queue { display: flex; flex-direction: column; justify-content: space-between; min-width: 0; }
.shares { display: flex; height: 6px; border-radius: 3px; overflow: hidden; background: var(--border); }
.slots { display: flex; gap: 4px; flex-wrap: wrap; }
.slots span { width: 15px; height: 12px; border: 1px solid #434a5c; border-radius: 2px; }
.slots.held span { opacity: 0.45; }
.slot-text { font-size: 12px; }
.merchant { display: flex; flex-direction: column; justify-content: center; gap: 6px; padding: 6px 12px; border-left-width: 4px; }
.merchant.disabled { opacity: 0.55; border-style: dashed; border-left-style: solid; }
.line { display: flex; align-items: center; gap: 6px; white-space: nowrap; min-width: 0; }
.name { overflow: hidden; text-overflow: ellipsis; }
.dot { width: 8px; height: 8px; border-radius: 50%; flex-shrink: 0; }
.actions { display: flex; gap: 6px; }
.actions button { flex: 1; padding-block: 4px; }
.actions .chosen { border-color: var(--accent); color: var(--accent); }
.note { margin: 0; }
.swatch { display: inline-block; width: 9px; height: 9px; border-radius: 2px; margin-right: 6px; }
</style>
