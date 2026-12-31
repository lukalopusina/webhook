export default defineEventHandler((event) => {
  const { controlBase } = useRuntimeConfig(event)
  if (!controlBase) {
    throw createError({ statusCode: 503, statusMessage: 'The live system is not running' })
  }
  const path = getRouterParam(event, 'path') ?? ''
  return proxyRequest(event, `${controlBase}/${path}${getRequestURL(event).search}`)
})
