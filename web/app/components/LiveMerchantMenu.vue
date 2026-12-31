<script setup lang="ts">
import type { LiveMerchant } from '~/types/live'

const props = defineProps<{ merchant: LiveMerchant; share: number; jobs: boolean }>()
const emit = defineEmits<{ run: [fn: () => Promise<unknown>] }>()

const latency = computed(() => {
  const s = props.merchant.server
  return s ? Math.round((s.latency_min_ms + s.latency_max_ms) / 2) : 0
})
const setMerchantServer = (body: ServerPatch) => emit('run', () => setServer(props.merchant, body))
</script>

<template>
  <label class="check">
    <input
      type="checkbox"
      :checked="merchant.enabled"
      @change="(e) => emit('run', () => setMerchantEnabled(merchant, (e.target as HTMLInputElement).checked))"
    />
    Webhooks {{ merchant.enabled ? 'on' : 'off' }}
  </label>
  <p v-if="!merchant.enabled" class="small muted note">Orders continue, but no webhooks are created.{{ jobs ? ' Jobs already waiting end as failed.' : '' }}</p>

  <div>
    <div class="label">Share of orders</div>
    <LiveSlider
      :model-value="share"
      :min="0" :max="10" :step="1"
      label="Share of orders"
      :format="(v) => `×${v}`"
      @commit="(v) => emit('run', () => setLoad({ shares: { [merchant.id]: v } }))"
    />
  </div>

  <template v-if="merchant.server">
    <div>
      <div class="label">Server</div>
      <div class="presets">
        <button
          v-for="p in PROFILES"
          :key="p"
          class="small"
          :class="{ chosen: merchant.server.profile === p }"
          :aria-pressed="merchant.server.profile === p"
          @click="setMerchantServer({ profile: p })"
        >
          {{ p }}
        </button>
      </div>
    </div>
    <div>
      <div class="label">Response time</div>
      <LiveSlider
        :model-value="latency"
        :min="0" :max="5000" :step="50"
        label="Response time"
        :format="fmtMs"
        @commit="(v) => setMerchantServer(aroundLatency(v))"
      />
    </div>
    <div>
      <div class="label">Failures</div>
      <LiveSlider
        :model-value="Math.round(merchant.server.failure_rate * 100)"
        :min="0" :max="100" :step="5"
        label="Failures"
        :format="(v) => `${v}%`"
        @commit="(v) => setMerchantServer({ failure_rate: v / 100 })"
      />
    </div>
  </template>
  <p v-else class="small muted note">The simulated server has no data yet.</p>

  <dl>
    <template v-if="jobs">
      <dt>Waiting for a worker</dt><dd>{{ fmtCount(merchant.due) }}</dd>
      <dt>Waiting for retry</dt><dd>{{ fmtCount(merchant.waiting) }}</dd>
    </template>
    <template v-else>
      <dt>Being sent</dt><dd>{{ fmtCount(merchant.in_progress) }}</dd>
    </template>
    <dt>Delivered/s</dt><dd>{{ fmtRate(merchant.delivered_rate) }}</dd>
    <dt>Failed tries/s</dt><dd>{{ fmtRate(merchant.server?.rejected_rate) }}</dd>
    <dt>Delivery time</dt><dd>{{ merchant.delivery_time_s == null ? '–' : fmtMs(merchant.delivery_time_s * 1000) }}</dd>
    <dt>Duplicates</dt><dd>{{ fmtCount(merchant.server?.duplicates) }}</dd>
    <dt>Invalid signatures</dt><dd :class="{ 'error-text': merchant.server?.invalid_signatures }">{{ fmtCount(merchant.server?.invalid_signatures) }}</dd>
  </dl>
</template>

<style scoped>
.label { margin-bottom: 3px; font-size: 12px; color: var(--muted); }
.note { margin: 0; }
.presets { display: grid; grid-template-columns: repeat(3, 1fr); gap: 4px; }
.presets button { padding: 3px 4px; }
.chosen { border-color: var(--accent); color: var(--accent); }
dl { display: grid; grid-template-columns: 1fr auto; gap: 2px 12px; margin: 0; padding-top: 8px; border-top: 1px solid var(--border); font-size: 12px; }
dt { color: var(--muted); }
dd { margin: 0; text-align: right; font-variant-numeric: tabular-nums; }
</style>
