import { test, expect, type APIRequestContext, type Page } from '@playwright/test';

import {
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	loginAgainstRealBackend,
	seedInputFiles,
	waitForJobCompletion,
} from '../helpers';
import { browseTo, expectSelectedVideos } from '../../browse-location';

const REVERT_FIXTURE = 'GOOD-902.mp4';
const REVERT_SOURCE = `${DEFAULT_INPUT_DIR}/${REVERT_FIXTURE}`;
const OVERRIDDEN_ID = 'GOOD-903';

const MANUAL_INPUT_PLACEHOLDER = 'Auto — type ID or URL to override';

test.describe('/manual scrape: manual ID override flows through to the scraped result', () => {
	test.beforeEach(async () => {
		await seedInputFiles([REVERT_FIXTURE]);
	});

	test('/browse → enable Manual Scrape → /manual → override ID → scrape → /review shows the overridden ID metadata', async ({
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

		await page.getByRole('button', { name: /^Options$/i }).click();

		await page.getByRole('checkbox', { name: /Provide IDs or URLs manually/i }).check();

		const continueBtn = page.getByRole('button', { name: /Continue to manual review/i });
		await expect(continueBtn).toBeVisible({ timeout: 5_000 });

		await browseTo(page, DEFAULT_INPUT_DIR);

		const fixtureRow = page.getByText(REVERT_FIXTURE, { exact: true }).first();
		await expect(fixtureRow, 'fixture must render in the FileBrowser listing').toBeVisible({
			timeout: 10_000,
		});
		await fixtureRow.click();
		await expectSelectedVideos(page, 1);

		const destPathInput = page
			.getByPlaceholder('Enter destination path (e.g., /path/to/output)')
			.first();
		await destPathInput.fill(DEFAULT_OUTPUT_DIR);
		await destPathInput.press('Tab');

		await continueBtn.click();
		await page.waitForURL('**/manual', { timeout: 10_000 });
		await page.waitForLoadState('domcontentloaded');
		await page.waitForLoadState('networkidle');

		await expect(page.getByRole('heading', { name: 'Manual Scrape' })).toBeVisible();
		await expect(page.getByText(REVERT_FIXTURE, { exact: true }).first()).toBeVisible({
			timeout: 10_000,
		});

		const badge = page.getByRole('status').first();
		await expect(badge).toContainText('Auto', { timeout: 5_000 });

		const overrideInput = page.getByPlaceholder(MANUAL_INPUT_PLACEHOLDER).first();
		await overrideInput.fill(OVERRIDDEN_ID);

		await expect(badge).toContainText('ID', { timeout: 5_000 });

		const startBtn = page.getByRole('button', { name: /Start manual scrape/i });
		await expect(startBtn).toBeEnabled({ timeout: 5_000 });
		await startBtn.click();

		await expect(page.getByText('Batch Scraping Progress')).toBeVisible({ timeout: 10_000 });

		await page.waitForURL(/\/review\/[^/]+/, { timeout: 30_000 });
		await page.waitForLoadState('domcontentloaded');
		await page.waitForLoadState('networkidle');

		await expect(page.locator('body')).toContainText('E2E Movie GOOD-903', { timeout: 15_000 });

		const jobId = new URL(page.url()).pathname.split('/review/')[1];
		expect(jobId, 'review URL must carry a jobId').toBeTruthy();

		const job = await waitForJobCompletion(request, jobId);
		const results = Object.values(job.results);
		expect(results.length, 'job must have exactly one result').toBe(1);
		expect(
			results[0].movie_id,
			'movie_id must be the OVERRIDDEN ID (GOOD-903), not the filename-derived ID',
		).toBe(OVERRIDDEN_ID);
		expect(
			results[0].movie?.title ?? '',
			'scraped title must carry the overridden ID marker',
		).toContain('E2E Movie GOOD-903');
	});
});
