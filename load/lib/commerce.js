// Commerce API workload shared by all scenarios. One iteration is one order
// flow: create an order, then pay it, i.e. two business events and two
// webhook hand-offs per subscribed endpoint.
import http from 'k6/http';
import exec from 'k6/execution';
import { check, fail } from 'k6';
import { Counter } from 'k6/metrics';

export const API = __ENV.API_URL || 'http://localhost:18080';
// Operator token: used only in setup() to list the merchants and issue each
// one a fresh API key; the order flows use the merchant's own key.
const OPERATOR = { Authorization: `Bearer ${__ENV.API_TOKEN || ''}` };

// Requests that committed the order but could not hand its event to the
// pipeline (sync: delivery could not be recorded; async: publish failed).
const handoffFailed = new Counter('webhook_handoff_failed');

// Tags every metric of a run, so runs of different stages can be compared
// side by side in Grafana.
export function runTags() {
  return {
    stage: __ENV.STAGE || 'unknown',
    pipeline_mode: __ENV.PIPELINE_MODE || 'unknown',
  };
}

// Merchants to drive, optionally limited by MERCHANTS=<id or name>,... .
// Call from setup(); fails the run when nothing is seeded.
export function loadMerchants() {
  const res = http.get(`${API}/v1/merchants`, { headers: OPERATOR, tags: { name: 'list merchants' } });
  if (res.status !== 200) {
    fail(`GET /v1/merchants returned ${res.status}; is the stack up (make up) and API_TOKEN set?`);
  }
  let merchants = res.json('data').map((m) => ({ id: m.id, name: m.name }));
  const only = (__ENV.MERCHANTS || '').split(',').map((s) => s.trim()).filter(Boolean);
  if (only.length) {
    merchants = merchants.filter((m) => only.includes(m.id) || only.includes(m.name));
  }
  if (!merchants.length) {
    fail('no merchants to drive; run make seed (or check MERCHANTS)');
  }
  return merchants.map((m) => {
    const key = http.post(`${API}/v1/merchants/${m.id}/api-key`, null, { headers: OPERATOR, tags: { name: 'issue api key' } });
    if (key.status !== 201) {
      fail(`POST /v1/merchants/${m.id}/api-key returned ${key.status}`);
    }
    return { ...m, auth: `Bearer ${key.json('api_key')}` };
  });
}

// orderFlow spreads iterations evenly over the merchants (round robin), so
// every receiver profile gets the same share of the load.
export function orderFlow(merchants) {
  const m = merchants[exec.scenario.iterationInTest % merchants.length];
  const tags = { merchant: m.name };
  const headers = { Authorization: m.auth };

  const created = http.post(
    `${API}/v1/merchants/${m.id}/orders`,
    JSON.stringify({ amount_cents: 1000 + Math.floor(Math.random() * 9000), currency: 'EUR' }),
    { headers: { ...headers, 'Content-Type': 'application/json' }, tags: { ...tags, name: 'create order' } },
  );
  if (!accepted(created, 201, tags)) {
    return;
  }
  const paid = http.post(`${API}/v1/merchants/${m.id}/orders/${created.json('order.id')}/pay`, null, {
    headers,
    tags: { ...tags, name: 'pay order' },
  });
  accepted(paid, 200, tags);
}

function accepted(res, status, tags) {
  const ok = check(res, { [`status is ${status}`]: (r) => r.status === status }, tags);
  if (ok && res.json('webhooks.status') === 'failed') {
    handoffFailed.add(1, tags);
  }
  return ok;
}
