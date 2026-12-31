<script setup lang="ts">
// Large window above the diagram. Esc, Close, and a press outside close it.
defineProps<{ title: string }>()
const emit = defineEmits<{ close: [] }>()

const dialog = useTemplateRef<HTMLDialogElement>('dialog')
onMounted(() => dialog.value!.showModal())
</script>

<template>
  <Teleport to="body">
    <dialog ref="dialog" class="live-dialog" :aria-label="title" @close="emit('close')" @pointerdown.self="dialog?.close()">
      <div class="content">
        <header>
          <h2>{{ title }}</h2>
          <slot name="header" />
          <span class="spacer" />
          <slot name="actions" />
          <button class="small" @click="dialog?.close()">Close</button>
        </header>
        <slot />
      </div>
    </dialog>
  </Teleport>
</template>

<style scoped>
.live-dialog {
  width: 96vw;
  max-width: none;
  height: 90vh;
  max-height: none;
  padding: 0;
  color: var(--text);
  background: var(--panel);
  border: 1px solid #465069;
  border-radius: var(--radius);
}
.live-dialog::backdrop { background: rgb(0 0 0 / 60%); }
.content { display: flex; flex-direction: column; height: 100%; }
header { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 14px; padding: 12px 16px; border-bottom: 1px solid var(--border); }
h2 { margin: 0; }
</style>
