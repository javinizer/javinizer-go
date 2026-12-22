import { expect, test } from '@playwright/test';
import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

test.describe('/movies/:id detail: real MovieRepository.FindByID happy + bad paths', () => {
	test('GET /movies/:id after a real scrape returns the full Movie payload', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		await waitForJobCompletion(
			request,
			await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] }),
		);
		const resp = await request.get(`${BACKEND_BASE}/api/v1/movies/GOOD-001`);
		expect(resp.ok()).toBeTruthy();
		const { movie } = await resp.json();
		expect(movie).toMatchObject({
			id: 'GOOD-001',
			code: 'GOOD-001',
			maker: 'E2E Test Studio',
			label: 'E2E Test Label',
			director: 'Test Director',
		});
		expect(movie.title && movie.display_title && movie.poster_url && movie.cover_url).toBeTruthy();
		expect(movie.actresses[0]).toMatchObject({ first_name: 'Test', last_name: 'Actor' });
		expect(movie.genres.map((g: { name: string }) => g.name)).toEqual(
			expect.arrayContaining(['Drama', 'Test']),
		);
	});

	test('GET /movies/:id for an unknown ID returns 404 + "Movie not found"', async ({ request }) => {
		await loginAgainstRealBackend(request);
		const resp = await request.get(`${BACKEND_BASE}/api/v1/movies/UNKNOWN-99999`, {
			failOnStatusCode: false,
		});
		expect(resp.status()).toBe(404);
		expect((await resp.json()).error).toBe('Movie not found');
	});

	test('GET /movies/:id immediately after a failed-scrape job returns 404 (failed scrape does NOT persist a Movie)', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		await waitForJobCompletion(
			request,
			await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/FAIL-002.mp4`] }),
		);
		expect(
			(
				await request.get(`${BACKEND_BASE}/api/v1/movies/FAIL-002`, { failOnStatusCode: false })
			).status(),
		).toBe(404);
	});
});
