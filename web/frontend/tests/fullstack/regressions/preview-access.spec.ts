import { expect, test } from '@playwright/test';
import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	loginAgainstRealBackend,
	soleResult,
	submitPreview,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

test.describe('Preview access: security validator gates preview by AllowedDirectories', () => {
	test('preview to a denied directory returns 403 + sanitized error message', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const { result } = soleResult(await waitForJobCompletion(request, jobId));
		const resp = await request.post(
			`${BACKEND_BASE}/api/v1/batch/${jobId}/results/${result.result_id}/preview`,
			{ data: { destination: '/etc', operation_mode: 'organize' }, failOnStatusCode: false },
		);
		expect(resp.status()).toBe(403);
		const { error } = await resp.json();
		expect(error).toBe('Access denied to requested directory');
		expect(error).not.toContain('/etc');
	});

	test('preview to an allowed directory returns 200 + the full organize-preview payload', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const { result } = soleResult(await waitForJobCompletion(request, jobId));
		const p = await submitPreview(request, jobId, result.result_id, DEFAULT_OUTPUT_DIR);
		expect(
			p.folder_name && p.file_name && p.full_path && p.poster_path && p.fanart_path && p.nfo_path,
		).toBeTruthy();
		expect(p.full_path).toContain(DEFAULT_OUTPUT_DIR);
	});

	test('preview to an allowed directory whose parent is denied but sibling is allowed behaves per allowed list', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const { result } = soleResult(await waitForJobCompletion(request, jobId));
		const sub = `${DEFAULT_OUTPUT_DIR}/subdir-${Date.now()}`;
		expect((await submitPreview(request, jobId, result.result_id, sub)).full_path).toContain(sub);
	});
});
