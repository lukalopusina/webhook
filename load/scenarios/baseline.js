// Constant arrival rate: RATE order flows per second for DURATION, whatever
// the response times. If the API slows down, k6 starts more virtual users
// (up to MAX_VUS) instead of lowering the rate; flows it cannot start count
// as dropped_iterations. This makes stages comparable at the same offered load.
//
//   make load SCENARIO=baseline RATE=10 DURATION=1m
import { loadMerchants, orderFlow, runTags } from '../lib/commerce.js';

const rate = Number(__ENV.RATE || 10);

export const options = {
  scenarios: {
    orders: {
      executor: 'constant-arrival-rate',
      rate,
      timeUnit: '1s',
      duration: __ENV.DURATION || '1m',
      // Starting VUs mid-run is slow enough to drop iterations, so runs with
      // slow responses (PRE_VUS ~ rate x response time) start them up front.
      preAllocatedVUs: Number(__ENV.PRE_VUS || Math.max(10, rate * 2)),
      maxVUs: Number(__ENV.MAX_VUS || Math.max(50, rate * 20)),
    },
  },
  tags: runTags(),
  summaryTrendStats: ['avg', 'min', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
  thresholds: {
    http_req_failed: ['rate<0.01'],
    checks: ['rate>0.99'],
    // k6 only reports per-tag sub-metrics that have a threshold; these
    // limits are loose on purpose and exist to get the numbers in the summary.
    'http_req_duration{name:create order}': ['p(99)<60000'],
    'http_req_duration{name:pay order}': ['p(99)<60000'],
  },
};

export function setup() {
  return { merchants: loadMerchants() };
}

export default function (data) {
  orderFlow(data.merchants);
}
