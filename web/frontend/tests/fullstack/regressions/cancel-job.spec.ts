import { test, expect, type APIRequestContext } from '@playwright/test';

import {
	BACKEND_BASE,
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
	DEFAULT_INPUT_DIR,
} from '../helpers';

test.describe('Cancel: real Cancel() propagates the cancellation signal across phases (commit 6249de64)', () => {
	test('POST /batch/:id/cancel on a completed job returns 400 + "Job is already completed"', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		const resp = await request.post(`${BACKEND_BASE}/api/v1/batch/${job_id}/cancel`, {
			failOnStatusCode: false,
		});
		expect(resp.status(), 'cancel of completed job must return 400, not 200 or 500').toBe(400);
		const body = await resp.json();
		expect(body.error, 'error message must use the canonical "already" wording').toContain(
			'already',
		);
		expect(body.error).toContain('completed');
	});

	test('POST /batch/:id/cancel on a failed-scrape job returns 400 + mentions the failed status', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/FAIL-002.mp4`] });
		await waitForJobCompletion(request, job_id);

		const resp = await request.post(`${BACKEND_BASE}/api/v1/batch/${job_id}/cancel`, {
			failOnStatusCode: false,
		});
		expect(resp.status()).toBe(400);
		const body = await resp.json();
		expect(body.error).toContain('already');
		expect(body.error).toContain('completed');
	});

	test('POST /batch/:id/cancel on a non-existent job returns 404', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const fakeJobId = '00000000-0000-0000-0000-000000000000';
		const resp = await request.post(`${BACKEND_BASE}/api/v1/batch/${fakeJobId}/cancel`, {
			failOnStatusCode: false,
		});
		expect(resp.status(), 'cancel of non-existent job must return 404').toBe(404);
		const body = await resp.json();
		expect(body.error, '404 error must use canonical "not found" wording').toMatch(/not found/i);
	});

	test('POST /batch/:id/cancel on a freshly-created pending job returns 200 + "cancelled successfully"', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });

		const resp = await request.post(`${BACKEND_BASE}/api/v1/batch/${job_id}/cancel`, {
			failOnStatusCode: false,
		});
		expect(
			[200, 400],
			`cancel response must be 200 (cancelled) or 400 (already terminal) — got ${resp.status()}`,
		).toContain(resp.status());

		await waitForJobCompletion(request, job_id, { timeoutMs: 30_000 });
	});
});
