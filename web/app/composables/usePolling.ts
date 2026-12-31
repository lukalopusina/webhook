/** Calls fn every intervalMs while `enabled` is true and the component is mounted. */
export function usePolling(fn: () => unknown, intervalMs: number, enabled: Readonly<Ref<boolean>> = ref(true)) {
  let timer: ReturnType<typeof setInterval> | undefined
  const stop = () => {
    if (timer) clearInterval(timer)
    timer = undefined
  }
  const start = () => {
    stop()
    if (enabled.value) timer = setInterval(fn, intervalMs)
  }
  onMounted(start)
  onBeforeUnmount(stop)
  watch(enabled, start)
}
