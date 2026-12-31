<script setup lang="ts">
import type { LiveInstance } from '~/types/live'

const props = defineProps<{ instance: LiveInstance; name: string; unit?: string }>()
const down = computed(() => !isUp(props.instance))
const TONES = { running: 'ok', starting: 'warn', unhealthy: 'warn', stopping: 'warn', stopped: 'off', crashed: 'err' } as const
</script>

<template>
  <div class="instance" :class="[TONES[instance.state], { down }]" :data-instance="instance.id">
    <div class="line">
      <span class="dot" />
      <strong>{{ name }}</strong>
      <span class="spacer" />
      <span v-if="instance.state !== 'running'" class="state">{{ instance.state }}</span>
      <span v-else-if="unit" class="rate">{{ fmtRate(instance.rate) }} {{ unit }}</span>
    </div>
    <slot />
  </div>
</template>

<style scoped>
.instance {
  display: flex;
  flex-direction: column;
  justify-content: center;
  gap: 7px;
  height: 100%;
  padding: 6px 10px;
  background: var(--panel-2);
  border: 1px solid var(--border);
  border-left: 3px solid var(--tone);
  border-radius: 6px;
}
.ok { --tone: var(--ok); }
.warn { --tone: var(--warn); }
.err { --tone: var(--err); }
.off { --tone: var(--muted); }
.down { background: var(--bg); border-style: dashed; border-left-style: solid; }
.down strong { color: var(--muted); }
.line { display: flex; align-items: center; gap: 6px; white-space: nowrap; }
.dot { width: 8px; height: 8px; border-radius: 50%; background: var(--tone); flex-shrink: 0; }
.state { color: var(--tone); }
.rate { font-variant-numeric: tabular-nums; color: var(--muted); }
</style>
