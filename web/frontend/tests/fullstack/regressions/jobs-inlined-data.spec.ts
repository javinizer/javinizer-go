import { expect, test } from '@playwright/test';
import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
	type BatchJobResponse,
} from '../helpers';

test.describe('/jobs list: each job entry inlines its results + movie thumbnail data (commit 44a84e34)', () => {
	test('GET /api/v1/batch after a real scrape returns the job with inlined results + movie.poster_url', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, jobId);
		const resp = await request.get(`${BACKEND_BASE}/api/v1/batch?limit=50`);
		expect(resp.ok()).toBeTruthy();
		const list = await resp.json();
		expect(list.jobs).toBeInstanceOf(Array);
		expect(list.total).toBeGreaterThan(0);
		const found = list.jobs.find((j: BatchJobResponse) => j.id === jobId);
		expect(Object.keys(found?.results ?? {}).length).toBeGreaterThan(0);
		expect(
			(Object.values(found.results)[0] as { movie?: { poster_url?: string } }).movie?.poster_url,
		).toContain('GOOD-001');
	});

	test('GET /api/v1/batch list paginates via limit + offset', async ({ request }) => {
		await loginAgainstRealBackend(request);
		const ids: string[] = [];
		for (let i = 0; i < 2; i++) {
			const id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
			await waitForJobCompletion(request, id);
			ids.push(id);
		}
		const p1 = await (await request.get(`${BACKEND_BASE}/api/v1/batch?limit=1&offset=0`)).json();
		const p2 = await (await request.get(`${BACKEND_BASE}/api/v1/batch?limit=1&offset=1`)).json();
		expect(p1.jobs).toHaveLength(1);
		expect(p1.total).toBeGreaterThanOrEqual(2);
		expect(p1.jobs[0].id).toBe(ids[1]);
		expect(p2.jobs[0].id).toBe(ids[0]);
	});

	test('GET /api/v1/batch/:id without include_data=true returns slim response without inlined Movie payloads', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const completed = await waitForJobCompletion(
			request,
			await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] }),
		);
		expect(Object.values(completed.results)[0]?.movie?.poster_url).toBeTruthy();
		const slimResp = await request.get(`${BACKEND_BASE}/api/v1/batch/${completed.id}`);
		expect(slimResp.ok()).toBeTruthy();
		const slim = await slimResp.json();
		expect(Object.keys(slim.results ?? {}).length).toBeGreaterThan(0);
		expect((Object.values(slim.results)[0] as { movie?: unknown }).movie).toBeUndefined();
	});
});
