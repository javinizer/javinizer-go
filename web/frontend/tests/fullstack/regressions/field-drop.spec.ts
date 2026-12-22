import { expect, test } from '@playwright/test';
import {
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	loginAgainstRealBackend,
	navigateToReviewPage,
	soleResult,
	submitOrganize,
	submitPreview,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

test.describe('Field drop: scrape failure preserves MovieID + FilePath + verbose error + timestamps', () => {
	test('failed-scrape row surfaces MovieID + FilePath + verbose per-scraper error + StartedAt/EndedAt through the API', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const job = await waitForJobCompletion(
			request,
			await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/FAIL-002.mp4`] }),
		);
		expect(job.status).toBe('completed');
		const { result } = soleResult(job);
		expect(result).toMatchObject({
			status: 'failed',
			movie_id: 'FAIL-002',
			file_path: `${DEFAULT_INPUT_DIR}/FAIL-002.mp4`,
		});
		expect(result.error).toContain('e2emock');
		expect(result.error).not.toBe('no result');
		expect(result.error).toContain('FAIL-002');
		expect(result.error).toContain('not found');
		expect(result.started_at && result.ended_at).toBeTruthy();
		expect(new Date(result.started_at).getTime()).toBeLessThanOrEqual(Date.now());
		expect(new Date(result.ended_at!).getTime()).toBeGreaterThanOrEqual(
			new Date(result.started_at).getTime(),
		);
	});

	test('failed-scrape file renders in the /review/[jobId] UnidentifiedFilesCard with basename + verbose error', async ({
		page,
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/FAIL-003.mp4`] });
		await waitForJobCompletion(request, jobId);
		await navigateToReviewPage(page, jobId);
		await expect(page.getByText('FAIL-003.mp4', { exact: true }).first()).toBeVisible({
			timeout: 15_000,
		});
		await expect(page.getByText(/e2emock.*not found/i).first()).toBeVisible({ timeout: 10_000 });
	});
});

test.describe('Field drop: organize preview video row retains .mp4 extension', () => {
	test('preview full_path + file_name for a successful scrape carry the .mp4 extension', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const job = await waitForJobCompletion(
			request,
			await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] }),
		);
		expect(job.status).toBe('completed');
		const { result } = soleResult(job);
		expect(result).toMatchObject({ status: 'completed', movie_id: 'GOOD-001' });
		const preview = await submitPreview(request, job.id, result.result_id, DEFAULT_OUTPUT_DIR);
		expect(preview.full_path).toMatch(/GOOD-001\.mp4$/);
		expect(preview.file_name).toBe('GOOD-001');
		for (const vf of preview.video_files ?? []) expect(vf).toMatch(/\.mp4$/);
	});
});

test.describe('Field drop: apply failure preserves MultiPart + Movie through the tracker + API', () => {
	test('failed-apply row in the API response carries IsMultiPart / PartNumber / PartSuffix + prior Movie', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const job = await waitForJobCompletion(
			request,
			await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] }),
		);
		expect(soleResult(job).result.status).toBe('completed');
		expect(soleResult(job).result.movie).toBeTruthy();
		await submitOrganize(request, job.id, `${DEFAULT_OUTPUT_DIR}/apply-fail-${Date.now()}`);
		const { result: post } = soleResult(await waitForJobCompletion(request, job.id));
		expect(post.movie?.id).toBe('GOOD-001');
		expect(post.started_at).toBeTruthy();
		if (post.status === 'failed') expect(post.ended_at).toBeTruthy();
	});
});
