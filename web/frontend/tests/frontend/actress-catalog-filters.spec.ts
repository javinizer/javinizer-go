import { expect, test } from '@playwright/test';
import { installAppMocks, trackPageErrors } from './mock-api';

test('catalog filter/search/sort controls reset pages and retain sort on reload', async ({
	page,
}) => {
	const errors = trackPageErrors(page);
	const requests: URLSearchParams[] = [];
	const { unexpected } = await installAppMocks(page, {
		locale: 'en',
		ws: 'close',
		baseURL: test.info().project.use.baseURL!,
		fallback: '404',
		reads: {
			'/api/v1/config': { metadata: {}, output: {} },
			'/api/v1/version': { current: 'v1.6.4', update_available: false, source: 'disabled' },
			'/api/v1/actresses/candidates': { candidates: [], total: 0 },
		},
		handle: async (route, _method, url) => {
			if (url.pathname !== '/api/v1/actresses') return false;
			requests.push(url.searchParams);
			const offset = Number(url.searchParams.get('offset') ?? 0);
			const prefix = url.searchParams.get('q') ? 'SearchResult' : 'Catalog';
			const actresses = Array.from({ length: 20 }, (_, i) => ({
				id: offset + i + 1,
				first_name: `${prefix} ${offset + i + 1}`,
				dmm_id: 1000 + offset + i,
				japanese_name: '名前',
				verified: true,
			}));
			await route.fulfill({ json: { actresses, count: 20, total: 60, limit: 20, offset } });
			return true;
		},
	});
	const last = () => requests.at(-1)!;
	await page.goto('/actresses');
	await expect(page.getByRole('heading', { name: 'Actress Database', exact: true })).toBeVisible();
	await expect.poll(() => requests.length).toBeGreaterThan(0);
	const filter = page.getByRole('combobox', { name: 'Filter actresses' });
	const sort = page.getByRole('combobox', { name: 'Sort actresses by' });
	const next = page.getByRole('button', { name: 'Next', exact: true });
	const search = page.getByRole('textbox', { name: 'Search actresses', exact: true });
	const nextAndAssertReset = async (
		action: () => Promise<unknown>,
		key: string,
		expected: string | null,
	) => {
		await next.click();
		await expect.poll(() => last().get('offset')).toBe('20');
		await action();
		await expect
			.poll(() => (expected === '' ? (last().get(key) ?? '') : last().get(key)))
			.toBe(expected);
		await expect.poll(() => last().get('offset') ?? '0').toBe('0');
	};
	for (const value of [
		'missing_dmm',
		'has_dmm',
		'missing_thumbnail',
		'missing_japanese_name',
		'japanese_name_only',
		'missing_metadata',
		'',
	]) {
		await nextAndAssertReset(() => filter.selectOption(value), 'filter', value);
		await expect(page.getByText('Page 1 of 3', { exact: true })).toBeVisible();
	}
	await filter.selectOption('has_dmm');
	await nextAndAssertReset(
		async () => {
			await search.fill('  1001  ');
			await search.press('Enter');
		},
		'q',
		'1001',
	);
	expect(last().get('filter')).toBe('has_dmm');
	await nextAndAssertReset(() => sort.selectOption('dmm_id'), 'sort_by', 'dmm_id');
	await nextAndAssertReset(
		() => page.getByTitle('Toggle sort direction').click(),
		'sort_order',
		'desc',
	);
	await expect(page.getByText('SearchResult 1', { exact: true })).toBeVisible();
	const searchClear = page
		.getByRole('button', { name: 'Search', exact: true })
		.locator('..')
		.getByRole('button', { name: 'Clear', exact: true });
	await expect(searchClear).toHaveCount(1);
	await searchClear.click();
	await expect(search).toHaveValue('');
	await expect.poll(() => last().get('q')).toBeNull();
	expect([
		last().get('filter'),
		last().get('sort_by'),
		last().get('sort_order'),
		last().get('offset') ?? '0',
	]).toEqual(['has_dmm', 'dmm_id', 'desc', '0']);
	await expect(filter).toHaveValue('has_dmm');
	await expect(page.getByText('Page 1 of 3', { exact: true })).toBeVisible();
	await expect(page.getByText('Catalog 1', { exact: true })).toBeVisible();
	await expect(page.getByText('SearchResult 1', { exact: true })).toHaveCount(0);
	await page.reload();
	await expect(sort).toHaveValue('dmm_id');
	await expect.poll(() => last().get('sort_order')).toBe('desc');
	await expect(filter).toHaveValue('');
	expect(unexpected).toEqual([]);
	expect(errors).toEqual([]);
});
