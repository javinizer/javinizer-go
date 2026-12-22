import { expect, test } from '@playwright/test';
import { BACKEND_BASE, loginAgainstRealBackend } from '../helpers';

const TEST_PREFIX = 'E2E-Actress-';

test.describe('/actresses: real CRUD UI against the e2emock backend', () => {
	test.afterEach(async ({ request }) => {
		const r = await request.get(`${BACKEND_BASE}/api/v1/actresses?limit=1000`);
		expect(r.ok()).toBeTruthy();
		const list =
			((await r.json()) as { actresses?: Array<{ id: number; first_name: string }> }).actresses ??
			[];
		await Promise.all(
			list
				.filter((a) => a.first_name.startsWith(TEST_PREFIX))
				.map((a) => request.delete(`${BACKEND_BASE}/api/v1/actresses/${a.id}`).catch(() => {})),
		);
	});

	test('create → list renders the actress → search filters → delete removes the row', async ({
		page,
		request,
	}) => {
		await loginAgainstRealBackend(request);
		await page.goto('/actresses');
		await expect(page.getByRole('heading', { name: 'Actress Database' })).toBeVisible({
			timeout: 15_000,
		});
		await expect(page.getByPlaceholder('Yui')).toBeVisible({ timeout: 10_000 });
		const firstName = `${TEST_PREFIX}${Date.now()}`;
		await page.getByPlaceholder('Yui').fill(firstName);
		await page.getByPlaceholder('波多野結衣').fill('テスト女優');
		await page.getByRole('button', { name: /^Create$/ }).click();
		const heading = page.getByRole('heading', { name: firstName });
		await expect(heading).toBeVisible({ timeout: 10_000 });
		const search = page.getByPlaceholder('Search by English or Japanese name');
		await search.fill(firstName);
		await search.press('Enter');
		await expect(heading).toBeVisible({ timeout: 10_000 });
		await search.locator('xpath=../../following-sibling::button[contains(.,"Clear")]').click();
		await expect(heading).toBeVisible({ timeout: 10_000 });
		await heading
			.locator('xpath=ancestor::div[contains(@class,"flex-1")]//button[contains(., "Delete")]')
			.click();
		const dialog = page.getByRole('alertdialog');
		await expect(dialog).toBeVisible({ timeout: 5_000 });
		await dialog.getByRole('button', { name: /^Delete$/ }).click();
		await expect(heading).toHaveCount(0, { timeout: 10_000 });
	});
});
