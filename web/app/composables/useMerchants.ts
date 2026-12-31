import type { List, Merchant } from '~/types/api'

const merchants = shallowRef<Merchant[]>([])
async function load() {
  merchants.value = (await platformApi<List<Merchant>>('/v1/merchants')).data
}

/** All merchants of the platform, also those that the diagram does not show. */
export const useMerchants = () => ({ merchants, load })
