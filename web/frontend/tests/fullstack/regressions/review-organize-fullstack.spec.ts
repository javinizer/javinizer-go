import { expect, test } from '@playwright/test';
import { existsSync, readdirSync } from 'node:fs';
import { join } from 'node:path';
import {
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	DEST_PLACEHOLDER,
	loginAgainstRealBackend,
	navigateToReviewPage,
	seedInputFiles,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

const FIXTURE = 'GOOD-904.mp4';
const MOVIE_ID = 'GOOD-904';

test.describe('/review/[jobId] organize: real apply phase creates files on disk', () => {
	test.beforeEach(() => seedInputFiles([FIXTURE]));
	test.afterEach(() => seedInputFiles([FIXTURE]));

	test('scrape → /review/[id] → Organize → OrganizeStatusCard shows complete + files exist on disk', async ({
		page,
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/${FIXTURE}`] });
		await waitForJobCompletion(request, jobId);
		const destination = `${DEFAULT_OUTPUT_DIR}/review-organize-${Date.now()}`;
		expect(existsSync(destination)).toBeFalsy();
		await navigateToReviewPage(page, jobId);
		await page.getByRole('button', { name: /^Detail$/i }).click();
		await expect(page.locator('body')).toContainText(MOVIE_ID, { timeout: 15_000 });
		const destInput = page.getByPlaceholder(DEST_PLACEHOLDER).first();
		await expect(destInput).toBeVisible({ timeout: 10_000 });
		await destInput.fill(destination);
		const organizeBtn = page.getByRole('button', { name: /^Organize 1 File$/i }).first();
		await expect(organizeBtn).toBeEnabled({ timeout: 5_000 });
		await organizeBtn.click();
		await expect(page.getByText('Organization Complete!')).toBeVisible({ timeout: 30_000 });
		expect(readdirSync(destination)).toContain(MOVIE_ID);
		expect(existsSync(join(destination, MOVIE_ID, MOVIE_ID, `${MOVIE_ID}.mp4`))).toBeTruthy();
		expect(
			(await waitForJobCompletion(request, jobId, { expectStatus: 'organized', timeoutMs: 15_000 }))
				.status,
		).toBe('organized');
	});
});
