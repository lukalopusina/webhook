import type { PlatformConfig } from '~/types/api'

/** API configuration (pipeline mode, event types, order actions), fetched once. */
export function usePlatformConfig() {
  return useAsyncData('platform-config', () => platformApi<PlatformConfig>('/v1/config'), {
    getCachedData: (key, nuxtApp) => nuxtApp.payload.data[key] ?? nuxtApp.static.data[key],
  })
}
