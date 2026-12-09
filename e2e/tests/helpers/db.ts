import { Pool, type QueryResult, type QueryResultRow } from 'pg';

let pool: Pool | undefined;

export function databaseDSN(): string {
  const dsn = process.env.DATABASE_DSN;
  if (!dsn) {
    throw new Error(
      'DATABASE_DSN is required. Copy e2e/.env.example to e2e/.env and point it at a disposable database such as kailopay_e2e.',
    );
  }
  return dsn;
}

export function databaseName(dsn = databaseDSN()): string {
  try {
    const url = new URL(dsn);
    return decodeURIComponent(url.pathname.replace(/^\//, ''));
  } catch {
    throw new Error('DATABASE_DSN must be a valid postgres:// connection string.');
  }
}

export function assertSafeDatabase(dsn = databaseDSN()): string {
  const name = databaseName(dsn);
  if (!/(e2e|test)/i.test(name)) {
    throw new Error(
      `Refusing to run against database "${name}". The e2e suite only touches a disposable database whose name contains "e2e" or "test".`,
    );
  }
  return name;
}

export function getPool(): Pool {
  if (!pool) {
    assertSafeDatabase();
    pool = new Pool({ connectionString: databaseDSN(), max: 4 });
  }
  return pool;
}

export async function query<T extends QueryResultRow = QueryResultRow>(
  text: string,
  values: unknown[] = [],
): Promise<QueryResult<T>> {
  return getPool().query<T>(text, values);
}

export async function listPublicTables(): Promise<string[]> {
  const result = await query<{ table_name: string }>(
    `SELECT table_name
       FROM information_schema.tables
      WHERE table_schema = 'public'
        AND table_type = 'BASE TABLE'
      ORDER BY table_name`,
  );
  return result.rows.map((row) => row.table_name);
}

export async function resetOperationalData(): Promise<void> {
  assertSafeDatabase();
  const tables = (await listPublicTables()).filter((name) => name !== 'schema_migrations');
  if (tables.length === 0) {
    return;
  }
  const quoted = tables.map((name) => `"${name.replace(/"/g, '""')}"`).join(', ');
  await query(`TRUNCATE TABLE ${quoted} RESTART IDENTITY CASCADE`);
}

export type WaitOptions = {
  timeoutMs?: number;
  intervalMs?: number;
  description?: string;
};

export async function waitFor<T>(
  probe: () => Promise<T | undefined | null | false>,
  options: WaitOptions = {},
): Promise<T> {
  const timeoutMs = options.timeoutMs ?? 15_000;
  const intervalMs = options.intervalMs ?? 250;
  const deadline = Date.now() + timeoutMs;
  let lastError: unknown;

  while (Date.now() < deadline) {
    try {
      const value = await probe();
      if (value) {
        return value as T;
      }
    } catch (error) {
      lastError = error;
    }
    await new Promise((resolve) => setTimeout(resolve, intervalMs));
  }

  const description = options.description ? `: ${options.description}` : '';
  const reason = lastError instanceof Error ? ` (last error: ${lastError.message})` : '';
  throw new Error(`Timed out after ${timeoutMs}ms waiting for condition${description}${reason}`);
}

export async function closePool(): Promise<void> {
  if (!pool) {
    return;
  }
  const current = pool;
  pool = undefined;
  await current.end();
}
