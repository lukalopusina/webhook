<script setup lang="ts">
// The page title with the current scenario below it; opens the list of scenarios.
const props = defineProps<{ stage: StageInfo; scenarios: Scenario[]; active?: string }>()
/** The chosen scenario; undefined for the normal state. */
const emit = defineEmits<{ choose: [scenario?: Scenario] }>()

const root = useTemplateRef<HTMLElement>('root')
const toggle = useTemplateRef<HTMLButtonElement>('toggle')
const open = ref(false)
const options = computed(() => [
  { id: undefined, title: 'Normal', scenario: undefined },
  ...props.scenarios.map((s) => ({ id: s.id, title: s.title, scenario: s })),
])
const current = computed(() => options.value.find((o) => o.id === props.active)?.title ?? 'Normal')

function choose(scenario?: Scenario) {
  close()
  emit('choose', scenario)
}
function close() {
  open.value = false
  toggle.value?.focus()
}
function onPointerDown(e: PointerEvent) {
  if (!root.value?.contains(e.target as Node)) open.value = false
}
function onFocusOut(e: FocusEvent) {
  if (e.relatedTarget && !root.value?.contains(e.relatedTarget as Node)) open.value = false
}
onMounted(() => document.addEventListener('pointerdown', onPointerDown))
onBeforeUnmount(() => document.removeEventListener('pointerdown', onPointerDown))
</script>

<template>
  <div ref="root" class="scenario-menu" @focusout="onFocusOut" @keydown.esc="close">
    <h1>
      <button ref="toggle" class="toggle" :aria-expanded="open" :aria-label="`Live system, scenario: ${current}`" @click="open = !open">
        <span class="title">Live system <span class="stage">stage {{ stage.number }}</span></span>
        <span class="current" :class="{ running: active }">{{ current }} <span class="arrow" aria-hidden="true">▾</span></span>
      </button>
    </h1>
    <div v-if="open" class="list" role="group" aria-label="Scenarios">
      <div class="about">
        <strong>Stage {{ stage.number }}: {{ stage.title }}</strong>
        <p>{{ stage.text }}</p>
        <p class="muted">Another stage: <code>make live STAGE=…</code> (<code>make stages</code> lists them).</p>
      </div>
      <button v-for="o in options" :key="o.title" :class="{ chosen: o.id === active }" :aria-pressed="o.id === active" @click="choose(o.scenario)">
        <span class="mark" aria-hidden="true">{{ o.id === active ? '✓' : '' }}</span>{{ o.title }}
      </button>
    </div>
  </div>
</template>

<style scoped>
.scenario-menu { position: relative; }
h1 { margin: 0; font-size: inherit; line-height: 1.3; }
.toggle { display: flex; flex-direction: column; align-items: flex-start; min-width: 130px; padding: 4px 10px; text-align: left; }
.title { font-size: 16px; font-weight: 700; }
.stage { font-size: 13px; font-weight: 400; color: var(--muted); }
.about { width: 360px; padding: 6px 10px 10px; margin-bottom: 4px; font-size: 13px; border-bottom: 1px solid var(--border); }
.about p { margin: 6px 0 0; }
.current { font-size: 13px; font-weight: 400; color: var(--muted); }
.current.running { color: var(--accent); }
.arrow { font-size: 20px; line-height: 0; vertical-align: -2px; }
.list {
  position: absolute;
  z-index: 20;
  top: calc(100% + 6px);
  left: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 190px;
  padding: 6px;
  background: var(--panel);
  border: 1px solid #465069;
  border-radius: var(--radius);
  box-shadow: 0 10px 34px rgb(0 0 0 / 55%);
}
.list button { padding: 6px 10px; text-align: left; background: none; border-color: transparent; }
.list button:hover { background: var(--panel-2); }
.list .chosen { color: var(--accent); }
.mark { display: inline-block; width: 18px; }
</style>
