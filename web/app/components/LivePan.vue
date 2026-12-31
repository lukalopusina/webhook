<script setup lang="ts">
// Scrolling area that can also be moved by dragging its background. The
// scrollbars lie above the content and are visible only while it moves; the
// browser's own ones can take up space, so they are hidden.
// The content can be zoomed, or fitted to the area and kept so when the window
// or the content changes its size.
const props = withDefaults(defineProps<{
  /** Free space right of the content, in pixels of the screen. Not used when fitted. */
  room?: number
}>(), { room: 0 })
const el = useTemplateRef<HTMLElement>('el')
const content = useTemplateRef<HTMLElement>('content')

const MIN_ZOOM = 0.2
const MAX_ZOOM = 2
const STORAGE_KEY = 'live-zoom' // 'fit' or a number
const clampZoom = (z: number) => Math.min(MAX_ZOOM, Math.max(MIN_ZOOM, z))
const saved = localStorage.getItem(STORAGE_KEY)
const fitted = ref(saved === 'fit')
const manual = ref(clampZoom(Number(saved) || 1))
watch([fitted, manual], () => localStorage.setItem(STORAGE_KEY, fitted.value ? 'fit' : String(manual.value)))

const view = ref({ w: 0, h: 0 })
const size = ref({ w: 0, h: 0 }) // of the content, before the zoom
const zoom = computed(() => {
  if (!fitted.value || !size.value.w || !size.value.h) return manual.value
  return Math.min(MAX_ZOOM, view.value.w / size.value.w, view.value.h / size.value.h)
})
const space = computed(() => ({
  width: `${size.value.w * zoom.value + (fitted.value ? 0 : props.room)}px`,
  height: `${size.value.h * zoom.value}px`,
}))

function measure() {
  view.value = { w: el.value!.clientWidth, h: el.value!.clientHeight }
  size.value = { w: content.value!.offsetWidth, h: content.value!.offsetHeight }
}
let observer: ResizeObserver | undefined
onMounted(() => {
  measure()
  observer = new ResizeObserver(measure)
  observer.observe(el.value!)
  observer.observe(content.value!)
})
onBeforeUnmount(() => observer?.disconnect())

/** Zooms around a point of the screen, by default the middle of the area. */
async function zoomTo(value: number, at?: { x: number; y: number }) {
  const s = el.value!
  const area = s.getBoundingClientRect()
  const { x, y } = at ?? { x: area.left + area.width / 2, y: area.top + area.height / 2 }
  const before = content.value!.getBoundingClientRect()
  const old = zoom.value
  manual.value = clampZoom(value)
  fitted.value = false
  await nextTick()
  const after = content.value!.getBoundingClientRect()
  s.scrollLeft += after.left + ((x - before.left) / old) * manual.value - x
  s.scrollTop += after.top + ((y - before.top) / old) * manual.value - y
}
/** To the next full 10%. */
const zoomIn = () => zoomTo(Math.floor(zoom.value * 10 + 1.001) / 10)
const zoomOut = () => zoomTo(Math.ceil(zoom.value * 10 - 1.001) / 10)
function onWheel(e: WheelEvent) {
  // Pinching on a trackpad arrives as a wheel with Ctrl.
  if (!e.ctrlKey && !e.metaKey) return
  e.preventDefault() // else the browser zooms the whole page
  const pixels = e.deltaMode === WheelEvent.DOM_DELTA_LINE ? e.deltaY * 16 : e.deltaY
  zoomTo(zoom.value * Math.exp(-Math.max(-50, Math.min(50, pixels)) * 0.005), { x: e.clientX, y: e.clientY })
}

const dragging = ref(false)
let pressed = false
const DRAG_FROM = 4 // pixels; less is a click
let from = { x: 0, y: 0, left: 0, top: 0 }
function onPointerDown(e: PointerEvent) {
  // Touch already moves the content without help.
  if (e.pointerType === 'touch' || e.button !== 0) return
  if ((e.target as HTMLElement).closest('[role=button], button, input, form')) return
  const s = el.value!
  from = { x: e.clientX, y: e.clientY, left: s.scrollLeft, top: s.scrollTop }
  pressed = true
}
function onPointerMove(e: PointerEvent) {
  if (!e.buttons) pressed = false // released outside
  if (!pressed) return
  if (!dragging.value) {
    if (Math.hypot(e.clientX - from.x, e.clientY - from.y) < DRAG_FROM) return
    el.value!.setPointerCapture(e.pointerId)
    dragging.value = true
  }
  el.value!.scrollLeft = from.left - (e.clientX - from.x)
  el.value!.scrollTop = from.top - (e.clientY - from.y)
}

const MARGIN = 4
const MIN_THUMB = 40
const moving = ref(false)
const thumbs = ref({ x: { size: 0, at: 0 }, y: { size: 0, at: 0 } })
let timer: ReturnType<typeof setTimeout> | undefined
function thumb(view: number, content: number, scrolled: number) {
  if (content <= view + 1) return { size: 0, at: 0 }
  const track = view - 2 * MARGIN
  const size = Math.max(MIN_THUMB, (track * view) / content)
  return { size, at: MARGIN + ((track - size) * scrolled) / (content - view) }
}
function onScroll() {
  const s = el.value!
  thumbs.value = {
    x: thumb(s.clientWidth, s.scrollWidth, s.scrollLeft),
    y: thumb(s.clientHeight, s.scrollHeight, s.scrollTop),
  }
  moving.value = true
  clearTimeout(timer)
  timer = setTimeout(() => (moving.value = false), 800)
}
onBeforeUnmount(() => clearTimeout(timer))
</script>

<template>
  <div class="pan">
    <div
      ref="el"
      class="scroller"
      :class="{ dragging }"
      @pointerdown="onPointerDown"
      @pointermove="onPointerMove"
      @pointerup="pressed = false"
      @lostpointercapture="dragging = pressed = false"
      @scroll="onScroll"
      @wheel="onWheel"
    >
      <div class="space" :style="space">
        <div ref="content" class="content" :style="{ transform: `scale(${zoom})` }"><slot /></div>
      </div>
    </div>
    <div v-if="thumbs.x.size" class="bar x" :class="{ moving }" :style="{ width: `${thumbs.x.size}px`, left: `${thumbs.x.at}px` }" />
    <div v-if="thumbs.y.size" class="bar y" :class="{ moving }" :style="{ height: `${thumbs.y.size}px`, top: `${thumbs.y.at}px` }" />
    <div class="zoom" role="group" aria-label="Zoom">
      <button title="Zoom out" aria-label="Zoom out" :disabled="zoom <= MIN_ZOOM" @click="zoomOut">−</button>
      <button class="percent" title="Back to 100%" @click="zoomTo(1)">{{ Math.round(zoom * 100) }}%</button>
      <button title="Zoom in" aria-label="Zoom in" :disabled="zoom >= MAX_ZOOM" @click="zoomIn">+</button>
      <button :class="{ chosen: fitted }" :aria-pressed="fitted" title="Show the whole diagram, also when the window changes" @click="fitted = true">Fit to screen</button>
    </div>
  </div>
</template>

<style scoped>
.pan { position: relative; display: flex; }
.scroller { display: flex; flex: 1; min-width: 0; overflow: auto; cursor: grab; user-select: none; scrollbar-width: none; }
.scroller::-webkit-scrollbar { display: none; }
.scroller.dragging { cursor: grabbing; }
.space { position: relative; flex-shrink: 0; margin: auto; }
.content { position: absolute; top: 0; left: 0; width: max-content; transform-origin: 0 0; }
/* Bottom left: the first columns are low, so nothing lies there. */
.zoom { position: absolute; left: 12px; bottom: 12px; display: flex; gap: 4px; }
.zoom button { min-width: 32px; padding: 4px 8px; font-size: 13px; background: var(--panel); }
.zoom .percent { min-width: 54px; font-variant-numeric: tabular-nums; }
.zoom .chosen { border-color: var(--accent); color: var(--accent); }
.bar { position: absolute; border-radius: 3px; background: #7c88a6; opacity: 0; transition: opacity 0.3s; pointer-events: none; }
.bar.moving { opacity: 0.8; transition-duration: 0.1s; }
.bar.x { bottom: 4px; height: 6px; }
.bar.y { right: 4px; width: 6px; }
</style>
