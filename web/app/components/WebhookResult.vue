<script setup lang="ts">
import type { OrderResponse } from '~/types/api'

defineProps<{ result: OrderResponse; roundTripMs: number }>()
</script>

<template>
  <div class="stack">
    <div class="stat-grid">
      <div class="stat">
        <div class="label">API round trip (browser)</div>
        <div class="value">{{ fmtMs(roundTripMs) }}</div>
      </div>
      <div class="stat">
        <div class="label">
          {{ result.webhooks.mode === 'sync' ? 'Time spent delivering webhooks'
            : result.webhooks.status === 'stored' ? 'Time spent after commit' : 'Time spent publishing the event' }}
        </div>
        <div class="value">{{ fmtMs(result.webhooks.duration_ms) }}</div>
      </div>
      <div class="stat">
        <div class="label">Event</div>
        <div class="value small">
          {{ result.event.type }} <span class="muted">#{{ result.event.sequence }}</span>
        </div>
      </div>
    </div>
    <p v-if="result.webhooks.error" class="error-text">Pipeline error: {{ result.webhooks.error }}</p>
    <p v-else-if="result.webhooks.status === 'queued'" class="small">
      Event queued in NATS JetStream
      <span v-if="result.webhooks.stream_sequence" class="muted">(stream sequence {{ result.webhooks.stream_sequence }})</span>.
      The webhook dispatcher delivers it in the background.
    </p>
    <p v-else-if="result.webhooks.status === 'stored'" class="small">
      Event committed to the outbox in the same transaction as the order. The outbox relay publishes
      it to NATS JetStream.
    </p>
    <table v-if="result.webhooks.deliveries.length">
      <thead>
        <tr><th>Delivery</th><th>Endpoint</th><th>Status</th><th>HTTP</th><th class="num">Duration</th><th>Error</th></tr>
      </thead>
      <tbody>
        <tr v-for="d in result.webhooks.deliveries" :key="d.delivery_id">
          <td class="mono">{{ shortId(d.delivery_id) }}</td>
          <td class="mono">{{ shortId(d.endpoint_id) }}</td>
          <td><StatusBadge :status="d.status" /></td>
          <td>{{ d.status_code ?? '–' }}</td>
          <td class="num">{{ fmtMs(d.duration_ms) }}</td>
          <td class="small error-text">{{ d.error }}</td>
        </tr>
      </tbody>
    </table>
    <p v-else-if="result.webhooks.status === 'delivered'" class="muted small">
      No endpoint is subscribed to {{ result.event.type }}.
    </p>
  </div>
</template>
