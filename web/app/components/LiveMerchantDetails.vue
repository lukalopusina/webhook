<script setup lang="ts">
// One merchant: its endpoints, the servers behind them, and links to its data.
import type { Endpoint, List } from '~/types/api'

const props = defineProps<{ id: string; name: string }>()

const runtime = useRuntimeConfig()
const { data: config } = usePlatformConfig()
const dialog = useLiveDialog()
const base = computed(() => `/v1/merchants/${props.id}`)

const endpoints = ref<Endpoint[] | null>(null)
const showSecrets = ref(false)
const problem = ref('')
async function run(fn: () => Promise<unknown>) {
  problem.value = ''
  try {
    await fn()
    endpoints.value = (await platformApi<List<Endpoint>>(`${base.value}/endpoints`)).data
  } catch (e) {
    problem.value = errorMessage(e)
  }
}
onMounted(() => run(async () => {}))

const toggle = (ep: Endpoint) =>
  run(() => platformApi(`${base.value}/endpoints/${ep.id}`, { method: 'PATCH', body: { enabled: !ep.enabled } }))

/** The simulated server behind an endpoint; undefined for other addresses. */
const receiverOf = (ep: Endpoint) => {
  const prefix = `${runtime.public.webhookTargetUrl}/hooks/`
  return ep.url.startsWith(prefix) ? ep.url.slice(prefix.length) : undefined
}

const target = ref<'simulator' | 'custom'>('simulator')
const profile = ref<string>('healthy')
const customUrl = ref('')
const types = ref<string[]>([])
watchEffect(() => {
  if (!types.value.length && config.value) types.value = [...config.value.event_types]
})
const add = () =>
  run(async () => {
    if (target.value === 'custom') {
      await platformApi(`${base.value}/endpoints`, { method: 'POST', body: { url: customUrl.value, event_types: types.value } })
      customUrl.value = ''
      return
    }
    // A number keeps the server apart from those of the merchant's other endpoints.
    const receiver = `${slugify(props.name).slice(0, 40)}-${props.id.slice(-6)}-${(endpoints.value?.length ?? 0) + 1}`
    await createSimulatedEndpoint({
      merchantId: props.id, receiver, profile: profile.value, eventTypes: types.value, targetUrl: runtime.public.webhookTargetUrl,
    })
  })

const openTable = (kind: SampleKind, label: string) =>
  (dialog.value = { kind: 'table', title: label, tabs: [{ label, kind, merchant: props.id }] })
</script>

<template>
  <div class="row">
    <button @click="openTable('orders', 'Orders')">Orders</button>
    <button @click="openTable('jobs', 'Deliveries')">Deliveries</button>
    <button @click="openTable('webhooks', 'Webhooks')">Webhooks</button>
    <button class="primary" @click="dialog = { kind: 'order', merchant: id }">Create one order</button>
    <span class="spacer" />
    <label class="check"><input v-model="showSecrets" type="checkbox"> Show secrets</label>
  </div>
  <p v-if="problem" class="error-text note">{{ problem }}</p>

  <section v-for="ep in endpoints ?? []" :key="ep.id" class="endpoint">
    <div class="row">
      <strong class="mono url">{{ ep.url }}</strong>
      <button class="small" :title="ep.enabled ? 'Turn off' : 'Turn on'" @click="toggle(ep)">
        <StatusBadge :status="ep.enabled ? 'enabled' : 'disabled'" />
      </button>
    </div>
    <div class="row small muted">
      <span>{{ ep.event_types.length === config?.event_types.length ? 'All event types' : ep.event_types.join(', ') }}</span>
      <span class="mono">{{ showSecrets ? ep.secret : 'whsec_••••••' }}</span>
    </div>
    <LiveReceiver v-if="receiverOf(ep)" :name="receiverOf(ep)!" />
    <p v-else class="small muted note">Not a simulated server, so it has no settings here.</p>
  </section>
  <p v-if="endpoints && !endpoints.length" class="muted note">No endpoints: the events of this merchant are recorded but not delivered.</p>

  <form class="endpoint" @submit.prevent="add">
    <strong>Add an endpoint</strong>
    <div class="row">
      <select v-model="target" aria-label="Kind of endpoint">
        <option value="simulator">Simulated server</option>
        <option value="custom">Other address</option>
      </select>
      <select v-if="target === 'simulator'" v-model="profile" aria-label="Preset">
        <option v-for="p in PROFILES" :key="p">{{ p }}</option>
      </select>
      <input v-else v-model="customUrl" type="url" required placeholder="https://example.com/webhooks" class="address" aria-label="Address">
      <button class="primary" :disabled="!types.length">Add</button>
    </div>
    <div class="row">
      <label v-for="t in config?.event_types" :key="t" class="check"><input v-model="types" type="checkbox" :value="t"> {{ t }}</label>
    </div>
  </form>
</template>

<style scoped>
.endpoint { display: flex; flex-direction: column; gap: 10px; padding: 12px 14px; background: var(--panel-2); border: 1px solid var(--border); border-radius: var(--radius); }
.endpoint :deep(input), .endpoint :deep(select), .endpoint :deep(button:not(.primary)) { background: var(--panel); }
.url { overflow-wrap: anywhere; font-size: 13px; }
.address { min-width: 320px; }
.note { margin: 0; }
</style>
