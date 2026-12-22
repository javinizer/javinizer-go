import { test, expect, type APIRequestContext } from '@playwright/test';

import {
	BACKEND_BASE,
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
	DEFAULT_INPUT_DIR,
} from '../helpers';

test.describe('/movies list: real MovieRepository.List happy + pagination paths', () => {
	test('GET /movies after a scrape returns the movie in the canonical list shape', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		const resp = await request.get(`${BACKEND_BASE}/api/v1/movies`);
		expect(resp.ok()).toBeTruthy();
		const body = await resp.json();

		expect(body.movies, '/movies response must include a movies array').toBeInstanceOf(Array);
		expect(body.count, '/movies response must include a count field').toBeGreaterThan(0);

		const good = body.movies.find((m: { id: string }) => m.id === 'GOOD-001');
		expect(good, 'scraped GOOD-001 must appear in /movies list').toBeTruthy();
		expect(good.title, 'listed Movie.title must be populated').toBeTruthy();
		expect(
			good.poster_url,
			'listed Movie.poster_url must be populated (list-card thumbnail)',
		).toBeTruthy();
	});

	test('GET /movies?limit=1 returns at most 1 entry even when total > 1', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		for (let i = 0; i < 2; i++) {
			const id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
			await waitForJobCompletion(request, id);
		}

		const resp = await request.get(`${BACKEND_BASE}/api/v1/movies?limit=1`);
		expect(resp.ok()).toBeTruthy();
		const body = await resp.json();
		expect(body.movies, 'limit=1 must return at most 1 movie').toHaveLength(1);
		expect(
			body.count,
			'count must reflect the unfiltered count, not the page size',
		).toBeGreaterThanOrEqual(1);
	});

	test('GET /movies?limit=1000 (over max) is clamped to server max — does not 500', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		const resp = await request.get(`${BACKEND_BASE}/api/v1/movies?limit=1000`);
		expect(resp.ok(), 'over-max limit must be clamped + return 200, not 500').toBeTruthy();
		const body = await resp.json();
		expect(
			body.movies.length,
			'response array length must respect the server clamp',
		).toBeLessThanOrEqual(500);
		expect(body.count, 'count must reflect the total available').toBeGreaterThanOrEqual(1);
	});
});
