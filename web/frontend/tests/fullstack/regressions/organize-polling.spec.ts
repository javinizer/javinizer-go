import { test, expect, type APIRequestContext } from '@playwright/test';

import {
	loginAgainstRealBackend,
	submitScrape,
	submitOrganize,
	waitForJobCompletion,
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	type BatchJobResponse,
} from '../helpers';

test.describe('Organize polling: job reaches terminal status after start (no infinite poll)', () => {
	test('after POST /batch/:id/organize, the job reaches a terminal state within a bounded timeout', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const job = await waitForJobCompletion(request, job_id);
		expect(job.status, 'precondition: scrape must reach completed').toBe('completed');

		await submitOrganize(request, job_id, `${DEFAULT_OUTPUT_DIR}/org-poll-${Date.now()}`);

		const postOrganizeJob: BatchJobResponse = await waitForJobCompletion(request, job_id, {
			timeoutMs: 30_000,
		});

		const terminalStatuses = ['completed', 'failed', 'organized', 'reverted'];
		expect(
			terminalStatuses,
			'post-organize job status must be terminal (cec74d43: previously hung in "running")',
		).toContain(postOrganizeJob.status);

		expect(postOrganizeJob.progress, 'terminal job must report progress=100').toBe(100);
	});

	test('organize on a job whose tasks already completed does NOT leave the job in "running"', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		await submitOrganize(request, job_id, `${DEFAULT_OUTPUT_DIR}/org-poll-2-${Date.now()}`);
		const postOrganize = await waitForJobCompletion(request, job_id, { timeoutMs: 30_000 });
		expect(
			['completed', 'failed', 'organized', 'reverted'],
			'post-organize status must be terminal',
		).toContain(postOrganize.status);
	});
});
