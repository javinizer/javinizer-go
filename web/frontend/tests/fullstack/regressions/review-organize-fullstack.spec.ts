import { test, expect, type APIRequestContext, type Page } from '@playwright/test';
import { existsSync, readdirSync, statSync } from 'node:fs';
import { join } from 'node:path';

import {
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	loginAgainstRealBackend,
	seedInputFiles,
	submitScrape,
	waitForJobCompletion,
	navigateToReviewPage,
} from '../helpers';

const ORGANIZE_FIXTURE = 'GOOD-904.mp4';
const ORGANIZE_MOVIE_ID = 'GOOD-904';
const ORGANIZE_SOURCE = `${DEFAULT_INPUT_DIR}/${ORGANIZE_FIXTURE}`;

const DEST_PLACEHOLDER = 'Enter destination path (e.g., /path/to/output)';

test.describe('/review/[jobId] organize: real apply phase creates files on disk', () => {
	test.beforeEach(async () => {
		await seedInputFiles([ORGANIZE_FIXTURE]);
	});

	test.afterEach(async () => {
		await seedInputFiles([ORGANIZE_FIXTURE]);
	});

	test('scrape → /review/[id] → Organize → OrganizeStatusCard shows complete + files exist on disk', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [ORGANIZE_SOURCE] });
		await waitForJobCompletion(request, job_id);

		const destination = `${DEFAULT_OUTPUT_DIR}/review-organize-${Date.now()}`;
		expect(existsSync(destination), 'precondition: destination must not pre-exist').toBeFalsy();

		await navigateToReviewPage(page, job_id);

		await page.getByRole('button', { name: /^Detail$/i }).click();

		await expect(page.locator('body')).toContainText('GOOD-904', { timeout: 15_000 });

		const destInput = page.getByPlaceholder(DEST_PLACEHOLDER).first();
		await expect(destInput, 'destination input must render in organize mode').toBeVisible({
			timeout: 10_000,
		});
		await destInput.fill(destination);

		const organizeBtn = page.getByRole('button', { name: /^Organize 1 File$/i }).first();
		await expect(organizeBtn).toBeEnabled({ timeout: 5_000 });
		await organizeBtn.click();

		await expect(page.getByText('Organization Complete!')).toBeVisible({ timeout: 30_000 });

		expect(existsSync(destination), 'destination directory must exist after organize').toBeTruthy();
		const entries = readdirSync(destination);
		expect(entries, 'destination must contain a per-movie subfolder').toContain(ORGANIZE_MOVIE_ID);

		const organized_file = join(
			destination,
			ORGANIZE_MOVIE_ID,
			ORGANIZE_MOVIE_ID,
			`${ORGANIZE_MOVIE_ID}.mp4`,
		);
		expect(
			existsSync(organized_file),
			'organized video file must exist at the template-resolved path',
		).toBeTruthy();

		const organized_job = await waitForJobCompletion(request, job_id, {
			expectStatus: 'organized',
			timeoutMs: 15_000,
		});
		expect(organized_job.status, 'job status must be organized after the UI organize').toBe(
			'organized',
		);
	});
});
