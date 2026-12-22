import { expect, test } from '@playwright/test';
import {
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	DEST_PLACEHOLDER,
	loginAgainstRealBackend,
	seedInputFiles,
	waitForJobCompletion,
} from '../helpers';
import { browseTo, expectSelectedVideos } from '../../browse-location';

const FIXTURE = 'GOOD-902.mp4';
const OVERRIDDEN_ID = 'GOOD-903';

test.describe('/manual scrape: manual ID override flows through to the scraped result', () => {
	test.beforeEach(() => seedInputFiles([FIXTURE]));

	test('/browse → enable Manual Scrape → /manual → override ID → scrape → /review shows the overridden ID metadata', async ({
		page,
		request,
	}) => {
		await loginAgainstRealBackend(request);
		await page.goto('/browse');
		await page.waitForLoadState('networkidle');
		await page.getByRole('button', { name: /^Options$/i }).click();
		await page.getByRole('checkbox', { name: /Provide IDs or URLs manually/i }).check();
		const continueBtn = page.getByRole('button', { name: /Continue to manual review/i });
		await expect(continueBtn).toBeVisible({ timeout: 5_000 });
		await browseTo(page, DEFAULT_INPUT_DIR);
		const row = page.getByText(FIXTURE, { exact: true }).first();
		await expect(row).toBeVisible({ timeout: 10_000 });
		await row.click();
		await expectSelectedVideos(page, 1);
		const dest = page.getByPlaceholder(DEST_PLACEHOLDER).first();
		await dest.fill(DEFAULT_OUTPUT_DIR);
		await dest.press('Tab');
		await continueBtn.click();
		await page.waitForURL('**/manual', { timeout: 10_000 });
		await page.waitForLoadState('networkidle');
		await expect(page.getByRole('heading', { name: 'Manual Scrape' })).toBeVisible();
		await expect(page.getByText(FIXTURE, { exact: true }).first()).toBeVisible({ timeout: 10_000 });
		const badge = page.getByRole('status').first();
		await expect(badge).toContainText('Auto', { timeout: 5_000 });
		await page.getByPlaceholder('Auto — type ID or URL to override').first().fill(OVERRIDDEN_ID);
		await expect(badge).toContainText('ID', { timeout: 5_000 });
		const startBtn = page.getByRole('button', { name: /Start manual scrape/i });
		await expect(startBtn).toBeEnabled({ timeout: 5_000 });
		await startBtn.click();
		await expect(page.getByText('Batch Scraping Progress')).toBeVisible({ timeout: 10_000 });
		await page.waitForURL(/\/review\/[^/]+/, { timeout: 30_000 });
		await page.waitForLoadState('networkidle');
		await expect(page.locator('body')).toContainText(`E2E Movie ${OVERRIDDEN_ID}`, {
			timeout: 15_000,
		});
		const jobId = new URL(page.url()).pathname.split('/review/')[1];
		expect(jobId).toBeTruthy();
		const results = Object.values((await waitForJobCompletion(request, jobId)).results);
		expect(results).toHaveLength(1);
		expect(results[0].movie_id).toBe(OVERRIDDEN_ID);
		expect(results[0].movie?.title ?? '').toContain(`E2E Movie ${OVERRIDDEN_ID}`);
	});
});
