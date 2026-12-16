import { expect, test } from '@playwright/test';
import { closePool, listPublicTables, query } from './helpers/db';

const CORE_TABLES = [
  'schema_migrations',
  'orders',
  'order_financials',
  'stellar_transactions',
  'treasury_reservations',
  'reserve_ledger_entries',
  'outbox_messages',
  'idempotency_records',
  'offramp_reconciliation_records',
  'deposit_scan_cursors',
];

test.describe('schema', () => {
  test.afterAll(async () => {
    await closePool();
  });

  test('versioned migrations created the core tables', async () => {
    const tables = await listPublicTables();

    expect(tables).toEqual(expect.arrayContaining(CORE_TABLES));
  });

  test('schema_migrations records applied versions', async () => {
    const result = await query<{ version: number; checksum: string }>(
      'SELECT version::int AS version, checksum FROM schema_migrations ORDER BY version',
    );

    expect(result.rows.length).toBeGreaterThan(0);
    expect(result.rows.every((row) => typeof row.version === 'number')).toBe(true);
  });

  test('orders expose the asset code used by quotes and settlements', async () => {
    const result = await query<{ column_name: string }>(
      `SELECT column_name
         FROM information_schema.columns
        WHERE table_schema = 'public'
          AND table_name = 'orders'
          AND column_name = 'asset_code'`,
    );

    expect(result.rows).toHaveLength(1);
  });

  test('automatic redemption roles and reserve ledger exist', async () => {
    const columns = await query<{ table_name: string; column_name: string }>(
      `SELECT table_name, column_name
         FROM information_schema.columns
        WHERE table_schema = 'public'
          AND (
            (table_name = 'orders' AND column_name IN ('delivery_redemption_account', 'delivery_reserve_account'))
            OR (table_name = 'stellar_transactions' AND column_name IN ('redemption_account', 'reserve_account'))
          )`,
    );
    expect(columns.rows.map((row) => `${row.table_name}.${row.column_name}`).sort()).toEqual([
      'orders.delivery_redemption_account',
      'orders.delivery_reserve_account',
      'stellar_transactions.redemption_account',
      'stellar_transactions.reserve_account',
    ]);
  });
});
