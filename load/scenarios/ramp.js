// Ramping arrival rate: from 1 to RATE order flows per second over DURATION,
// then hold RATE for HOLD. Used to find where latency or errors start to
// climb (the saturation point) for a stage.
//
//   make load SCENARIO=ramp RATE=100 DURATION=3m HOLD=1m
import { loadMerchants, orderFlow, runTags } from '../lib/commerce.js';

const rate = Number(__ENV.RATE || 50);

export const options = {
  scenarios: {
    orders: {
      executor: 'ramping-arrival-rate',
      startRate: 1,
      timeUnit: '1s',
      stages: [
        { target: rate, duration: __ENV.DURATION || '2m' },
        { target: rate, duration: __ENV.HOLD || '30s' },
      ],
      preAllocatedVUs: Math.max(10, rate),
      maxVUs: Number(__ENV.MAX_VUS || Math.max(50, rate * 20)),
    },
  },
  tags: runTags(),
  summaryTrendStats: ['avg', 'min', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
  // Loose limits so the summary reports latency per request type.
  thresholds: {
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
