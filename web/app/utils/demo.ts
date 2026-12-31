import type { Endpoint, List, Merchant } from '~/types/api'

/** Same demo set as `make seed`: one merchant per receiver profile. */
export const DEMO_MERCHANTS = [
  { name: 'Acme Outdoor', profile: 'healthy' },
  { name: 'Legacy Furniture', profile: 'slow' },
  { name: 'Flaky Gadgets', profile: 'unstable' },
  { name: 'Offline Books', profile: 'down' },
] as const

/**
 * Creates an endpoint that points at a simulator receiver and configures the
 * receiver with the profile and the endpoint's signing secret, so it can
 * verify signatures.
 */
export async function createSimulatedEndpoint(opts: {
  merchantId: string
  receiver: string
  profile: string
  eventTypes: string[]
  targetUrl: string
}): Promise<Endpoint> {
  const ep = await platformApi<Endpoint>(`/v1/merchants/${opts.merchantId}/endpoints`, {
    method: 'POST',
    body: {
      url: `${opts.targetUrl}/hooks/${opts.receiver}`,
      description: `${opts.profile} receiver (simulator)`,
      event_types: opts.eventTypes,
    },
  })
  await simulatorApi(`/control/receivers/${opts.receiver}`, {
    method: 'PUT',
    body: { profile: opts.profile, secret: ep.secret },
  })
  return ep
}

/** Creates the demo merchants that do not exist yet. */
export async function seedDemo(eventTypes: string[], targetUrl: string) {
  const existing = await platformApi<List<Merchant>>('/v1/merchants')
  const names = new Set(existing.data.map((m) => m.name))
  for (const d of DEMO_MERCHANTS) {
    if (names.has(d.name)) continue
    const m = await platformApi<Merchant>('/v1/merchants', { method: 'POST', body: { name: d.name } })
    await createSimulatedEndpoint({
      merchantId: m.id,
      receiver: slugify(d.name),
      profile: d.profile,
      eventTypes,
      targetUrl,
    })
  }
}
