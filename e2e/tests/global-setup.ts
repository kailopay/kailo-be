import 'dotenv/config';
import { request } from '@playwright/test';
import {
  assertSafeDatabase,
  closePool,
  databaseDSN,
  listPublicTables,
  query,
} from './helpers/db';

const REQUIRED_TABLES = [
  'schema_migrations',
  'orders',
  'stellar_transactions',
  'treasury_reservations',
  'outbox_messages',
];

export default async function globalSetup(): Promise<void> {
  assertSafeDatabase(databaseDSN());

  try {
    await query('SELECT 1');
  } catch (error) {
    const reason = error instanceof Error ? error.message : String(error);
    throw new Error(
      `Cannot reach PostgreSQL at DATABASE_DSN: ${reason}. Start it with "docker compose up -d postgres" from kailo-be.`,
    );
  }

  const tables = await listPublicTables();
  const missing = REQUIRED_TABLES.filter((table) => !tables.includes(table));
  if (missing.length > 0) {
    throw new Error(
      `Database is missing required tables: ${missing.join(', ')}. Apply versioned migrations with "go run ./cmd/migrate" from kailo-be using the same DATABASE_DSN.`,
    );
  }

  if (process.env.SKIP_API_CHECK !== '1') {
    const baseURL = process.env.API_BASE_URL ?? 'http://localhost:8080';
    const context = await request.newContext({ baseURL, timeout: 5_000 });
    try {
      const response = await context.get('/health');
      if (!response.ok()) {
        throw new Error(`API health check returned HTTP ${response.status()} at ${baseURL}/health.`);
      }
    } catch (error) {
      if (error instanceof Error && error.message.startsWith('API health check')) {
        throw error;
      }
      throw new Error(
        `Cannot reach the API at ${baseURL}. Start it with "go run ./cmd/api" from kailo-be, or set API_BASE_URL. Set SKIP_API_CHECK=1 to skip (DB-only tests).`,
      );
    } finally {
      await context.dispose();
    }
  }
  await closePool();
}
