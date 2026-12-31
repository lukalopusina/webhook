import type { FetchError } from 'ofetch'

/** Commerce API, proxied by the Nuxt server. */
export const platformApi = $fetch.create({ baseURL: '/api/platform' })

/** Merchant simulator, proxied by the Nuxt server. */
export const simulatorApi = $fetch.create({ baseURL: '/api/simulator' })

export const PROFILES = ['healthy', 'slow', 'unstable', 'down', 'timeout', 'rate-limited'] as const

export function errorMessage(e: unknown): string {
  const err = e as FetchError<{ error?: { message?: string } }>
  return err?.data?.error?.message ?? err?.message ?? String(e)
}
