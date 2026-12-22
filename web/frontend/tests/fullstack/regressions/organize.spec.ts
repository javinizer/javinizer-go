import { test, expect, type APIRequestContext } from '@playwright/test';
import { existsSync, readdirSync, statSync } from 'node:fs';
import { join } from 'node:path';

import {
	BACKEND_BASE,
	loginAgainstRealBackend,
	submitScrape,
	submitOrganize,
	waitForJobCompletion,
	soleResult,
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	seedInputFiles,
} from '../helpers';

test.describe('Organize: real apply phase creates destination + subfolder on disk', () => {
	test('POST /batch/:id/organize returns 200 + "Organization started" message', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		const resp = await request.post(`${BACKEND_BASE}/api/v1/batch/${job_id}/organize`, {
			data: {
				destination: `${DEFAULT_OUTPUT_DIR}/organize-api-${Date.now()}`,
				operation_mode: 'organize',
				copy_only: false,
			},
			failOnStatusCode: false,
		});
		expect(resp.status(), 'organize endpoint must return 200 on enqueue').toBe(200);
		const body = await resp.json();
		expect(
			body.message,
			'organize response must carry the canonical "Organization started" message',
		).toBe('Organization started');
	});

	test('organize creates the requested destination + the template-resolved subfolder on disk', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		await seedInputFiles(['GOOD-001.mp4']);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		const destination = `${DEFAULT_OUTPUT_DIR}/organize-disk-${Date.now()}`;
		expect(existsSync(destination), 'precondition: destination must not pre-exist').toBeFalsy();

		await submitOrganize(request, job_id, destination);

		await waitForJobCompletion(request, job_id, { timeoutMs: 30_000 });

		await expect
			.poll(() => existsSync(destination), {
				message: 'destination directory must appear while the apply phase runs',
				timeout: 30_000,
			})
			.toBeTruthy();
		const entries = readdirSync(destination);
		expect(entries, 'destination must contain a per-movie subfolder').toContain('GOOD-001');

		const subfolder = join(destination, 'GOOD-001');
		expect(
			statSync(subfolder).isDirectory(),
			'per-movie subfolder must be a directory',
		).toBeTruthy();
	});

	test('job.destination persists the caller-supplied destination through the organize enqueue', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);

		const destination = `${DEFAULT_OUTPUT_DIR}/organize-dest-${Date.now()}`;
		await submitOrganize(request, job_id, destination);

		const resp = await request.get(`${BACKEND_BASE}/api/v1/batch/${job_id}?include_data=true`);
		expect(resp.ok()).toBeTruthy();
		const job = await resp.json();
		expect(job.destination, 'job.destination must match the caller-supplied value').toBe(
			destination,
		);
	});
});
