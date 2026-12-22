import { test, expect, type APIRequestContext, type Page } from '@playwright/test';

import {
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
	soleResult,
	navigateToReviewPage,
	DEFAULT_INPUT_DIR,
	seedInputFiles,
	type BatchJobResponse,
} from '../helpers';

const ALIAS_FIXTURE = 'ALIAS-001.mp4';
const MOVIE_ID = 'ALIAS-001';
const SCRAPED_JP_NAME = '朝日芹奈';
const CANONICAL_NAME = '新セリナ';

async function focusMovie(page: Page, movieId: string): Promise<void> {
	const gridCard = page.locator(`[aria-label="View details for ${movieId}"]`);
	if ((await gridCard.count()) > 0) {
		await gridCard.first().click();
	}
}

async function openActressEdit(page: Page, jpName: string): Promise<void> {
	const nameEl = page.locator(`p[title="${jpName}"]`).first();
	await expect(nameEl, `actress card must render japanese_name=${jpName}`).toBeVisible({
		timeout: 15_000,
	});
	const actressCard = nameEl.locator('xpath=ancestor::*[contains(@class,"card")][1]');
	await actressCard.getByRole('button', { name: 'Edit Actress' }).click();
	await expect(page.getByRole('heading', { name: 'Edit Actress' })).toBeVisible({
		timeout: 10_000,
	});
}

test.describe('Actress alias NFO name choice', () => {
	test('the "Write to NFO as" dropdown lists the canonical + every alias for a known rename', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);
		await seedInputFiles([ALIAS_FIXTURE]);

		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/${ALIAS_FIXTURE}`] });
		const job: BatchJobResponse = await waitForJobCompletion(request, jobId);
		expect(job.status).toBe('completed');
		const { result } = soleResult(job);
		expect(result.status).toBe('completed');
		expect(result.movie_id).toBe(MOVIE_ID);

		await navigateToReviewPage(page, jobId);
		await focusMovie(page, MOVIE_ID);
		await openActressEdit(page, SCRAPED_JP_NAME);

		await expect(page.getByText('Write to NFO as', { exact: true })).toBeVisible({
			timeout: 10_000,
		});
		const select = page.locator('#actress-nfo-name');
		await expect(select).toBeVisible();

		const optionTexts = await select.locator('option').allTextContents();
		expect(optionTexts, `dropdown options were: ${JSON.stringify(optionTexts)}`).toEqual(
			expect.arrayContaining([
				`${CANONICAL_NAME} (canonical)`,
				'青木桃',
				'堤セリナ',
				SCRAPED_JP_NAME,
			]),
		);
		expect(optionTexts.length).toBe(4);
	});

	test('selecting a different name writes it back to japanese_name and persists after save', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);
		await seedInputFiles([ALIAS_FIXTURE]);

		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/${ALIAS_FIXTURE}`] });
		await waitForJobCompletion(request, jobId);
		await navigateToReviewPage(page, jobId);
		await focusMovie(page, MOVIE_ID);
		await openActressEdit(page, SCRAPED_JP_NAME);

		const select = page.locator('#actress-nfo-name');
		await expect(select).toBeVisible({ timeout: 10_000 });
		await select.selectOption(CANONICAL_NAME);

		await page.getByRole('button', { name: 'Save Changes' }).click();
		await expect(page.getByRole('heading', { name: 'Edit Actress' })).toBeHidden({
			timeout: 10_000,
		});

		await expect(page.locator(`[title="${CANONICAL_NAME}"]`).first()).toBeVisible({
			timeout: 10_000,
		});
	});
});
