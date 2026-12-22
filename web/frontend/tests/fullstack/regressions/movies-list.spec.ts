import { expect, test } from '@playwright/test';
import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

test.describe('/movies list: real MovieRepository.List happy + pagination paths', () => {
	test('GET /movies after a scrape returns the movie in the canonical list shape', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		await waitForJobCompletion(
			request,
			await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] }),
		);
		const resp = await request.get(`${BACKEND_BASE}/api/v1/movies`);
		expect(resp.ok()).toBeTruthy();
		const body = await resp.json();
		expect(body.movies).toBeInstanceOf(Array);
		expect(body.count).toBeGreaterThan(0);
		const good = body.movies.find((m: { id: string }) => m.id === 'GOOD-001');
		expect(good?.title && good?.poster_url).toBeTruthy();
	});

	test('GET /movies?limit=1 returns at most 1 entry even when total > 1', async ({ request }) => {
		await loginAgainstRealBackend(request);
		for (let i = 0; i < 2; i++)
			await waitForJobCompletion(
				request,
				await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] }),
			);
		const body = await (await request.get(`${BACKEND_BASE}/api/v1/movies?limit=1`)).json();
		expect(body.movies).toHaveLength(1);
		expect(body.count).toBeGreaterThanOrEqual(1);
	});

	test('GET /movies?limit=1000 (over max) is clamped to server max — does not 500', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		await waitForJobCompletion(
			request,
			await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] }),
		);
		const resp = await request.get(`${BACKEND_BASE}/api/v1/movies?limit=1000`);
		expect(resp.ok()).toBeTruthy();
		const body = await resp.json();
		expect(body.movies.length).toBeLessThanOrEqual(500);
		expect(body.count).toBeGreaterThanOrEqual(1);
	});
});
