// The operator token is added here, on the server, so it never reaches the browser.
export default defineEventHandler((event) => {
  const { apiBase, apiToken } = useRuntimeConfig(event)
  const path = getRouterParam(event, 'path') ?? ''
  return proxyRequest(event, `${apiBase}/${path}${getRequestURL(event).search}`, {
    headers: { Authorization: `Bearer ${apiToken}` },
  })
})
