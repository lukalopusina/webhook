/** The newest `limit` records of the chosen tab. The caller decides when to refresh. */
export function useSamples(tabs: () => SampleTab[], limit: number, start = 0) {
  const index = ref(start)
  const tab = computed(() => tabs()[index.value] ?? tabs()[0]!)
  const view = computed(() => SAMPLES[tab.value.kind])
  const rows = shallowRef<SampleRow[] | null>(null)
  const problem = ref('')
  const merchant = ref(tab.value.merchant ?? '')
  const status = ref('')

  // Every change of tab or filter makes the answers still on their way useless.
  let version = 0
  let loading = -1
  async function refresh() {
    const asked = version
    if (loading === asked) return
    loading = asked
    try {
      const list = await getSamples(tab.value.kind, limit, {
        merchant: view.value.byMerchant ? merchant.value : undefined,
        status: status.value,
      })
      if (version !== asked) return
      rows.value = list
      problem.value = ''
    } catch (e) {
      if (version === asked) problem.value = errorMessage(e)
    } finally {
      if (loading === asked) loading = -1
    }
  }
  function reset() {
    version++
    rows.value = null
    problem.value = ''
  }
  function choose(i: number) {
    index.value = i
    status.value = ''
    reset()
  }
  return { index, tab, view, rows, problem, merchant, status, choose, reset, refresh }
}
