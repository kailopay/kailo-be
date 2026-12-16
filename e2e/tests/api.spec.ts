import { test, expect, request as playwrightRequest } from '@playwright/test';
import { query } from './helpers/db';

const baseURL = process.env.API_BASE_URL ?? 'http://localhost:8080';

test.describe('API money-path guardrails (real HTTP + DB assertions)', () => {
  test('unauthenticated onramp create is rejected and leaves no order rows', async () => {
    const before = await query<{ count: string }>('SELECT COUNT(*)::text AS count FROM orders');
    const ctx = await playwrightRequest.newContext({ baseURL });
    const res = await ctx.post('/v1/onramps', {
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
    const res = await ctx.post('/callbacks/payments/xendit', {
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
    const ready = await ctx.get('/readyz');
    expect([200, 503]).toContain(ready.status());
    const r = await ready.json();
    expect(['ready', 'not_ready']).toContain(r.status);
    await ctx.dispose();
  });
});

test.describe('SEP-24 and SEP-38 protocol contract (real HTTP)', () => {
  test('/sep24/info advertises the configured delivery asset with standard fee fields', async () => {
    const ctx = await playwrightRequest.newContext({ baseURL });
    const res = await ctx.get('/sep24/info');
    expect(res.status()).toBe(200);
    const info = await res.json();
    const deliveryCode = info.deposit.XLM ? 'XLM' : 'KXLM';
    const deposit = info.deposit[deliveryCode];
    expect(deposit.min_amount).toBe('0.1');
    expect(deposit.max_amount).toBe('1000');
    expect(deposit.fee_fixed).toBe(0);
    expect(deposit.fee_percent).toBe(0);
    expect(deposit.fee).toBeUndefined();
    if (deliveryCode === 'XLM') {
      expect(deposit.clawback_enabled).toBeUndefined();
      expect(deposit.auth_required).toBeUndefined();
    } else {
      expect(typeof deposit.clawback_enabled).toBe('boolean');
    }
    expect(info.withdraw.KXLM.min_amount).toBe('0.1');
    expect(info.withdraw.KXLM.max_amount).toBe('1000');
    await ctx.dispose();
  });

  test('unauthenticated interactive deposit is rejected and writes no session', async () => {
    const before = await query<{ count: string }>('SELECT COUNT(*)::text AS count FROM sep24_interactive_sessions');
    const ctx = await playwrightRequest.newContext({ baseURL });
    const res = await ctx.post('/sep24/transactions/deposit/interactive', {
      form: { asset_code: 'KXLM', amount: '1' },
    });
    expect(res.status()).toBe(401);
    const after = await query<{ count: string }>('SELECT COUNT(*)::text AS count FROM sep24_interactive_sessions');
    expect(after.rows[0].count).toBe(before.rows[0].count);
    await ctx.dispose();
  });

  test('federation resolves only documented demo names and is CORS-readable', async () => {
    const ctx = await playwrightRequest.newContext({ baseURL });
    const ok = await ctx.get('/federation?q=alice*kailopay');
    expect(ok.status()).toBe(200);
    expect(ok.headers()['access-control-allow-origin']).toBe('*');
    const body = await ok.json();
    expect(body.memo).toBe('fed-alice');
    expect(body.memo_type).toBe('text');
    const bad = await ctx.get('/federation?q=alice*evil.example');
    expect(bad.status()).toBe(404);
    await ctx.dispose();
  });

  test('/sep38/info lists IDR delivery methods and the delivered asset', async () => {
    const ctx = await playwrightRequest.newContext({ baseURL });
    const res = await ctx.get('/sep38/info');
    expect(res.status()).toBe(200);
    const info = await res.json();
    const idr = info.assets.find((asset: { asset: string }) => asset.asset === 'iso4217:IDR');
    expect(idr).toBeTruthy();
    expect(idr.sell_delivery_methods.map((m: { name: string }) => m.name)).toContain('xendit');
    expect(idr.buy_delivery_methods.map((m: { name: string }) => m.name)).toContain('sandbox_bank_transfer');
    const delivery = info.assets.find((asset: { asset: string }) => asset.asset !== 'iso4217:IDR');
    expect(delivery).toBeTruthy();
    expect(delivery.asset === 'stellar:native' || delivery.asset.startsWith('stellar:KXLM:')).toBe(true);
    await ctx.dispose();
  });
});

test.describe('SEP-10 client_domain', () => {
  test('rejects a malformed client_domain before signing a challenge', async () => {
    const ctx = await playwrightRequest.newContext({ baseURL });
    const account = 'GAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAWHF';
    for (const domain of ['localhost', '127.0.0.1', 'https://wallet.example.com']) {
      const res = await ctx.get(`/auth?account=${account}&client_domain=${encodeURIComponent(domain)}`);
      expect(res.status()).toBe(400);
    }
    await ctx.dispose();
  });
});
