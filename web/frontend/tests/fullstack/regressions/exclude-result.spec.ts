import { test, expect, type APIRequestContext } from '@playwright/test';

import {
	BACKEND_BASE,
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
	soleResult,
	DEFAULT_INPUT_DIR,
	type BatchJobResponse,
} from '../helpers';

test.describe('Exclude-result: happy + bad-path contracts', () => {
	test('POST /batch/:id/results/:resultId/exclude marks the result excluded in subsequent GET /batch/:id', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const job = await waitForJobCompletion(request, job_id);
		const { filePath, result } = soleResult(job);
		expect(result.result_id, 'precondition: scrapped result must have a result_id').toBeTruthy();

		expect(
			job.excluded[filePath] ?? false,
			'precondition: freshly-scraped result must not be excluded',
		).toBe(false);

		const resp = await request.post(
			`${BACKEND_BASE}/api/v1/batch/${job_id}/results/${result.result_id}/exclude`,
		);
		expect(resp.ok(), `exclude must return 200, got ${resp.status()}`).toBeTruthy();

		const followUpResp = await request.get(
			`${BACKEND_BASE}/api/v1/batch/${job_id}?include_data=true`,
		);
		expect(followUpResp.ok()).toBeTruthy();
		const after: BatchJobResponse = await followUpResp.json();
		expect(
			after.excluded[filePath],
			'excluded map must include the just-excluded file path with true',
		).toBe(true);
	});

	test('POST /batch/:id/results/:resultId/exclude on a non-existent result returns 404', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		const fakeResultId = '00000000-0000-0000-0000-000000000000';
		const resp = await request.post(
			`${BACKEND_BASE}/api/v1/batch/${job_id}/results/${fakeResultId}/exclude`,
			{ failOnStatusCode: false },
		);
		expect(resp.status(), 'exclude of unknown result_id must return 404').toBe(404);
		const body = await resp.json();
		expect(body.error, '404 must use canonical "not found" wording').toMatch(/not found/i);
	});

	test('POST /batch/:id/results/:resultId/exclude on a non-existent job returns 404', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const fakeJobId = '00000000-0000-0000-0000-000000000000';
		const fakeResultId = '11111111-1111-1111-1111-111111111111';
		const resp = await request.post(
			`${BACKEND_BASE}/api/v1/batch/${fakeJobId}/results/${fakeResultId}/exclude`,
			{ failOnStatusCode: false },
		);
		expect(resp.status(), 'exclude on unknown job must return 404').toBe(404);
	});

	test('POST /batch/:id/movies/batch-exclude (bulk) excludes multiple results in one call', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const job = await waitForJobCompletion(request, job_id);
		const { result } = soleResult(job);

		const job2_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const job2 = await waitForJobCompletion(request, job2_id);
		const { filePath: filePath2, result: result2 } = soleResult(job2);

		const r1 = await request.post(`${BACKEND_BASE}/api/v1/batch/${job_id}/movies/batch-exclude`, {
			data: { result_ids: [result.result_id] },
			failOnStatusCode: false,
		});
		expect(r1.ok(), `batch-exclude #1 must return 200, got ${r1.status()}`).toBeTruthy();

		const r2 = await request.post(`${BACKEND_BASE}/api/v1/batch/${job2_id}/movies/batch-exclude`, {
			data: { result_ids: [result2.result_id] },
			failOnStatusCode: false,
		});
		expect(r2.ok(), `batch-exclude #2 must return 200, got ${r2.status()}`).toBeTruthy();

		const f1 = await request.get(`${BACKEND_BASE}/api/v1/batch/${job_id}?include_data=true`);
		const after1: BatchJobResponse = await f1.json();
		const f2 = await request.get(`${BACKEND_BASE}/api/v1/batch/${job2_id}?include_data=true`);
		const after2: BatchJobResponse = await f2.json();
		expect(
			Object.values(after1.excluded).some((v) => v === true),
			'job1 excluded map must contain at least one true entry',
		).toBe(true);
		expect(
			after2.excluded[filePath2],
			'job2 excluded map must contain the just-excluded file path',
		).toBe(true);
	});
});
