import { expect, test, type APIRequestContext, type Page } from '@playwright/test';
import { BACKEND_BASE, loginAgainstRealBackend } from './api';

interface Replacement {
	id: number;
	original: string;
	replacement: string;
}

export function defineReplacementCrudSuite(opts: {
	suite: string;
	route: string;
	apiPath: string;
	heading: string;
	exactHeading?: boolean;
	prefix: string;
	listPlaceholder: string;
	addReplacementPlaceholder: string;
	listReplacement: string;
	scopeAddToCard?: string;
}) {
	const api = {
		list: async (req: APIRequestContext) => {
			const r = await req.get(`${BACKEND_BASE}${opts.apiPath}?limit=1000`);
			expect(r.ok()).toBeTruthy();
			return ((await r.json()) as { replacements: Replacement[] }).replacements ?? [];
		},
		create: async (req: APIRequestContext, original: string, replacement: string) => {
			const r = await req.post(`${BACKEND_BASE}${opts.apiPath}`, {
				data: { original, replacement },
			});
			expect(r.ok(), await r.text()).toBeTruthy();
			return (await r.json()) as Replacement;
		},
		cleanup: async (req: APIRequestContext) => {
			const all = await api.list(req);
			await Promise.all(
				all
					.filter((row) => row.original.startsWith(opts.prefix))
					.map((row) => req.delete(`${BACKEND_BASE}${opts.apiPath}?id=${row.id}`).catch(() => {})),
			);
		},
	};

	const open = async (page: Page) => {
		await page.goto(opts.route);
		await expect(
			page.getByRole('heading', { name: opts.heading, exact: opts.exactHeading }),
		).toBeVisible({
			timeout: 15_000,
		});
		await expect(page.getByPlaceholder(opts.listPlaceholder)).toBeVisible({ timeout: 10_000 });
	};

	test.describe(opts.suite, () => {
		test.afterEach(async ({ request }) => {
			await api.cleanup(request);
		});

		test('list renders a pre-created replacement row', async ({ page, request }) => {
			await loginAgainstRealBackend(request);
			const original = `${opts.prefix}LIST-${Date.now()}`;
			await api.create(request, original, opts.listReplacement);
			await open(page);
			await expect(page.getByText(original, { exact: true })).toBeVisible({ timeout: 10_000 });
			await expect(page.getByText(opts.listReplacement, { exact: true })).toBeVisible();
		});

		test('add → row renders → edit → replacement updates → delete → row gone', async ({
			page,
			request,
		}) => {
			await loginAgainstRealBackend(request);
			await open(page);
			const original = `${opts.prefix}CRUD-${Date.now()}`;
			const scope = opts.scopeAddToCard
				? page
						.getByText(opts.scopeAddToCard)
						.locator('xpath=ancestor::div[contains(@class,"card")][1]')
				: page;
			await scope.getByPlaceholder(opts.listPlaceholder).fill(original);
			await scope.getByPlaceholder(opts.addReplacementPlaceholder).fill('First Replacement');
			await scope.getByRole('button', { name: /^Add$/ }).click();
			await expect(page.getByText(original, { exact: true })).toBeVisible({ timeout: 10_000 });
			await expect(page.getByText('First Replacement', { exact: true })).toBeVisible();
			await page
				.getByText(original, { exact: true })
				.locator('xpath=following-sibling::div//button[@title="Edit"]')
				.click();
			await page.locator('input.font-mono:not([disabled])').last().fill('Edited Replacement');
			await page.getByRole('button', { name: /^Save$/ }).click();
			await expect(page.getByText('Edited Replacement', { exact: true })).toBeVisible({
				timeout: 10_000,
			});
			await page
				.getByText(original, { exact: true })
				.locator('xpath=following-sibling::div//button[@title="Delete"]')
				.click();
			await expect(page.getByText(original, { exact: true })).toHaveCount(0, { timeout: 10_000 });
		});

		test('search filters the list + sort toggles the order', async ({ page, request }) => {
			await loginAgainstRealBackend(request);
			const a = await api.create(request, `${opts.prefix}ALPHA-${Date.now()}`, 'A-Rep');
			const b = await api.create(request, `${opts.prefix}BETA-${Date.now()}`, 'B-Rep');
			await open(page);
			await expect(page.getByText(a.original, { exact: true })).toBeVisible({ timeout: 10_000 });
			await expect(page.getByText(b.original, { exact: true })).toBeVisible();
			await page.getByPlaceholder('Search by original or replacement...').fill('ALPHA');
			await expect(page.getByText(a.original, { exact: true })).toBeVisible();
			await expect(page.getByText(b.original, { exact: true })).toHaveCount(0);
			await page.getByTitle('Clear search').click();
			await expect(page.getByText(b.original, { exact: true })).toBeVisible({ timeout: 10_000 });
			const sortBtn = page.getByTitle('Toggle sort order');
			await expect(sortBtn).toContainText('A-Z');
			await sortBtn.click();
			await expect(sortBtn).toContainText('Z-A');
			await expect(page.getByText(a.original, { exact: true })).toBeVisible();
			await expect(page.getByText(b.original, { exact: true })).toBeVisible();
		});
	});
}
