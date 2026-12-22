import { test, expect, type APIRequestContext } from '@playwright/test';

import {
	BACKEND_BASE,
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
	DEFAULT_INPUT_DIR,
	type SubmitScrapeOptions,
	type BatchJobResponse,
} from '../helpers';

test.describe('Update-mode scrape: real pipeline accepts + propagates the Update flag', () => {
	async function submitScrapeWithUpdate(
		request: APIRequestContext,
		files: string[],
	): Promise<string> {
		const opts: SubmitScrapeOptions = { files, update: true };
		return submitScrape(request, opts);
	}

	test('POST /batch/scrape with update=true returns 200 + job_id', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrapeWithUpdate(request, [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`]);
		expect(job_id, 'update-mode scrape must return a job_id').toBeTruthy();

		const job = await waitForJobCompletion(request, job_id);
		expect(['completed', 'failed'], 'update-mode job must reach terminal status').toContain(
			job.status,
		);
	});

	test('GET /batch/:id after update-mode scrape shows update=true on the job', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrapeWithUpdate(request, [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`]);
		const job = await waitForJobCompletion(request, job_id);
		expect(job.update, 'update-mode scrape job must carry update=true on its response').toBe(true);
	});

	test('re-scraping the same MovieID with update=true does not duplicate Movies in the DB', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job1 = await submitScrapeWithUpdate(request, [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`]);
		await waitForJobCompletion(request, job1);

		const job2 = await submitScrapeWithUpdate(request, [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`]);
		await waitForJobCompletion(request, job2);

		const resp = await request.get(`${BACKEND_BASE}/api/v1/movies?limit=100`);
		expect(resp.ok()).toBeTruthy();
		const body = await resp.json();
		const goodRows = body.movies.filter((m: { id: string }) => m.id === 'GOOD-001');
		expect(
			goodRows,
			'update-mode re-scrape must UPSERT, not duplicate — exactly 1 GOOD-001 row expected',
		).toHaveLength(1);
	});

	test('POST /batch/scrape with update=false (default) also works + carries update=false on the job', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const job: BatchJobResponse = await waitForJobCompletion(request, job_id);
		expect(job.update, 'default scrape must carry update=false, not undefined').toBe(false);
	});
});
