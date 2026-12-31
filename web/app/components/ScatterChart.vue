<script setup lang="ts">
import type { ChartPoint } from '~/types/api'

const props = defineProps<{ points: ChartPoint[]; series: string[]; colors?: string[]; xLabel: string; yLabel: string }>()

const W = 900
const H = 280
const pad = { l: 56, r: 12, t: 12, b: 32 }
const palette = ['#6aa2ff', '#f5b84b', '#3ecf8e', '#f0616d', '#b38cff', '#4dd0e1', '#ff8a65']

const color = (s: string) => {
  const list = props.colors ?? palette
  return list[Math.max(0, props.series.indexOf(s)) % list.length]
}
const maxX = computed(() => Math.max(1, ...props.points.map((p) => p.x)))
const maxY = computed(() => niceCeil(Math.max(1, ...props.points.map((p) => p.y))))
const sx = (x: number) => pad.l + (x / maxX.value) * (W - pad.l - pad.r)
const sy = (y: number) => H - pad.b - (y / maxY.value) * (H - pad.t - pad.b)
const yTicks = computed(() => [0, 0.25, 0.5, 0.75, 1].map((f) => f * maxY.value))
const xTicks = computed(() => [0, 0.25, 0.5, 0.75, 1].map((f) => f * maxX.value))

function niceCeil(v: number): number {
  const mag = 10 ** Math.floor(Math.log10(v))
  return ([1, 2, 5, 10].find((m) => m * mag >= v) ?? 10) * mag
}
</script>

<template>
  <div>
    <svg :viewBox="`0 0 ${W} ${H}`" width="100%" role="img">
      <g v-for="t in yTicks" :key="t">
        <line :x1="pad.l" :x2="W - pad.r" :y1="sy(t)" :y2="sy(t)" stroke="#2a2f3a" />
        <text :x="pad.l - 6" :y="sy(t) + 4" text-anchor="end" fill="#8b93a7" font-size="11">{{ fmtMs(t) }}</text>
      </g>
      <text
        v-for="t in xTicks" :key="`x${t}`"
        :x="sx(t)" :y="H - pad.b + 14" text-anchor="middle" fill="#8b93a7" font-size="11"
      >{{ t.toFixed(1) }}</text>
      <text :x="(W + pad.l) / 2" :y="H - 2" text-anchor="middle" fill="#8b93a7" font-size="11">{{ xLabel }}</text>
      <text :x="12" :y="H / 2" text-anchor="middle" fill="#8b93a7" font-size="11" :transform="`rotate(-90 12 ${H / 2})`">
        {{ yLabel }}
      </text>
      <template v-for="(p, i) in points" :key="i">
        <rect
          v-if="p.error"
          :x="sx(p.x) - 3" :y="sy(p.y) - 3" width="6" height="6"
          fill="none" :stroke="color(p.series)" stroke-width="1.5"
        />
        <circle v-else :cx="sx(p.x)" :cy="sy(p.y)" r="2.5" :fill="color(p.series)" fill-opacity="0.8" />
      </template>
    </svg>
    <div class="row small">
      <span v-for="s in series" :key="s" class="row" style="gap: 4px; margin-right: 12px">
        <svg width="10" height="10"><circle cx="5" cy="5" r="4" :fill="color(s)" /></svg>{{ s }}
      </span>
      <span class="muted">□ = request failed</span>
    </div>
  </div>
</template>
