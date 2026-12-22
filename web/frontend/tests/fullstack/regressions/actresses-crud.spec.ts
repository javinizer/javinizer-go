import { test, expect, type APIRequestContext, type Page } from '@playwright/test';
import { BACKEND_BASE, loginAgainstRealBackend } from '../helpers';

const TEST_PREFIX = 'E2E-Actress-';
const HEADING = 'Actress Database';

interface Actress {
	id: number;
	first_name: string;
	last_name: string;
	japanese_name: string;
}

async function listActresses(api: APIRequestContext): Promise<Actress[]> {
	const resp = await api.get(`${BACKEND_BASE}/api/v1/actresses?limit=1000`);
	expect(resp.ok(), `list actresses failed: ${resp.status()}`).toBeTruthy();
	const body = (await resp.json()) as { actresses: Actress[] };
	return body.actresses ?? [];
}

async function deleteActress(api: APIRequestContext, id: number): Promise<void> {
	const resp = await api.delete(`${BACKEND_BASE}/api/v1/actresses/${id}`);
	expect(resp.ok(), `delete actress ${id} failed: ${resp.status()}`).toBeTruthy();
}

async function cleanupTestActresses(api: APIRequestContext): Promise<void> {
	const all = await listActresses(api);
	await Promise.all(
		all
			.filter((a) => a.first_name.startsWith(TEST_PREFIX))
			.map((a) => deleteActress(api, a.id).catch(() => {})),
	);
}

async function navigateToActresses(page: Page): Promise<void> {
	await page.goto('/actresses');
	await expect(page.getByRole('heading', { name: HEADING })).toBeVisible({ timeout: 15_000 });
	await expect(page.getByPlaceholder('Yui')).toBeVisible({ timeout: 10_000 });
}

test.describe('/actresses: real CRUD UI against the e2emock backend', () => {
	test.afterEach(async ({ request }: { request: APIRequestContext }) => {
		await cleanupTestActresses(request);
	});

	test('create → list renders the actress → search filters → delete removes the row', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);
		await navigateToActresses(page);

		const firstName = `${TEST_PREFIX}${Date.now()}`;
		const japaneseName = 'テスト女優';
		await page.getByPlaceholder('Yui').fill(firstName);
		await page.getByPlaceholder('波多野結衣').fill(japaneseName);
		await page.getByRole('button', { name: /^Create$/ }).click();

		await expect(page.getByRole('heading', { name: firstName })).toBeVisible({
			timeout: 10_000,
		});

		const searchInput = page.getByPlaceholder('Search by English or Japanese name');
		await searchInput.fill(firstName);
		await searchInput.press('Enter');

		await expect(page.getByRole('heading', { name: firstName })).toBeVisible({
			timeout: 10_000,
		});

		await searchInput.locator('xpath=../../following-sibling::button[contains(.,"Clear")]').click();
		await expect(page.getByRole('heading', { name: firstName })).toBeVisible({
			timeout: 10_000,
		});

		const heading = page.getByRole('heading', { name: firstName });
		await heading
			.locator('xpath=ancestor::div[contains(@class,"flex-1")]//button[contains(., "Delete")]')
			.click();

		const dialog = page.getByRole('alertdialog');
		await expect(dialog).toBeVisible({ timeout: 5_000 });
		await dialog.getByRole('button', { name: /^Delete$/ }).click();

		await expect(page.getByRole('heading', { name: firstName })).toHaveCount(0, {
			timeout: 10_000,
		});
	});
});
