import { expect, test } from '@playwright/test';
import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

test.describe('Delete-job: real JobStore removal happy + bad paths', () => {
	test('DELETE /batch/:id on a real job returns 200 + subsequent GET returns 404', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, jobId);
		expect((await request.get(`${BACKEND_BASE}/api/v1/batch/${jobId}`)).ok()).toBeTruthy();
		expect((await request.delete(`${BACKEND_BASE}/api/v1/batch/${jobId}`)).ok()).toBeTruthy();
		const after = await request.get(`${BACKEND_BASE}/api/v1/batch/${jobId}`, {
			failOnStatusCode: false,
		});
		expect(after.status()).toBe(404);
		expect((await after.json()).error).toMatch(/not found/i);
	});

	test('DELETE /batch/:id on a non-existent job returns 404', async ({ request }) => {
		await loginAgainstRealBackend(request);
		expect(
			(
				await request.delete(`${BACKEND_BASE}/api/v1/batch/00000000-0000-0000-0000-000000000000`, {
					failOnStatusCode: false,
				})
			).status(),
		).toBe(404);
	});

	test('after DELETE, the job no longer appears in GET /api/v1/batch', async ({ request }) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, jobId);
		const hasJob = async () =>
			(await (await request.get(`${BACKEND_BASE}/api/v1/batch?limit=200`)).json()).jobs.some(
				(j: { id: string }) => j.id === jobId,
			);
		expect(await hasJob()).toBe(true);
		await request.delete(`${BACKEND_BASE}/api/v1/batch/${jobId}`);
		expect(await hasJob()).toBe(false);
	});
});
