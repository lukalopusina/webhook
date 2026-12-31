<script setup lang="ts">
// Menu next to an item of the diagram. It is placed in <body>, because the
// scrolling diagram would cut it off.
const props = defineProps<{ anchor: Pick<Element, 'getBoundingClientRect'>; label: string; focus: boolean; wide?: boolean }>()
const emit = defineEmits<{ enter: []; leave: []; close: [] }>()

const el = useTemplateRef<HTMLElement>('el')
const position = ref({ left: '0px', top: '0px' })
const EDGE = 8

function place() {
  if (!el.value) return
  const a = props.anchor.getBoundingClientRect()
  const { offsetWidth: w, offsetHeight: h } = el.value
  const right = a.right + EDGE
  const left = right + w > window.innerWidth - EDGE ? a.left - EDGE - w : right
  position.value = {
    left: `${Math.max(EDGE, left)}px`,
    top: `${Math.max(EDGE, Math.min(a.top, window.innerHeight - h - EDGE))}px`,
  }
}

// A slider can be dragged beyond the menu; that must not close it.
let held = false
let inside = false
function onEnter() {
  inside = true
  emit('enter')
}
function onLeave() {
  inside = false
  if (!held) emit('leave')
}
function onPointerUp() {
  if (held && !inside) emit('leave')
  held = false
}
function onScroll(e: Event) {
  if (!el.value?.contains(e.target as Node)) emit('close')
}
function onFocusOut(e: FocusEvent) {
  if (e.relatedTarget && !el.value?.contains(e.relatedTarget as Node)) emit('close')
}

let observer: ResizeObserver | undefined
onMounted(() => {
  place()
  observer = new ResizeObserver(place)
  observer.observe(el.value!)
  window.addEventListener('resize', place)
  window.addEventListener('scroll', onScroll, true)
  window.addEventListener('pointerup', onPointerUp)
  if (props.focus) nextTick(() => el.value?.querySelector<HTMLElement>('button:not(:disabled), input')?.focus())
})
onBeforeUnmount(() => {
  observer?.disconnect()
  window.removeEventListener('resize', place)
  window.removeEventListener('scroll', onScroll, true)
  window.removeEventListener('pointerup', onPointerUp)
})
watch(() => props.anchor, () => nextTick(place))
</script>

<template>
  <Teleport to="body">
    <div
      ref="el"
      class="menu"
      :class="{ wide }"
      role="dialog"
      :aria-label="label"
      :style="position"
      @pointerenter="onEnter"
      @pointerleave="onLeave"
      @pointerdown="held = true"
      @focusout="onFocusOut"
      @keydown.esc="$emit('close')"
    >
      <slot />
    </div>
  </Teleport>
</template>

<style scoped>
.menu {
  position: fixed;
  z-index: 30;
  width: 290px;
  max-width: calc(100vw - 16px);
  max-height: calc(100vh - 16px);
  overflow-y: auto;
  padding: 12px 14px;
  display: flex;
  flex-direction: column;
  gap: 10px;
  font-size: 13px;
  background: var(--panel);
  border: 1px solid #465069;
  border-radius: var(--radius);
  box-shadow: 0 10px 34px rgb(0 0 0 / 55%);
}
.wide { width: 510px; }
</style>
