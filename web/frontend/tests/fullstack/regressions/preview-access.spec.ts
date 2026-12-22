import { test, expect, type APIRequestContext } from '@playwright/test';

import {
	BACKEND_BASE,
	loginAgainstRealBackend,
	submitScrape,
	submitPreview,
	waitForJobCompletion,
	soleResult,
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
} from '../helpers';

test.describe('Preview access: security validator gates preview by AllowedDirectories', () => {
	test('preview to a denied directory returns 403 + sanitized error message', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const job = await waitForJobCompletion(request, job_id);
		const { result } = soleResult(job);

		const resp = await request.post(
			`${BACKEND_BASE}/api/v1/batch/${job_id}/results/${result.result_id}/preview`,
			{
				data: { destination: '/etc', operation_mode: 'organize' },
				failOnStatusCode: false,
			},
		);
		expect(resp.status(), 'preview to /etc must return 403, not 200 or 500').toBe(403);
		const body = await resp.json();
		expect(body.error, 'error message must be the canonical sanitized "Access denied" string').toBe(
			'Access denied to requested directory',
		);
		expect(body.error, 'denial message must not leak the requested path').not.toContain('/etc');
	});

	test('preview to an allowed directory returns 200 + the full organize-preview payload', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const job = await waitForJobCompletion(request, job_id);
		const { result } = soleResult(job);

		const preview = await submitPreview(request, job_id, result.result_id, DEFAULT_OUTPUT_DIR);

		expect(preview.folder_name, 'preview.folder_name must be populated').toBeTruthy();
		expect(preview.file_name, 'preview.file_name must be populated').toBeTruthy();
		expect(preview.full_path, 'preview.full_path must be populated').toBeTruthy();
		expect(preview.poster_path, 'preview.poster_path must be populated').toBeTruthy();
		expect(preview.fanart_path, 'preview.fanart_path must be populated').toBeTruthy();
		expect(preview.nfo_path, 'preview.nfo_path must be populated').toBeTruthy();

		expect(
			preview.full_path,
			'preview.full_path must be rooted at the requested destination',
		).toContain(DEFAULT_OUTPUT_DIR);
	});

	test('preview to an allowed directory whose parent is denied but sibling is allowed behaves per allowed list', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const job = await waitForJobCompletion(request, job_id);
		const { result } = soleResult(job);

		const subDestination = `${DEFAULT_OUTPUT_DIR}/subdir-${Date.now()}`;
		const preview = await submitPreview(request, job_id, result.result_id, subDestination);
		expect(
			preview.full_path,
			'preview.full_path must be rooted under the sub-allowed destination',
		).toContain(subDestination);
	});
});
