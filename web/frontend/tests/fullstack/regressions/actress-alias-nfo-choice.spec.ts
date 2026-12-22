import { expect, test, type Page } from '@playwright/test';
import {
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	navigateToReviewPage,
	seedInputFiles,
	soleResult,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

const FIXTURE = 'ALIAS-001.mp4';
const MOVIE_ID = 'ALIAS-001';
const SCRAPED_JP_NAME = '朝日芹奈';
const CANONICAL_NAME = '新セリナ';

async function openActressEdit(page: Page, request: Parameters<typeof submitScrape>[0]) {
	await loginAgainstRealBackend(request);
	await seedInputFiles([FIXTURE]);
	const job = await waitForJobCompletion(
		request,
		await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/${FIXTURE}`] }),
	);
	expect(job.status).toBe('completed');
	expect(soleResult(job).result).toMatchObject({ status: 'completed', movie_id: MOVIE_ID });
	await navigateToReviewPage(page, job.id);
	const gridCard = page.locator(`[aria-label="View details for ${MOVIE_ID}"]`);
	if ((await gridCard.count()) > 0) await gridCard.first().click();
	const nameEl = page.locator(`p[title="${SCRAPED_JP_NAME}"]`).first();
	await expect(nameEl).toBeVisible({ timeout: 15_000 });
	await nameEl
		.locator('xpath=ancestor::*[contains(@class,"card")][1]')
		.getByRole('button', { name: 'Edit Actress' })
		.click();
	await expect(page.getByRole('heading', { name: 'Edit Actress' })).toBeVisible({
		timeout: 10_000,
	});
	return page.locator('#actress-nfo-name');
}

test.describe('Actress alias NFO name choice', () => {
	test('the "Write to NFO as" dropdown lists the canonical + every alias for a known rename', async ({
		page,
		request,
	}) => {
		const select = await openActressEdit(page, request);
		await expect(page.getByText('Write to NFO as', { exact: true })).toBeVisible({
			timeout: 10_000,
		});
		await expect(select).toBeVisible();
		const options = await select.locator('option').allTextContents();
		expect(options).toEqual(
			expect.arrayContaining([
				`${CANONICAL_NAME} (canonical)`,
				'青木桃',
				'堤セリナ',
				SCRAPED_JP_NAME,
			]),
		);
		expect(options).toHaveLength(4);
	});

	test('selecting a different name writes it back to japanese_name and persists after save', async ({
		page,
		request,
	}) => {
		const select = await openActressEdit(page, request);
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
