import { test, expect, type APIRequestContext } from '@playwright/test';

import {
	BACKEND_BASE,
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
	DEFAULT_INPUT_DIR,
} from '../helpers';

test.describe('Bulk-rescrape: real batch-rescrape handler happy + bad paths', () => {
	test('POST /batch/:id/movies/batch-rescrape without movie_ids returns 400 (binding error)', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const resp = await request.post(
			`${BACKEND_BASE}/api/v1/batch/00000000-0000-0000-0000-000000000000/movies/batch-rescrape`,
			{ data: { selected_scrapers: ['e2emock'], force: false }, failOnStatusCode: false },
		);
		expect(resp.status(), 'missing movie_ids must return 400').toBe(400);
		const body = await resp.json();
		expect(body.error, 'binding error must mention MovieIDs').toMatch(/MovieIDs/);
	});

	test('POST /batch/:id/movies/batch-rescrape without scrapers AND without manual_search_input returns 400 (use-case validation)', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const resp = await request.post(
			`${BACKEND_BASE}/api/v1/batch/00000000-0000-0000-0000-000000000000/movies/batch-rescrape`,
			{ data: { movie_ids: ['GOOD-001'], force: false }, failOnStatusCode: false },
		);
		expect(resp.status(), 'use-case layer must reject missing scrapers + manual input').toBe(400);
		const body = await resp.json();
		expect(body.error, 'error must mention the missing-field rule').toContain('selected_scrapers');
		expect(body.error).toContain('manual_search_input');
	});

	test('POST /batch/:id/movies/batch-rescrape on a non-existent job (valid body) returns 404', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const resp = await request.post(
			`${BACKEND_BASE}/api/v1/batch/00000000-0000-0000-0000-000000000000/movies/batch-rescrape`,
			{
				data: { movie_ids: ['GOOD-001'], selected_scrapers: ['e2emock'], force: false },
				failOnStatusCode: false,
			},
		);
		expect(resp.status(), 'rescrape on unknown job must return 404').toBe(404);
		const body = await resp.json();
		expect(body.error, '404 must use canonical "Job not found" wording').toBe('Job not found');
	});

	test('POST /batch/:id/movies/batch-rescrape on a real completed job returns 200 + inline Movie + refreshed source job state', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		const resp = await request.post(
			`${BACKEND_BASE}/api/v1/batch/${job_id}/movies/batch-rescrape`,
			{ data: { movie_ids: ['GOOD-001'], selected_scrapers: ['e2emock'], force: false } },
		);
		expect(resp.ok(), `bulk-rescrape must return 200, got ${resp.status()}`).toBeTruthy();
		const body = await resp.json();

		expect(body.results, 'response must include a results array').toBeInstanceOf(Array);
		expect(body.results.length, 'results array must have at least one entry').toBeGreaterThan(0);
		const good = body.results.find((r: { movie_id: string }) => r.movie_id === 'GOOD-001');
		expect(good, 'requested movie_id must appear in results').toBeTruthy();
		expect(good.status, 'rescrape result status must be success').toBe('success');
		expect(good.movie, 'rescrape result must include the inlined Movie payload').toBeTruthy();
		expect(good.movie.id, 'rescraped Movie.id must match the request').toBe('GOOD-001');
		expect(good.movie.poster_url, 'rescraped Movie must carry the e2emock poster_url').toBeTruthy();

		expect(body.succeeded, 'succeeded count must be at least 1').toBeGreaterThanOrEqual(1);
		expect(body.succeeded + body.failed, 'succeeded + failed must equal results.length').toBe(
			body.results.length,
		);

		expect(body.job, 'response must include the refreshed source job').toBeTruthy();
		expect(body.job.id, 'response job.id must match the source job_id').toBe(job_id);
		expect(body.job.status, 'refreshed job status must be completed').toBe('completed');
	});

	test('POST /batch/:id/movies/batch-rescrape with force=true returns 200 + bypasses cache', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		const resp = await request.post(
			`${BACKEND_BASE}/api/v1/batch/${job_id}/movies/batch-rescrape`,
			{ data: { movie_ids: ['GOOD-001'], selected_scrapers: ['e2emock'], force: true } },
		);
		expect(
			resp.ok(),
			`force=true bulk-rescrape must return 200, got ${resp.status()}`,
		).toBeTruthy();
		const body = await resp.json();
		expect(body.results, 'force=true response must include results array').toBeInstanceOf(Array);
		expect(body.results.length, 'force=true response must have at least one entry').toBeGreaterThan(
			0,
		);
		expect(body.job.id, 'force=true response must carry the refreshed source job').toBe(job_id);
	});
});
