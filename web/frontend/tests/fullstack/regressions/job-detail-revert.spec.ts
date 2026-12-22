import { test, expect, type APIRequestContext, type Page } from '@playwright/test';
import { existsSync, readdirSync } from 'node:fs';
import { join } from 'node:path';

import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	loginAgainstRealBackend,
	seedInputFiles,
	submitOrganize,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

const REVERT_FIXTURE = 'GOOD-901.mp4';
const REVERT_MOVIE_ID = 'GOOD-901';
const REVERT_SOURCE = `${DEFAULT_INPUT_DIR}/${REVERT_FIXTURE}`;

test.describe('/jobs/[jobId] revert: real Reverter moves files back on disk', () => {
	test.beforeEach(async () => {
		await seedInputFiles([REVERT_FIXTURE]);
	});

	test.afterEach(async () => {
		await seedInputFiles([REVERT_FIXTURE]);
	});

	test('organize → /jobs/[id] → Revert Batch → job reaches reverted + files restored on disk', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [REVERT_SOURCE] });
		await waitForJobCompletion(request, job_id);

		const destination = `${DEFAULT_OUTPUT_DIR}/revert-ui-${Date.now()}`;
		expect(existsSync(destination), 'precondition: destination must not pre-exist').toBeFalsy();

		await submitOrganize(request, job_id, destination);
		const organized_job = await waitForJobCompletion(request, job_id, {
			expectStatus: 'organized',
		});

		expect(organized_job.status, 'job must be organized before revert').toBe('organized');

		const organized_file = join(
			destination,
			REVERT_MOVIE_ID,
			REVERT_MOVIE_ID,
			`${REVERT_MOVIE_ID}.mp4`,
		);
		expect(
			existsSync(organized_file),
			'organized file must exist at destination before revert',
		).toBeTruthy();
		expect(existsSync(REVERT_SOURCE), 'source file must be gone after a move organize').toBeFalsy();

		await page.goto(`/jobs/${job_id}`);
		await page.waitForLoadState('domcontentloaded');
		await page.waitForLoadState('networkidle');

		const short_id = job_id.slice(0, 8);
		await expect(page.getByRole('heading', { name: `Job ${short_id}` })).toBeVisible({
			timeout: 10_000,
		});

		const revertBatchBtn = page.getByRole('button', { name: /Revert Batch/i });
		await expect(
			revertBatchBtn,
			'Revert Batch button must render for an organized job',
		).toBeVisible({
			timeout: 10_000,
		});

		const revertFileBtn = page.getByRole('button', { name: /Revert File/i }).first();
		await expect(revertFileBtn).toBeVisible({ timeout: 10_000 });

		await revertBatchBtn.click();

		const modal = page.getByRole('dialog');
		await expect(modal).toBeVisible({ timeout: 5_000 });
		await expect(modal.getByText(/Revert Batch\?/)).toBeVisible();

		const confirmBtn = modal.getByRole('button', { name: /Revert 1 File/i });
		await expect(confirmBtn).toBeVisible();

		await confirmBtn.click();

		await expect(modal).not.toBeVisible({ timeout: 10_000 });

		const reverted_job = await waitForJobCompletion(request, job_id, {
			expectStatus: 'reverted',
			timeoutMs: 15_000,
		});
		expect(reverted_job.status, 'job status must be reverted after the UI revert').toBe('reverted');

		expect(
			existsSync(REVERT_SOURCE),
			'source file must be restored to its original path after revert',
		).toBeTruthy();
		expect(
			existsSync(organized_file),
			'organized file must be gone from destination after revert',
		).toBeFalsy();

		const movie_subfolder = join(destination, REVERT_MOVIE_ID);
		expect(
			existsSync(movie_subfolder),
			'per-movie subfolder must be cleaned up after revert',
		).toBeFalsy();

		await page.reload();
		await page.waitForLoadState('networkidle');

		await expect(page.getByText('Reverted', { exact: false }).first()).toBeVisible({
			timeout: 10_000,
		});
		await expect(revertBatchBtn).not.toBeVisible({ timeout: 5_000 });
	});
});
