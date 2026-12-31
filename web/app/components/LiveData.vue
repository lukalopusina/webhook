<script setup lang="ts">
// The newest few records in short, for the menus; the whole table opens from here.
import type { LiveMerchant } from '~/types/live'

const props = defineProps<{ tabs: SampleTab[]; merchants: LiveMerchant[] }>()
const emit = defineEmits<{ open: [tab: number] }>()

const { index, view, rows, problem, choose, refresh } = useSamples(() => props.tabs, 5)
onMounted(refresh)
usePolling(refresh, 1000)

const merchantName = (id: string) => props.merchants.find((m) => m.id === id)?.name ?? shortId(id)
</script>

<template>
  <div class="data">
    <div v-if="tabs.length > 1" class="tabs">
      <button v-for="(t, i) in tabs" :key="t.label" class="small" :class="{ chosen: i === index }" :aria-pressed="i === index" @click="choose(i), refresh()">
        {{ t.label }}
      </button>
    </div>
    <div class="source small">
      <span>{{ view.source }}</span>
      <span class="muted">newest 5</span>
    </div>
    <div v-if="problem" class="small error-text">{{ problem }}</div>
    <div class="list">
      <table>
        <thead><tr><th v-for="c in view.columns" :key="c">{{ c }}</th></tr></thead>
        <tbody>
          <tr v-for="r in rows ?? []" :key="view.key(r)" class="clickable" @click="emit('open', index)">
            <td v-for="(c, i) in view.cells(r, merchantName)" :key="i" :class="c.tone" :title="c.text">{{ c.text }}</td>
          </tr>
        </tbody>
      </table>
      <p v-if="rows && !rows.length" class="small muted">{{ view.empty }}</p>
    </div>
    <button @click="emit('open', index)">Open table <span class="small muted">all columns, last {{ TABLE_ROWS }} rows</span></button>
  </div>
</template>

<style scoped>
.data { display: flex; flex-direction: column; gap: 8px; }
.tabs { display: flex; gap: 4px; }
.tabs button { flex: 1; padding: 4px 6px; }
.tabs .chosen { border-color: var(--accent); color: var(--accent); }
.source { display: flex; justify-content: space-between; gap: 8px; }
/* Fixed height, so the menu does not jump when the rows arrive. */
.list { height: 164px; overflow: hidden; }
.list p { margin: 8px 0 0; }
th, td { max-width: 140px; padding: 4px 6px; font-size: 12px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
td { font-variant-numeric: tabular-nums; }
td.ok { color: var(--ok); }
td.warn { color: var(--warn); }
td.err { color: var(--err); }
</style>
