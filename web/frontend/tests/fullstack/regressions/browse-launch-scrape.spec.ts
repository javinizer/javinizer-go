import { expect, test } from '@playwright/test';
import {
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	DEST_PLACEHOLDER,
	loginAgainstRealBackend,
	waitForJobCompletion,
} from '../helpers';
import { browseTo } from '../../browse-location';

test.describe('/browse → launch scrape → /review/[jobId]', () => {
	test('selecting a file + clicking Scrape redirects to the review page with scraped metadata', async ({
		page,
		request,
	}) => {
		await loginAgainstRealBackend(request);
		await page.goto('/browse');
		await page.waitForLoadState('networkidle');
		await browseTo(page, DEFAULT_INPUT_DIR);
		const row = page.getByText('GOOD-001.mp4', { exact: true }).first();
		await expect(row).toBeVisible({ timeout: 10_000 });
		await row.click();
		const selection = page.getByRole('region', { name: 'Selection' });
		await expect(selection.getByText('1 video', { exact: true })).toBeVisible({ timeout: 5_000 });
		await expect(selection.getByText('GOOD-001.mp4', { exact: true })).toBeVisible();
		const dest = page.getByPlaceholder(DEST_PLACEHOLDER).first();
		await dest.fill(DEFAULT_OUTPUT_DIR);
		await dest.press('Tab');
		const scrapeButton = page.getByRole('button', { name: /Scrape 1 File/i });
		await expect(scrapeButton).toBeEnabled({ timeout: 5_000 });
		await scrapeButton.click();
		await expect(page.getByText('Batch Scraping Progress')).toBeVisible({ timeout: 10_000 });
		await page.waitForURL(/\/review\/[^/]+/, { timeout: 30_000 });
		await page.waitForLoadState('networkidle');
		await expect(page.locator('body')).toContainText('E2E Movie GOOD-001', { timeout: 15_000 });
		const jobId = new URL(page.url()).pathname.split('/review/')[1];
		expect(jobId).toBeTruthy();
		const results = Object.values((await waitForJobCompletion(request, jobId)).results);
		expect(results).toHaveLength(1);
		expect(results[0].movie_id).toBe('GOOD-001');
		expect(results[0].movie?.title ?? '').toContain('E2E Movie GOOD-001');
	});
});
