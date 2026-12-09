import { expect, test } from '@playwright/test';
import { closePool, query } from './helpers/db';

test.describe('local stack smoke', () => {
  test.afterAll(async () => {
    await closePool();
  });

  test('the API reports healthy', async ({ request }) => {
    const response = await request.get('/health');

    expect(response.status()).toBe(200);
    expect(await response.json()).toEqual({ status: 'ok' });
  });

  test('the API reports ready', async ({ request }) => {
    const response = await request.get('/readyz');

    expect(response.status()).toBe(200);
    expect(await response.json()).toEqual({ status: 'ready' });
  });

  test('PostgreSQL is reachable from the suite', async () => {
    const result = await query<{ ok: number }>('SELECT 1::int AS ok');

    expect(result.rows[0]?.ok).toBe(1);
  });
});
