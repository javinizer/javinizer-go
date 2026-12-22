import { expect, test } from '@playwright/test';
import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	soleResult,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

const rescrape = (
	request: Parameters<typeof submitScrape>[0],
	jobId: string,
	resultId: string,
	data: Record<string, unknown>,
) =>
	request.post(`${BACKEND_BASE}/api/v1/batch/${jobId}/results/${resultId}/rescrape`, {
		data,
		failOnStatusCode: false,
	});

test.describe('Rescrape: real RescrapeOrchestrator re-invokes the scraper for an existing result', () => {
	test('POST /batch/:id/results/:resultId/rescrape returns 200 + the Movie payload', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const { result } = soleResult(await waitForJobCompletion(request, jobId));
		const resp = await rescrape(request, jobId, result.result_id, {
			selected_scrapers: ['e2emock'],
			force: true,
		});
		expect(resp.status(), await resp.text()).toBe(200);
		expect((await resp.json()).movie?.id).toBe('GOOD-001');
	});

	test('POST /batch/:id/results/:resultId/rescrape with a non-existent result_id returns 404', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, jobId);
		const fakeResultId = '00000000-0000-0000-0000-000000000000';
		const resp = await rescrape(request, jobId, fakeResultId, { selected_scrapers: ['e2emock'] });
		expect(resp.status()).toBe(404);
		const { error } = await resp.json();
		expect(error).toContain(fakeResultId);
		expect(error).toContain('not found in job');
	});

	test('POST /batch/:id/results/:resultId/rescrape with sequential scrapes re-invokes the source + returns the Movie', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const { result } = soleResult(await waitForJobCompletion(request, jobId));
		const orig = result.movie!;
		expect(orig).toBeTruthy();
		const resp = await rescrape(request, jobId, result.result_id, {
			selected_scrapers: ['e2emock'],
			force: true,
		});
		expect(resp.status(), await resp.text()).toBe(200);
		const { movie } = await resp.json();
		expect(movie).toMatchObject({ id: 'GOOD-001', title: orig.title, poster_url: orig.poster_url });
	});
});
