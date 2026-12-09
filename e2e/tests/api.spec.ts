import { test, expect, request as playwrightRequest } from '@playwright/test';
import { query } from './helpers/db';

const baseURL = process.env.API_BASE_URL ?? 'http://localhost:8080';

test.describe('API money-path guardrails (real HTTP + DB assertions)', () => {
  test('unauthenticated onramp create is rejected and leaves no order rows', async () => {
    const before = await query<{ count: string }>('SELECT COUNT(*)::text AS count FROM orders');
    const ctx = await playwrightRequest.newContext({ baseURL });
    const res = await ctx.post('/v1/onramp/orders', {
      data: {
        fiat: { currency: 'IDR', amount_minor: '100000' },
        payment_method: 'XENDIT_HOSTED_CHECKOUT',
        stellar_destination: { account: 'GAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAWHF' },
      },
      headers: { 'content-type': 'application/json', 'Idempotency-Key': 'e2e-unauth-1' },
    });
    expect(res.status()).toBe(401);
    const after = await query<{ count: string }>('SELECT COUNT(*)::text AS count FROM orders');
    expect(after.rows[0].count).toBe(before.rows[0].count);
    await ctx.dispose();
  });

  test('malformed Xendit callback is rejected and no callback side effects are stored', async () => {
    const before = await query<{ count: string }>('SELECT COUNT(*)::text AS count FROM gateway_events');
    const ctx = await playwrightRequest.newContext({ baseURL });
    const res = await ctx.post('/v1/callbacks/xendit', {
      data: { event: 'unknown.event', data: {} },
      headers: { 'content-type': 'application/json', 'x-callback-token': 'wrong-token' },
    });
    // wrong token => 401 (auth failure) per ticket 12
    expect(res.status()).toBe(401);
    const after = await query<{ count: string }>('SELECT COUNT(*)::text AS count FROM gateway_events');
    expect(after.rows[0].count).toBe(before.rows[0].count);
    await ctx.dispose();
  });

  test('health and readyz expose expected shape', async () => {
    const ctx = await playwrightRequest.newContext({ baseURL });
    const health = await ctx.get('/health');
    expect(health.status()).toBe(200);
    const h = await health.json();
    expect(h.status).toBe('ok');
    expect(h.service).toBe('kailopay-api');
    expect(h.environment).toBe('sandbox');
    const ready = await ctx.get('/readyz');
    expect([200, 503]).toContain(ready.status());
    const r = await ready.json();
    expect(typeof r.ready).toBe('boolean');
    await ctx.dispose();
  });
});
