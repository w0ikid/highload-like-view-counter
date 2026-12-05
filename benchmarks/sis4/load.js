// SIS4 load test, run inside the cluster as a Job (k6 talks to the api
// Service, so every pod behind it receives traffic).
// Mix: 80% GET /v1/counters (feed of 20 posts), 20% POST /v1/views (20 events).
// Arrival-rate executor: k6 keeps the offered RPS even when the service
// slows down, so saturation shows up as latency/errors, not lower load.
import http from 'k6/http';
import { check } from 'k6';

const BASE = __ENV.BASE || 'http://api.counters.svc.cluster.local:8080';
const PEAK = Number(__ENV.PEAK || 1500);
const USERS = Number(__ENV.USERS || 20);
const FEEDS = Number(__ENV.FEEDS || 10);
const POSTS = Number(__ENV.POSTS || 10000);

export const options = {
  discardResponseBodies: true,
  scenarios: {
    ramp: {
      executor: 'ramping-arrival-rate',
      startRate: 50, timeUnit: '1s',
      preAllocatedVUs: 200, maxVUs: 1500,
      stages: [
        { target: PEAK / 4, duration: '1m' },
        { target: PEAK / 2, duration: '1m' },
        { target: PEAK, duration: '2m' },
        { target: PEAK, duration: '2m' },
        { target: 50, duration: '1m' },
      ],
    },
  },
  summaryTrendStats: ['avg', 'med', 'p(95)', 'p(99)', 'max'],
  thresholds: {
    'http_req_duration{op:read}': ['p(99)>=0'],
    'http_req_duration{op:views}': ['p(99)>=0'],
    'http_req_failed{op:read}': ['rate>=0'],
    'http_req_failed{op:views}': ['rate>=0'],
  },
};

const rnd = (n) => Math.floor(Math.random() * n);

export default function () {
  const user = String(rnd(USERS) + 1);
  const params = { headers: { 'X-User-ID': user, 'Content-Type': 'application/json' } };
  if (Math.random() < 0.8) {
    const start = rnd(FEEDS) * 20 + 1;
    const ids = Array.from({ length: 20 }, (_, i) => start + i).join(',');
    const res = http.get(`${BASE}/v1/counters?postIds=${ids}`, Object.assign({ tags: { op: 'read' } }, params));
    check(res, { 'read 200': (r) => r.status === 200 });
  } else {
    const events = Array.from({ length: 20 }, () => ({
      postId: String(rnd(POSTS) + 1),
      viewerId: String(rnd(1e12) + 1),
    }));
    const res = http.post(`${BASE}/v1/views`, JSON.stringify({ events }), Object.assign({ tags: { op: 'views' } }, params));
    check(res, { 'views 202': (r) => r.status === 202 });
  }
}
