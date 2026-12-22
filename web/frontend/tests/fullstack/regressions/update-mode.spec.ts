import { expect, test } from '@playwright/test';
import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

test.describe('Update-mode scrape: real pipeline accepts + propagates the Update flag', () => {
	test('POST /batch/scrape with update=true returns 200 + job_id', async ({ request }) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, {
			files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`],
			update: true,
		});
		expect(jobId).toBeTruthy();
		expect(['completed', 'failed']).toContain((await waitForJobCompletion(request, jobId)).status);
	});

	test('GET /batch/:id after update-mode scrape shows update=true on the job', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, {
			files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`],
			update: true,
		});
		expect((await waitForJobCompletion(request, jobId)).update).toBe(true);
	});

	test('re-scraping the same MovieID with update=true does not duplicate Movies in the DB', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		for (let i = 0; i < 2; i++)
			await waitForJobCompletion(
				request,
				await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`], update: true }),
			);
		const resp = await request.get(`${BACKEND_BASE}/api/v1/movies?limit=100`);
		expect(resp.ok()).toBeTruthy();
		expect(
			(await resp.json()).movies.filter((m: { id: string }) => m.id === 'GOOD-001'),
		).toHaveLength(1);
	});

	test('POST /batch/scrape with update=false (default) also works + carries update=false on the job', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		expect((await waitForJobCompletion(request, jobId)).update).toBe(false);
	});
});
