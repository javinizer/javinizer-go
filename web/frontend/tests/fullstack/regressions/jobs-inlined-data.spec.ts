import { test, expect, type APIRequestContext } from '@playwright/test';

import {
	BACKEND_BASE,
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
	DEFAULT_INPUT_DIR,
	type BatchJobResponse,
} from '../helpers';

test.describe('/jobs list: each job entry inlines its results + movie thumbnail data (commit 44a84e34)', () => {
	test('GET /api/v1/batch after a real scrape returns the job with inlined results + movie.poster_url', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		const resp = await request.get(`${BACKEND_BASE}/api/v1/batch?limit=50`);
		expect(resp.ok()).toBeTruthy();
		const list = await resp.json();
		expect(list.jobs, 'list response must include a jobs array').toBeInstanceOf(Array);
		expect(list.total, 'list response must include a total count').toBeGreaterThan(0);

		const found = list.jobs.find((j: BatchJobResponse) => j.id === job_id);
		expect(found, 'just-scraped job must appear in the list').toBeTruthy();

		expect(found.results, 'list entry must inline the results map').toBeTruthy();
		expect(
			Object.keys(found.results).length,
			'list entry results map must be non-empty for a completed job',
		).toBeGreaterThan(0);

		const firstResult = Object.values(found.results)[0] as { movie?: { poster_url?: string } };
		expect(firstResult.movie, 'inlined result must carry the Movie payload').toBeTruthy();
		expect(
			firstResult.movie!.poster_url,
			'inlined Movie.poster_url must be populated',
		).toBeTruthy();
		expect(firstResult.movie!.poster_url).toContain('GOOD-001');
	});

	test('GET /api/v1/batch list paginates via limit + offset', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const createdIds: string[] = [];
		for (let i = 0; i < 2; i++) {
			const id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
			await waitForJobCompletion(request, id);
			createdIds.push(id);
		}
		const newestId = createdIds[1];
		const olderId = createdIds[0];

		const page1Resp = await request.get(`${BACKEND_BASE}/api/v1/batch?limit=1&offset=0`);
		expect(page1Resp.ok()).toBeTruthy();
		const page1 = await page1Resp.json();
		expect(page1.jobs, 'page 1 must return 1 job').toHaveLength(1);
		expect(page1.total, 'page 1 must report total >= 2').toBeGreaterThanOrEqual(2);
		expect(page1.jobs[0].id, 'page 1 must be the newest of our two jobs').toBe(newestId);

		const page2Resp = await request.get(`${BACKEND_BASE}/api/v1/batch?limit=1&offset=1`);
		expect(page2Resp.ok()).toBeTruthy();
		const page2 = await page2Resp.json();
		expect(page2.jobs, 'page 2 must return 1 job').toHaveLength(1);
		expect(
			page2.jobs[0].id,
			'page 2 must be a DIFFERENT job than page 1 (offset honored)',
		).not.toBe(page1.jobs[0].id);
		expect(page2.jobs[0].id, 'page 2 must be the older of our two jobs').toBe(olderId);
	});

	test('GET /api/v1/batch/:id without include_data=true returns slim response without inlined Movie payloads', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const completed = await waitForJobCompletion(request, job_id);

		expect(
			Object.keys(completed.results).length,
			'include_data=true must populate results',
		).toBeGreaterThan(0);
		const fullResult = Object.values(completed.results)[0];
		expect(fullResult.movie, 'full result must carry the inlined Movie payload').toBeTruthy();
		expect(fullResult.movie!.poster_url, 'full result Movie must carry poster_url').toBeTruthy();

		const slim = await request.get(`${BACKEND_BASE}/api/v1/batch/${job_id}`);
		expect(slim.ok()).toBeTruthy();
		const slimBody = await slim.json();
		expect(
			Object.keys(slimBody.results ?? {}).length,
			'slim endpoint must populate results',
		).toBeGreaterThan(0);
		const slimResult = Object.values(slimBody.results)[0] as { movie?: unknown };
		expect(
			slimResult.movie,
			'slim result must NOT carry the inlined Movie payload',
		).toBeUndefined();
	});
});
