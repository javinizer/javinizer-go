import { expect, test } from '@playwright/test';
import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	soleResult,
	submitScrape,
	waitForJobCompletion,
	type BatchJobResponse,
} from '../helpers';

const FAKE_RESULT = '00000000-0000-0000-0000-000000000000';
const FAKE_JOB = '00000000-0000-0000-0000-000000000000';

test.describe('Exclude-result: happy + bad-path contracts', () => {
	test('POST /batch/:id/results/:resultId/exclude marks the result excluded in subsequent GET /batch/:id', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const { filePath, result } = soleResult(await waitForJobCompletion(request, jobId));
		expect(result.result_id).toBeTruthy();
		expect(
			(
				await request.post(
					`${BACKEND_BASE}/api/v1/batch/${jobId}/results/${result.result_id}/exclude`,
				)
			).ok(),
		).toBeTruthy();
		const after: BatchJobResponse = await (
			await request.get(`${BACKEND_BASE}/api/v1/batch/${jobId}?include_data=true`)
		).json();
		expect(after.excluded[filePath]).toBe(true);
	});

	test('POST /batch/:id/results/:resultId/exclude on a non-existent result returns 404', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, jobId);
		const resp = await request.post(
			`${BACKEND_BASE}/api/v1/batch/${jobId}/results/${FAKE_RESULT}/exclude`,
			{ failOnStatusCode: false },
		);
		expect(resp.status()).toBe(404);
		expect((await resp.json()).error).toMatch(/not found/i);
	});

	test('POST /batch/:id/results/:resultId/exclude on a non-existent job returns 404', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const resp = await request.post(
			`${BACKEND_BASE}/api/v1/batch/${FAKE_JOB}/results/11111111-1111-1111-1111-111111111111/exclude`,
			{ failOnStatusCode: false },
		);
		expect(resp.status()).toBe(404);
	});

	test('POST /batch/:id/movies/batch-exclude (bulk) excludes multiple results in one call', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const scrape = async () => {
			const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
			const { filePath, result } = soleResult(await waitForJobCompletion(request, jobId));
			const r = await request.post(`${BACKEND_BASE}/api/v1/batch/${jobId}/movies/batch-exclude`, {
				data: { result_ids: [result.result_id] },
				failOnStatusCode: false,
			});
			expect(r.ok()).toBeTruthy();
			const after: BatchJobResponse = await (
				await request.get(`${BACKEND_BASE}/api/v1/batch/${jobId}?include_data=true`)
			).json();
			return { filePath, after };
		};
		const [first, second] = [await scrape(), await scrape()];
		expect(Object.values(first.after.excluded).some(Boolean)).toBe(true);
		expect(second.after.excluded[second.filePath]).toBe(true);
	});
});
