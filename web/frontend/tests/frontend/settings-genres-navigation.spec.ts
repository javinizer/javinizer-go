import { expect, test } from '@playwright/test';
import { installAppMocks, trackPageErrors } from './mock-api';

test('settings opens the genre manager and supports browser history and reload', async ({
	page,
}) => {
	const pageErrors = trackPageErrors(page);
	const { unexpected } = await installAppMocks(page, {
		locale: 'en',
		ws: 'close',
		baseURL: test.info().project.use.baseURL!,
		fallback: '404',
		reads: {
			'/api/v1/config': { metadata: { genre_replacement: { enabled: true, auto_add: false } } },
			'/api/v1/version': { current: 'v1.6.4', update_available: false, source: 'disabled' },
			'/api/v1/tokens': { tokens: [] },
			'/api/v1/r18dev/dump/status': { present: false, running: false, enabled: false, path: '' },
			'/api/v1/genres/replacements': {
				replacements: [
					{
						id: 1,
						original: 'Sample original',
						replacement: 'Sample replacement',
						created_at: '2026-10-20T00:00:00Z',
						updated_at: '2026-10-20T00:00:00Z',
					},
				],
				count: 1,
				limit: 500,
				offset: 0,
				total: 1,
			},
			'/api/v1/genres/ignored': { ignored_genres: ['Sample ignored'], count: 1 },
			'/api/v1/genres/favorites': { favorites: ['Sample favorite'], count: 1 },
		},
	});
	await page.goto('/settings');
	await expect(page.getByRole('heading', { name: 'Settings', exact: true })).toBeVisible();
	await page.getByRole('button', { name: /^Genre Replacements/ }).click();
	await expect(page.getByRole('checkbox', { name: 'Enable genre replacement' })).toBeChecked();
	await expect(page.getByRole('checkbox', { name: 'Auto-add genres' })).not.toBeChecked();
	await page.getByRole('link', { name: 'Manage Genres' }).click();
	await expect(page).toHaveURL(/\/genres$/);
	await expect(page.getByRole('heading', { name: 'Genres', exact: true })).toBeVisible();
	for (const text of ['Sample original', 'Sample replacement', 'Sample ignored', 'Sample favorite'])
		await expect(page.getByText(text, { exact: true })).toBeVisible();
	await page.goBack();
	await expect(page).toHaveURL(/\/settings$/);
	await expect(page.getByRole('heading', { name: 'Settings', exact: true })).toBeVisible();
	await page.goForward();
	await expect(page).toHaveURL(/\/genres$/);
	await expect(page.getByText('Sample replacement', { exact: true })).toBeVisible();
	await page.reload();
	await expect(page.getByRole('heading', { name: 'Genres', exact: true })).toBeVisible();
	await expect(page.getByText('Sample replacement', { exact: true })).toBeVisible();
	const search = page.getByPlaceholder('Search by original or replacement...');
	await search.fill('not present');
	await expect(page.getByText('Sample original', { exact: true })).toHaveCount(0);
	await search.clear();
	await expect(page.getByText('Sample original', { exact: true })).toBeVisible();
	expect(unexpected).toEqual([]);
	expect(pageErrors).toEqual([]);
});
