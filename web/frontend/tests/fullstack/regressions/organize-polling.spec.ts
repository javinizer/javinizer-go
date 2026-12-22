import { expect, test } from '@playwright/test';
import {
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	loginAgainstRealBackend,
	submitOrganize,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

const TERMINAL = ['completed', 'failed', 'organized', 'reverted'];

test.describe('Organize polling: job reaches terminal status after start (no infinite poll)', () => {
	for (const [title, suffix, assertProgress] of [
		[
			'after POST /batch/:id/organize, the job reaches a terminal state within a bounded timeout',
			'org-poll',
			true,
		],
		[
			'organize on a job whose tasks already completed does NOT leave the job in "running"',
			'org-poll-2',
			false,
		],
	] as const) {
		test(title, async ({ request }) => {
			await loginAgainstRealBackend(request);
			const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
			expect((await waitForJobCompletion(request, jobId)).status).toBe('completed');
			await submitOrganize(request, jobId, `${DEFAULT_OUTPUT_DIR}/${suffix}-${Date.now()}`);
			const post = await waitForJobCompletion(request, jobId, { timeoutMs: 30_000 });
			expect(TERMINAL).toContain(post.status);
			if (assertProgress) expect(post.progress).toBe(100);
		});
	}
});
