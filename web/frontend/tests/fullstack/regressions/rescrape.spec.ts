import { test, expect, type APIRequestContext } from '@playwright/test';

import {
	BACKEND_BASE,
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
	soleResult,
	DEFAULT_INPUT_DIR,
} from '../helpers';

test.describe('Rescrape: real RescrapeOrchestrator re-invokes the scraper for an existing result', () => {
	test('POST /batch/:id/results/:resultId/rescrape returns 200 + the Movie payload', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const job = await waitForJobCompletion(request, job_id);
		const { result } = soleResult(job);
		expect(result.result_id, 'precondition: scrape must produce a result_id').toBeTruthy();

		const resp = await request.post(
			`${BACKEND_BASE}/api/v1/batch/${job_id}/results/${result.result_id}/rescrape`,
			{
				data: { selected_scrapers: ['e2emock'], force: true },
				failOnStatusCode: false,
			},
		);
		expect(
			resp.status(),
			`rescrape must return 200, got ${resp.status()} ${await resp.text()}`,
		).toBe(200);
		const body = await resp.json();
		expect(body.movie, 'rescrape response must carry the Movie payload').toBeTruthy();
		expect(body.movie.id, 'rescrape Movie.id must match the original MovieID').toBe('GOOD-001');
	});

	test('POST /batch/:id/results/:resultId/rescrape with a non-existent result_id returns 404', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		const fakeResultId = '00000000-0000-0000-0000-000000000000';
		const resp = await request.post(
			`${BACKEND_BASE}/api/v1/batch/${job_id}/results/${fakeResultId}/rescrape`,
			{
				data: { selected_scrapers: ['e2emock'] },
				failOnStatusCode: false,
			},
		);
		expect(resp.status(), 'rescrape of non-existent result_id must return 404').toBe(404);
		const body = await resp.json();
		expect(body.error, '404 error message must mention the result_id').toContain(fakeResultId);
		expect(
			body.error,
			'404 error message must use the canonical "not found in job" wording',
		).toContain('not found in job');
	});

	test('POST /batch/:id/results/:resultId/rescrape with sequential scrapes re-invokes the source + returns the Movie', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const job = await waitForJobCompletion(request, job_id);
		const { result } = soleResult(job);
		expect(result.result_id, 'precondition: scrape must produce a result_id').toBeTruthy();

		const originalMovie = result.movie;
		expect(originalMovie, 'precondition: scrape Movie must be populated').toBeTruthy();

		const resp = await request.post(
			`${BACKEND_BASE}/api/v1/batch/${job_id}/results/${result.result_id}/rescrape`,
			{
				data: { selected_scrapers: ['e2emock'], force: true },
				failOnStatusCode: false,
			},
		);
		expect(
			resp.status(),
			`rescrape must return 200, got ${resp.status()} ${await resp.text()}`,
		).toBe(200);
		const body = await resp.json();
		expect(body.movie, 'rescrape response must carry the Movie payload').toBeTruthy();
		expect(body.movie.id, 'rescrape Movie.id must match the original MovieID').toBe('GOOD-001');
		expect(body.movie.title, 'rescrape Movie.title must match the original').toBe(
			originalMovie?.title,
		);
		expect(body.movie.poster_url, 'rescrape Movie.poster_url must match the original').toBe(
			originalMovie?.poster_url,
		);
	});
});
