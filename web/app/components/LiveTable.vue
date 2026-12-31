<script setup lang="ts">
// Large window with all columns of the newest records.
const props = defineProps<{ title: string; tabs: SampleTab[]; start?: number; jobs: boolean }>()
const emit = defineEmits<{ close: [] }>()

const scroller = useTemplateRef<HTMLElement>('scroller')
const { index, tab, view, rows, problem, merchant, status, choose, reset, refresh } = useSamples(() => props.tabs, TABLE_ROWS, props.start)
const { merchants, load } = useMerchants()

// Opening a row or scrolling down stops the refresh, so nothing moves away
// while it is being read.
const live = ref(true)
const openRow = ref<string | null>(null)
usePolling(refresh, 2000, live)
function toggleRow(key: string) {
  if (window.getSelection()?.toString()) return // text was selected, not clicked
  openRow.value = openRow.value === key ? null : key
  if (openRow.value) live.value = false
}
function onScroll() {
  if (scroller.value!.scrollTop > 0) live.value = false
}
function toggleLive() {
  if (live.value) live.value = false
  else restart()
}
function restart() {
  openRow.value = null
  scroller.value?.scrollTo({ top: 0 })
  live.value = true
  refresh()
}
function chooseTab(i: number) {
  choose(i)
  restart()
}
watch([merchant, status], () => {
  reset()
  restart()
})

const table = computed(() =>
  (rows.value ?? []).map((r) => {
    const all = view.value.all(r)
    return { key: view.value.key(r), all, values: view.value.fields.map((f) => all[f]) }
  }),
)
const hasDetails = computed(() => tab.value.kind === 'jobs' || tab.value.kind === 'orders')
const isObject = (v: unknown) => typeof v === 'object' && v !== null
function text(v: unknown, field: string, open: boolean): string {
  if (v == null || v === '') return v === '' ? '' : 'NULL'
  if (isObject(v)) return open ? JSON.stringify(v, null, 2) : JSON.stringify(v)
  return field.endsWith('_at') ? fmtDateTime(String(v)) : String(v)
}
const merchantName = (field: string, v: unknown) =>
  field === 'merchant_id' ? merchants.value.find((m) => m.id === v)?.name : undefined
const tone = (field: string, v: unknown) =>
  field === 'status' && v === 'failed' ? 'error-text' : field === 'last_error' && v ? 'error-text' : ''

onMounted(() => {
  refresh()
  load().catch(() => {}) // only for the names and the filter
})
</script>

<template>
  <LiveDialog :title="title" @close="emit('close')">
    <template #header>
      <div v-if="tabs.length > 1" class="tabs">
        <button v-for="(t, i) in tabs" :key="t.label" class="small" :class="{ chosen: i === index }" :aria-pressed="i === index" @click="chooseTab(i)">
          {{ t.label }}
        </button>
      </div>
      <select v-if="view.byMerchant" v-model="merchant" class="small" aria-label="Merchant">
        <option value="">All merchants</option>
        <option v-for="m in merchants" :key="m.id" :value="m.id">{{ m.name }}</option>
      </select>
      <select v-if="view.statuses.length" v-model="status" class="small" aria-label="Status">
        <option value="">Any status</option>
        <option v-for="s in view.statuses" :key="s">{{ s }}</option>
      </select>
      <span class="muted small">{{ view.source }}<template v-if="rows">, newest {{ rows.length }}</template></span>
    </template>
    <template #actions>
      <span class="small" :class="live ? 'live' : 'muted'">{{ live ? 'Live' : 'Paused' }}</span>
      <button class="small" @click="toggleLive">{{ live ? 'Pause' : 'Continue' }}</button>
    </template>

    <p v-if="problem" class="error-text message">{{ problem }}</p>
    <div ref="scroller" class="rows" tabindex="0" @scroll="onScroll">
      <table>
        <thead><tr><th v-for="f in view.fields" :key="f">{{ f }}</th></tr></thead>
        <tbody>
          <template v-for="r in table" :key="r.key">
            <tr class="clickable" :class="{ open: openRow === r.key }" @click="toggleRow(r.key)">
              <td
                v-for="(v, i) in r.values"
                :key="i"
                :class="[{ json: isObject(v), muted: v == null }, tone(view.fields[i]!, v)]"
                :title="merchantName(view.fields[i]!, v)"
              >{{ text(v, view.fields[i]!, openRow === r.key) }}</td>
            </tr>
            <tr v-if="hasDetails && openRow === r.key" class="details">
              <td :colspan="view.fields.length">
                <div class="inside">
                  <LiveDelivery v-if="tab.kind === 'jobs'" :id="r.all.id" :merchant="r.all.merchant_id" :jobs="jobs" />
                  <LiveOrderLink v-else :id="r.all.id" :merchant="r.all.merchant_id" />
                </div>
              </td>
            </tr>
          </template>
        </tbody>
      </table>
      <p v-if="rows && !rows.length" class="muted message">{{ merchant || status ? 'Nothing matches.' : view.empty }}</p>
    </div>
    <footer class="small muted">Click a row to see its values in full{{ tab.kind === 'jobs' ? ' and every try' : '' }}. {{ view.note }}</footer>
  </LiveDialog>
</template>

<style scoped>
.tabs { display: flex; gap: 4px; }
.tabs .chosen { border-color: var(--accent); color: var(--accent); }
select.small { padding: 2px 6px; max-width: 200px; }
.live { color: var(--ok); }
.message { margin: 0; padding: 12px 16px; }
.rows { flex: 1; min-height: 0; overflow: auto; outline: none; container-type: inline-size; }
.rows > table { width: max-content; min-width: 100%; border-collapse: separate; border-spacing: 0; font: 12px/1.5 var(--mono); }
.rows > table > thead th { position: sticky; top: 0; z-index: 1; background: var(--panel-2); color: var(--accent); }
.rows > table > thead th, .rows > table > tbody > tr > td { padding: 5px 12px; white-space: nowrap; }
.rows > table > tbody > tr > td { max-width: 520px; overflow: hidden; text-overflow: ellipsis; }
.rows > table > tbody > tr > td.json { max-width: 420px; }
.rows > table > tbody > tr.open > td { max-width: 620px; background: #22304a; white-space: pre-wrap; overflow-wrap: anywhere; }
.rows > table > tbody > tr.open > td:not(.json) { white-space: nowrap; }
.rows > table > tbody > tr.details > td { max-width: none; padding: 0; overflow: visible; background: #1a2538; }
/* Stays in view when the table is scrolled sideways. */
.inside { position: sticky; left: 0; width: 100cqw; padding: 10px 14px; white-space: normal; font: 13px/1.5 system-ui, sans-serif; }
footer { padding: 8px 16px; border-top: 1px solid var(--border); }
</style>
