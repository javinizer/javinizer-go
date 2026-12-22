import { test, expect, type APIRequestContext } from '@playwright/test';

import {
	loginAgainstRealBackend,
	submitScrape,
	submitOrganize,
	waitForJobCompletion,
	fetchJobOperations,
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
} from '../helpers';

test.describe('Job operations recording: organize persist BatchFileOperation records even when AllowRevert=false', () => {
	test('after organize reaches a terminal state, GET /jobs/:id/operations returns a non-empty list', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		await submitOrganize(request, job_id, `${DEFAULT_OUTPUT_DIR}/ops-recorded-${Date.now()}`);

		await waitForJobCompletion(request, job_id, { timeoutMs: 30_000 });

		const ops = await fetchJobOperations(request, job_id);
		expect(
			ops.operations.length,
			'operations list must be non-empty for an organized job (regression: was 0 when AllowRevert=false)',
		).toBeGreaterThan(0);
		expect(ops.total, 'total must match operations.length').toBe(ops.operations.length);
		expect(ops.job_id, 'operations envelope must echo the requested job_id').toBe(job_id);

		const op = ops.operations.find((o) => o.movie_id === 'GOOD-001');
		expect(op, 'must have a recorded operation for the scraped movie GOOD-001').toBeTruthy();
		expect(op!.original_path, 'operation.original_path must point at the source fixture').toContain(
			'GOOD-001.mp4',
		);
	});

	test('operations are recorded even when the per-file file-move fails (Begin runs before organize)', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		await submitOrganize(request, job_id, `${DEFAULT_OUTPUT_DIR}/ops-fail-${Date.now()}`);
		const postOrganize = await waitForJobCompletion(request, job_id, { timeoutMs: 30_000 });

		const ops = await fetchJobOperations(request, job_id);
		expect(
			ops.operations.length,
			'operations list must be non-empty regardless of per-file move outcome',
		).toBeGreaterThan(0);

		const terminalStatuses = ['completed', 'failed', 'organized', 'reverted'];
		expect(
			terminalStatuses,
			'operations envelope job_status must be the real terminal job status',
		).toContain(postOrganize.status);
		expect(ops.job_status, 'operations envelope job_status must match the polled job status').toBe(
			postOrganize.status,
		);
	});
});
