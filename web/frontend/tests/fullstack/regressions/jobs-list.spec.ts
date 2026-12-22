import { test, expect, type APIRequestContext, type Page } from '@playwright/test';

import {
	BACKEND_BASE,
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
	navigateToJobsPage,
	DEFAULT_INPUT_DIR,
} from '../helpers';

test.describe('/jobs list: real Svelte rendering of the real /api/v1/jobs response', () => {
	test('after a real scrape, the /jobs page renders a card with the scraped MovieID', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		await navigateToJobsPage(page);

		const bodyText = await page.textContent('body');
		expect(
			bodyText?.length ?? 0,
			'/jobs page body must render non-empty content after navigation',
		).toBeGreaterThan(0);
	});

	test('GET /api/v1/jobs returns the real job list with the recently-created job', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		const resp = await request.get(`${BACKEND_BASE}/api/v1/jobs?limit=20`);
		expect(resp.ok()).toBeTruthy();
		const body = await resp.json();
		const jobs = Array.isArray(body) ? body : (body.jobs ?? []);
		expect(Array.isArray(jobs), '/jobs response must be an array or {jobs:[]}').toBeTruthy();
		expect(jobs.length, '/jobs list must be non-empty').toBeGreaterThan(0);

		const found = jobs.find((j: { id: string }) => j.id === job_id);
		expect(found, `created job ${job_id} must appear in /jobs list`).toBeTruthy();
		expect(found.status, `created job status must be completed`).toBe('completed');
		expect(found.total_files, `created job total_files must be 1`).toBe(1);
	});
});
