import { expect, test, request as playwrightRequest } from '@playwright/test';

const baseURL = process.env.API_BASE_URL ?? 'http://localhost:8080';

// This suite asserts the wallet-facing contract for the configured delivery
// asset. Run it against an API configured with ONRAMP_DELIVERY_ASSET=native_xlm
// to prove the automatic-redemption contract on Stellar testnet.
test.describe('automatic redemption protocol contract', () => {
  test('SEP-24 and SEP-38 agree on the configured delivery asset', async () => {
    const ctx = await playwrightRequest.newContext({ baseURL });
    const sep24 = await ctx.get('/sep24/info');
    expect(sep24.status()).toBe(200);
    const info = await sep24.json();
    const deliveryCode = info.deposit.XLM ? 'XLM' : 'KXLM';

    const sep38 = await ctx.get('/sep38/info');
    expect(sep38.status()).toBe(200);
    const assets = (await sep38.json()).assets as Array<{ asset: string }>;
    const deliveryAsset = deliveryCode === 'XLM' ? 'stellar:native' : assets.find((entry) => entry.asset.startsWith('stellar:KXLM:') )?.asset;
    expect(deliveryAsset).toBeTruthy();
    expect(assets.some((entry) => entry.asset === deliveryAsset)).toBe(true);

    if (deliveryCode === 'XLM') {
      // The buyer must not be asked for an issued-asset trustline in native mode.
      expect(info.deposit.XLM.auth_required).toBeUndefined();
      expect(info.deposit.XLM.clawback_enabled).toBeUndefined();
    } else {
      expect(info.deposit.KXLM.clawback_enabled).toBe(true);
    }
    await ctx.dispose();
  });

  test('native SEP-38 quotes describe the delivered asset without a KXLM issuer', async () => {
    const ctx = await playwrightRequest.newContext({ baseURL });
    const info = await (await ctx.get('/sep24/info')).json();
    if (!info.deposit.XLM) {
      test.skip(true, 'API is configured for KXLM delivery');
    }
    const price = await ctx.get('/sep38/price', {
      params: { sell_asset: 'iso4217:IDR', buy_asset: 'stellar:native', sell_amount: '100000' },
    });
    if (price.status() === 503) {
      test.skip(true, 'Live market data is unavailable in this environment');
    }
    expect(price.status()).toBe(200);
    const body = await price.json();
    expect(body.sell_asset).toBe('iso4217:IDR');
    expect(body.buy_asset).toBe('stellar:native');
    expect(body.buy_amount).toMatch(/^\d+(\.\d+)?$/);
    await ctx.dispose();
  });

  test('operator reserve reconciliation is not publicly readable', async () => {
    const ctx = await playwrightRequest.newContext({ baseURL });
    const res = await ctx.get('/v1/ops/reserve/reconciliation');
    expect([401, 404]).toContain(res.status());
    await ctx.dispose();
  });

  test('operator reserve reconciliation reports the 1:1 invariant when configured', async () => {
    const token = process.env.E2E_OPS_TOKEN;
    if (!token) {
      test.skip(true, 'E2E_OPS_TOKEN is not set');
    }
    const ctx = await playwrightRequest.newContext({
      baseURL,
      extraHTTPHeaders: { Authorization: `Bearer ${token}` },
    });
    const res = await ctx.get('/v1/ops/reserve/reconciliation');
    expect(res.status()).toBe(200);
    const body = await res.json();
    expect(typeof body.reserve_balance_stroops).toBe('number');
    expect(typeof body.pending_deliveries_stroops).toBe('number');
    expect(typeof body.outstanding_obligations_stroops).toBe('number');
    expect(typeof body.invariant_holds).toBe('boolean');
    expect(Array.isArray(body.entries)).toBe(true);
    await ctx.dispose();
  });
});
