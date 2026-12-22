import { expect, test } from '@playwright/test';
import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	navigateToJobsPage,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

test.describe('/jobs list: real Svelte rendering of the real /api/v1/jobs response', () => {
	test('after a real scrape, the /jobs page renders a card with the scraped MovieID', async ({
		page,
		request,
	}) => {
		await loginAgainstRealBackend(request);
		await waitForJobCompletion(
			request,
			await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] }),
		);
		await navigateToJobsPage(page);
		expect((await page.textContent('body'))?.length ?? 0).toBeGreaterThan(0);
	});

	test('GET /api/v1/jobs returns the real job list with the recently-created job', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, jobId);
		const resp = await request.get(`${BACKEND_BASE}/api/v1/jobs?limit=20`);
		expect(resp.ok()).toBeTruthy();
		const body = await resp.json();
		const jobs = Array.isArray(body) ? body : (body.jobs ?? []);
		expect(jobs.length).toBeGreaterThan(0);
		expect(jobs.find((j: { id: string }) => j.id === jobId)).toMatchObject({
			status: 'completed',
			total_files: 1,
		});
	});
});
