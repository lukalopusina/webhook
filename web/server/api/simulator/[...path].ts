export default defineEventHandler((event) => {
  const { simulatorBase } = useRuntimeConfig(event)
  const path = getRouterParam(event, 'path') ?? ''
  return proxyRequest(event, `${simulatorBase}/${path}${getRequestURL(event).search}`)
})
