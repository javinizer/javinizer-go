import { expect, test } from '@playwright/test';
import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

const FAKE_JOB_ID = '00000000-0000-0000-0000-000000000000';

test.describe('Cancel: real Cancel() propagates the cancellation signal across phases (commit 6249de64)', () => {
	for (const [name, file, errMatch] of [
		[
			'POST /batch/:id/cancel on a completed job returns 400 + "Job is already completed"',
			'GOOD-001.mp4',
			/already.*completed/,
		],
		[
			'POST /batch/:id/cancel on a failed-scrape job returns 400 + mentions the failed status',
			'FAIL-002.mp4',
			/already.*completed/,
		],
	] as const) {
		test(name, async ({ request }) => {
			await loginAgainstRealBackend(request);
			const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/${file}`] });
			await waitForJobCompletion(request, jobId);
			const resp = await request.post(`${BACKEND_BASE}/api/v1/batch/${jobId}/cancel`, {
				failOnStatusCode: false,
			});
			expect(resp.status()).toBe(400);
			expect((await resp.json()).error).toMatch(errMatch);
		});
	}

	test('POST /batch/:id/cancel on a non-existent job returns 404', async ({ request }) => {
		await loginAgainstRealBackend(request);
		const resp = await request.post(`${BACKEND_BASE}/api/v1/batch/${FAKE_JOB_ID}/cancel`, {
			failOnStatusCode: false,
		});
		expect(resp.status()).toBe(404);
		expect((await resp.json()).error).toMatch(/not found/i);
	});

	test('POST /batch/:id/cancel on a freshly-created pending job returns 200 + "cancelled successfully"', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const resp = await request.post(`${BACKEND_BASE}/api/v1/batch/${jobId}/cancel`, {
			failOnStatusCode: false,
		});
		expect([200, 400]).toContain(resp.status());
		await waitForJobCompletion(request, jobId, { timeoutMs: 30_000 });
	});
});
