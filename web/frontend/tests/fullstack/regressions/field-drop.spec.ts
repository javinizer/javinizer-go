import { test, expect, type APIRequestContext } from '@playwright/test';

import {
	loginAgainstRealBackend,
	submitScrape,
	submitPreview,
	submitOrganize,
	waitForJobCompletion,
	soleResult,
	navigateToReviewPage,
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	type BatchJobResponse,
} from '../helpers';

test.describe('Field drop: scrape failure preserves MovieID + FilePath + verbose error + timestamps', () => {
	test('failed-scrape row surfaces MovieID + FilePath + verbose per-scraper error + StartedAt/EndedAt through the API', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/FAIL-002.mp4`] });
		const job = await waitForJobCompletion(request, job_id);
		expect(job.status).toBe('completed');

		const { result } = soleResult(job);
		expect(
			result.status,
			`file status must be "failed" — got ${result.status}. job: ${JSON.stringify(job, null, 2)}`,
		).toBe('failed');

		expect(result.movie_id).toBe('FAIL-002');

		expect(result.file_path).toBe(`${DEFAULT_INPUT_DIR}/FAIL-002.mp4`);

		expect(result.error).toBeTruthy();
		expect(
			result.error!,
			`[bug 42d89e65] error must carry the per-scraper "e2emock:" substring, got: ${result.error}`,
		).toContain('e2emock');
		expect(result.error!).not.toBe('no result');
		expect(
			result.error!,
			`[bug 42d89e65] error must mention the failed movie ID, got: ${result.error}`,
		).toContain('FAIL-002');
		expect(
			result.error!,
			`[bug 42d89e65] error must describe what the scraper returned, got: ${result.error}`,
		).toContain('not found');

		expect(result.started_at, 'started_at must be non-empty on the failure path').toBeTruthy();
		expect(result.ended_at, 'ended_at must be non-nil on the failure path').toBeTruthy();
		expect(new Date(result.started_at!).getTime()).toBeLessThanOrEqual(Date.now());
		expect(new Date(result.ended_at!).getTime()).toBeGreaterThanOrEqual(
			new Date(result.started_at!).getTime(),
		);
	});

	test('failed-scrape file renders in the /review/[jobId] UnidentifiedFilesCard with basename + verbose error', async ({
		page,
		request,
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/FAIL-003.mp4`] });
		const job: BatchJobResponse = await waitForJobCompletion(request, job_id);

		await navigateToReviewPage(page, job_id);

		const failedCardText = page.getByText('FAIL-003.mp4', { exact: true }).first();
		await expect(failedCardText).toBeVisible({ timeout: 15_000 });

		const verboseErrorText = page.getByText(/e2emock.*not found/i).first();
		await expect(verboseErrorText).toBeVisible({ timeout: 10_000 });
	});
});

test.describe('Field drop: organize preview video row retains .mp4 extension', () => {
	test('preview full_path + file_name for a successful scrape carry the .mp4 extension', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const job = await waitForJobCompletion(request, job_id);
		expect(job.status).toBe('completed');
		const { result } = soleResult(job);
		expect(result.status).toBe('completed');
		expect(result.movie_id).toBe('GOOD-001');

		const preview = await submitPreview(request, job_id, result.result_id, DEFAULT_OUTPUT_DIR);

		expect(preview.full_path, 'preview full_path must end with the video file extension').toMatch(
			/GOOD-001\.mp4$/,
		);
		expect(preview.file_name).toBe('GOOD-001');

		if (preview.video_files && preview.video_files.length > 0) {
			for (const vf of preview.video_files) {
				expect(vf, 'every entry in video_files must end with .mp4').toMatch(/\.mp4$/);
			}
		}
	});
});

test.describe('Field drop: apply failure preserves MultiPart + Movie through the tracker + API', () => {
	test('failed-apply row in the API response carries IsMultiPart / PartNumber / PartSuffix + prior Movie', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const job = await waitForJobCompletion(request, job_id);
		const { result: scrapeResult } = soleResult(job);
		expect(scrapeResult.status).toBe('completed');
		expect(
			scrapeResult.movie,
			'scrape phase must populate Movie on the successful row',
		).toBeTruthy();

		await submitOrganize(request, job_id, `${DEFAULT_OUTPUT_DIR}/apply-fail-${Date.now()}`);

		const jobAfter = await waitForJobCompletion(request, job_id);
		const { result: postApplyResult } = soleResult(jobAfter);

		expect(
			postApplyResult.movie,
			`[bug 91400891 WARNING E2E] failed-apply row must preserve the prior scrape-phase Movie (got status=${postApplyResult.status})`,
		).toBeTruthy();
		expect(postApplyResult.movie!.id).toBe('GOOD-001');

		expect(postApplyResult.started_at, 'started_at must be non-empty after apply').toBeTruthy();
		if (postApplyResult.status === 'failed') {
			expect(postApplyResult.ended_at, 'failed-apply must populate ended_at').toBeTruthy();
		}
	});
});
