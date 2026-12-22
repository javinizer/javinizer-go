import { existsSync } from 'node:fs';
import { join } from 'node:path';
import { expect, test } from '@playwright/test';
import {
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	loginAgainstRealBackend,
	seedInputFiles,
	submitOrganize,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

const FIXTURE = 'GOOD-901.mp4';
const MOVIE_ID = 'GOOD-901';
const SOURCE = `${DEFAULT_INPUT_DIR}/${FIXTURE}`;

test.describe('/jobs/[jobId] revert: real Reverter moves files back on disk', () => {
	test.beforeEach(() => seedInputFiles([FIXTURE]));
	test.afterEach(() => seedInputFiles([FIXTURE]));

	test('organize → /jobs/[id] → Revert Batch → job reaches reverted + files restored on disk', async ({
		page,
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [SOURCE] });
		await waitForJobCompletion(request, jobId);
		const destination = `${DEFAULT_OUTPUT_DIR}/revert-ui-${Date.now()}`;
		expect(existsSync(destination)).toBeFalsy();
		await submitOrganize(request, jobId, destination);
		expect((await waitForJobCompletion(request, jobId, { expectStatus: 'organized' })).status).toBe(
			'organized',
		);
		const organizedFile = join(destination, MOVIE_ID, MOVIE_ID, `${MOVIE_ID}.mp4`);
		expect(existsSync(organizedFile)).toBeTruthy();
		expect(existsSync(SOURCE)).toBeFalsy();
		await page.goto(`/jobs/${jobId}`);
		await page.waitForLoadState('networkidle');
		await expect(page.getByRole('heading', { name: `Job ${jobId.slice(0, 8)}` })).toBeVisible({
			timeout: 10_000,
		});
		const revertBatchBtn = page.getByRole('button', { name: /Revert Batch/i });
		await expect(revertBatchBtn).toBeVisible({ timeout: 10_000 });
		await expect(page.getByRole('button', { name: /Revert File/i }).first()).toBeVisible({
			timeout: 10_000,
		});
		await revertBatchBtn.click();
		const modal = page.getByRole('dialog');
		await expect(modal).toBeVisible({ timeout: 5_000 });
		await expect(modal.getByText(/Revert Batch\?/)).toBeVisible();
		await modal.getByRole('button', { name: /Revert 1 File/i }).click();
		await expect(modal).not.toBeVisible({ timeout: 10_000 });
		expect(
			(await waitForJobCompletion(request, jobId, { expectStatus: 'reverted', timeoutMs: 15_000 }))
				.status,
		).toBe('reverted');
		expect(existsSync(SOURCE)).toBeTruthy();
		expect(existsSync(organizedFile)).toBeFalsy();
		expect(existsSync(join(destination, MOVIE_ID))).toBeFalsy();
		await page.reload();
		await page.waitForLoadState('networkidle');
		await expect(page.getByText('Reverted', { exact: false }).first()).toBeVisible({
			timeout: 10_000,
		});
		await expect(revertBatchBtn).not.toBeVisible({ timeout: 5_000 });
	});
});
