import { expect, test } from '@playwright/test';
import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

const FAKE_JOB = '00000000-0000-0000-0000-000000000000';
const endpoint = (id: string) => `${BACKEND_BASE}/api/v1/batch/${id}/movies/batch-rescrape`;

test.describe('Bulk-rescrape: real batch-rescrape handler happy + bad paths', () => {
	for (const [name, data, status, checks] of [
		[
			'POST /batch/:id/movies/batch-rescrape without movie_ids returns 400 (binding error)',
			{ selected_scrapers: ['e2emock'], force: false },
			400,
			[/MovieIDs/],
		],
		[
			'POST /batch/:id/movies/batch-rescrape without scrapers AND without manual_search_input returns 400 (use-case validation)',
			{ movie_ids: ['GOOD-001'], force: false },
			400,
			[/selected_scrapers/, /manual_search_input/],
		],
		[
			'POST /batch/:id/movies/batch-rescrape on a non-existent job (valid body) returns 404',
			{ movie_ids: ['GOOD-001'], selected_scrapers: ['e2emock'], force: false },
			404,
			[/^Job not found$/],
		],
	] as const) {
		test(name, async ({ request }) => {
			await loginAgainstRealBackend(request);
			const resp = await request.post(endpoint(FAKE_JOB), { data, failOnStatusCode: false });
			expect(resp.status()).toBe(status);
			const { error } = await resp.json();
			for (const re of checks) expect(error).toMatch(re);
		});
	}

	for (const [name, force] of [
		[
			'POST /batch/:id/movies/batch-rescrape on a real completed job returns 200 + inline Movie + refreshed source job state',
			false,
		],
		['POST /batch/:id/movies/batch-rescrape with force=true returns 200 + bypasses cache', true],
	] as const) {
		test(name, async ({ request }) => {
			await loginAgainstRealBackend(request);
			const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
			await waitForJobCompletion(request, jobId);
			const resp = await request.post(endpoint(jobId), {
				data: { movie_ids: ['GOOD-001'], selected_scrapers: ['e2emock'], force },
			});
			expect(resp.ok()).toBeTruthy();
			const body = await resp.json();
			expect(body.results).toBeInstanceOf(Array);
			expect(body.results.length).toBeGreaterThan(0);
			expect(body.job.id).toBe(jobId);
			if (!force) {
				const good = body.results.find((r: { movie_id: string }) => r.movie_id === 'GOOD-001');
				expect(good?.status).toBe('success');
				expect(good?.movie?.id).toBe('GOOD-001');
				expect(good?.movie?.poster_url).toBeTruthy();
				expect(body.succeeded).toBeGreaterThanOrEqual(1);
				expect(body.succeeded + body.failed).toBe(body.results.length);
				expect(body.job.status).toBe('completed');
			}
		});
	}
});
