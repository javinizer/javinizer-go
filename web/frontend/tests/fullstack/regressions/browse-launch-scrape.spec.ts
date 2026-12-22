import { test, expect, type APIRequestContext, type Page } from '@playwright/test';

import {
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	loginAgainstRealBackend,
	waitForJobCompletion,
} from '../helpers';
import { browseTo } from '../../browse-location';

const DEST_PATH_PLACEHOLDER = 'Enter destination path (e.g., /path/to/output)';

test.describe('/browse → launch scrape → /review/[jobId]', () => {
	test('selecting a file + clicking Scrape redirects to the review page with scraped metadata', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		await page.goto('/browse');
		await page.waitForLoadState('domcontentloaded');
		await page.waitForLoadState('networkidle');

		await browseTo(page, DEFAULT_INPUT_DIR);

		const goodFileRow = page.getByText('GOOD-001.mp4', { exact: true }).first();
		await expect(goodFileRow, 'GOOD-001.mp4 must render in the FileBrowser listing').toBeVisible({
			timeout: 10_000,
		});

		await goodFileRow.click();

		const selection = page.getByRole('region', { name: 'Selection' });
		await expect(selection.getByText('1 video', { exact: true })).toBeVisible({ timeout: 5_000 });
		await expect(selection.getByText('GOOD-001.mp4', { exact: true })).toBeVisible();

		const destPathInput = page.getByPlaceholder(DEST_PATH_PLACEHOLDER).first();
		await destPathInput.fill(DEFAULT_OUTPUT_DIR);
		await destPathInput.press('Tab');

		const scrapeButton = page.getByRole('button', { name: /Scrape 1 File/i });
		await expect(scrapeButton).toBeEnabled({ timeout: 5_000 });
		await scrapeButton.click();

		await expect(page.getByText('Batch Scraping Progress')).toBeVisible({ timeout: 10_000 });

		await page.waitForURL(/\/review\/[^/]+/, { timeout: 30_000 });

		await page.waitForLoadState('domcontentloaded');
		await page.waitForLoadState('networkidle');

		const reviewBody = page.locator('body');
		await expect(reviewBody).toContainText('E2E Movie GOOD-001', { timeout: 15_000 });

		const jobId = new URL(page.url()).pathname.split('/review/')[1];
		expect(jobId, 'review URL must carry a jobId').toBeTruthy();

		const job = await waitForJobCompletion(request, jobId);
		const results = Object.values(job.results);
		expect(results.length, 'job must have exactly one result for GOOD-001.mp4').toBe(1);
		expect(results[0].movie_id, 'scraped movie_id must be GOOD-001').toBe('GOOD-001');
		expect(results[0].movie?.title ?? '', 'scraped title must carry the e2emock marker').toContain(
			'E2E Movie GOOD-001',
		);
	});
});
