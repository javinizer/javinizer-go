import { test, expect, type APIRequestContext } from '@playwright/test';

import {
	BACKEND_BASE,
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
	DEFAULT_INPUT_DIR,
} from '../helpers';

test.describe('Delete-job: real JobStore removal happy + bad paths', () => {
	test('DELETE /batch/:id on a real job returns 200 + subsequent GET returns 404', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		const before = await request.get(`${BACKEND_BASE}/api/v1/batch/${job_id}`);
		expect(before.ok(), 'precondition: GET before delete must 200').toBeTruthy();

		const del = await request.delete(`${BACKEND_BASE}/api/v1/batch/${job_id}`);
		expect(del.ok(), `DELETE must return 200, got ${del.status()}`).toBeTruthy();

		const after = await request.get(`${BACKEND_BASE}/api/v1/batch/${job_id}`, {
			failOnStatusCode: false,
		});
		expect(after.status(), 'GET after delete must return 404').toBe(404);
		const body = await after.json();
		expect(body.error, '404 must use canonical "not found" wording').toMatch(/not found/i);
	});

	test('DELETE /batch/:id on a non-existent job returns 404', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const fakeJobId = '00000000-0000-0000-0000-000000000000';
		const resp = await request.delete(`${BACKEND_BASE}/api/v1/batch/${fakeJobId}`, {
			failOnStatusCode: false,
		});
		expect(resp.status(), 'DELETE on unknown job must return 404').toBe(404);
	});

	test('after DELETE, the job no longer appears in GET /api/v1/batch', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		const beforeList = await request.get(`${BACKEND_BASE}/api/v1/batch?limit=200`);
		const beforeBody = await beforeList.json();
		expect(
			beforeBody.jobs.some((j: { id: string }) => j.id === job_id),
			'precondition: deleted job must appear in list BEFORE delete',
		).toBe(true);

		await request.delete(`${BACKEND_BASE}/api/v1/batch/${job_id}`);

		const afterList = await request.get(`${BACKEND_BASE}/api/v1/batch?limit=200`);
		const afterBody = await afterList.json();
		expect(
			afterBody.jobs.some((j: { id: string }) => j.id === job_id),
			'deleted job must NOT appear in the list after delete',
		).toBe(false);
	});
});
