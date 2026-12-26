import { expect, test } from '@playwright/test';

test.describe('API documentation', () => {
  test('Swagger UI renders the sandbox banner and API title', async ({ page }) => {
    await page.goto('/docs/');

    await expect(page).toHaveTitle('KailoPay sandbox anchor API');
    await expect(
      page.getByText('Sandbox/testnet only. Complete approved Persona KYC before creating API'),
    ).toBeVisible();
    await expect(page.locator('#swagger-ui')).toBeVisible();
    await expect(page.getByRole('heading', { name: /KailoPay Backend API/ })).toBeVisible({
      timeout: 20_000,
    });
  });
});
