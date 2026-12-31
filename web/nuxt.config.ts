// Live page of the running stage. Rendered client-side; the Nitro server only proxies
// /api/platform/** to the commerce API, /api/simulator/** to the merchant
// simulator, and /api/control/** to live-control, so the
// browser never needs CORS. Override with NUXT_* env vars.
export default defineNuxtConfig({
  compatibilityDate: '2026-12-01',
  ssr: false,
  devtools: { enabled: false },
  css: ['~/assets/css/main.css'],
  app: {
    head: {
      title: 'Webhook Platform',
      meta: [{ name: 'viewport', content: 'width=device-width, initial-scale=1' }],
    },
  },
  runtimeConfig: {
    apiBase: 'http://localhost:18080',
    // Operator token of the commerce API (NUXT_API_TOKEN); server-side only.
    apiToken: '',
    simulatorBase: 'http://localhost:18090',
    // live-control, set by compose.control.yml.
    controlBase: '',
    public: {
      // Simulator base URL as the commerce API reaches it, used for new endpoint URLs.
      webhookTargetUrl: 'http://merchant-simulator:8090',
    },
  },
})
