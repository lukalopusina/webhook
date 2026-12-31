// Noisy-neighbour workload for the tenant-isolation experiment (RQ5): the
// healthy merchants share RATE order flows per second, round robin, while
// the NOISY merchant gets its own NOISY_RATE. Whether the noisy merchant is
// slow, down, or just high-volume is set on its simulator receiver.
//
//   NOISY       noisy merchant (id or name), required
//   MERCHANTS   limits the merchants used (must include NOISY); the rest are healthy
//   RATE        healthy order flows/s in total (default 10)
//   NOISY_RATE  noisy order flows/s (default 20)
//   DURATION    (default 1m)
import { fail } from 'k6';
import { loadMerchants, orderFlow, runTags } from '../lib/commerce.js';

const rate = Number(__ENV.RATE || 10);
const noisyRate = Number(__ENV.NOISY_RATE || 20);
const duration = __ENV.DURATION || '1m';

function arrival(r, exec) {
  return {
    executor: 'constant-arrival-rate',
    rate: r,
    timeUnit: '1s',
    duration,
    preAllocatedVUs: Math.max(10, r * 2),
    maxVUs: Math.max(50, r * 20),
    exec,
  };
}

export const options = {
  tags: runTags(),
  scenarios: {
    healthy: arrival(rate, 'healthy'),
    noisy: arrival(noisyRate, 'noisy'),
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    'http_req_duration{scenario:healthy}': ['p(99)<60000'],
    'http_req_duration{scenario:noisy}': ['p(99)<60000'],
  },
};

export function setup() {
  const noisyName = __ENV.NOISY;
  if (!noisyName) {
    fail('set NOISY to the noisy merchant (id or name)');
  }
  const all = loadMerchants();
  const noisy = all.filter((m) => m.id === noisyName || m.name === noisyName);
  if (noisy.length !== 1) {
    fail(`NOISY=${noisyName} matches ${noisy.length} merchants`);
  }
  const healthy = all.filter((m) => m.id !== noisy[0].id);
  if (!healthy.length) {
    fail('no healthy merchants left besides the noisy one');
  }
  return { healthy, noisy };
}

export function healthy(data) {
  orderFlow(data.healthy);
}

export function noisy(data) {
  orderFlow(data.noisy);
}
