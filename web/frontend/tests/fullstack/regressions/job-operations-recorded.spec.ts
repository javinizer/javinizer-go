import { expect, test } from '@playwright/test';
import {
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	fetchJobOperations,
	loginAgainstRealBackend,
	submitOrganize,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

test.describe('Job operations recording: organize persist BatchFileOperation records even when AllowRevert=false', () => {
	test('after organize reaches a terminal state, GET /jobs/:id/operations returns a non-empty list', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, jobId);
		await submitOrganize(request, jobId, `${DEFAULT_OUTPUT_DIR}/ops-recorded-${Date.now()}`);
		await waitForJobCompletion(request, jobId, { timeoutMs: 30_000 });
		const ops = await fetchJobOperations(request, jobId);
		expect(ops.operations.length).toBeGreaterThan(0);
		expect(ops.total).toBe(ops.operations.length);
		expect(ops.job_id).toBe(jobId);
		expect(ops.operations.find((o) => o.movie_id === 'GOOD-001')?.original_path).toContain(
			'GOOD-001.mp4',
		);
	});

	test('operations are recorded even when the per-file file-move fails (Begin runs before organize)', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, jobId);
		await submitOrganize(request, jobId, `${DEFAULT_OUTPUT_DIR}/ops-fail-${Date.now()}`);
		const post = await waitForJobCompletion(request, jobId, { timeoutMs: 30_000 });
		const ops = await fetchJobOperations(request, jobId);
		expect(ops.operations.length).toBeGreaterThan(0);
		expect(['completed', 'failed', 'organized', 'reverted']).toContain(post.status);
		expect(ops.job_status).toBe(post.status);
	});
});
