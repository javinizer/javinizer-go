import { expect, test } from '@playwright/test';
import { existsSync, readdirSync, statSync } from 'node:fs';
import { join } from 'node:path';
import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	loginAgainstRealBackend,
	seedInputFiles,
	submitOrganize,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

test.describe('Organize: real apply phase creates destination + subfolder on disk', () => {
	test('POST /batch/:id/organize returns 200 + "Organization started" message', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, jobId);
		const resp = await request.post(`${BACKEND_BASE}/api/v1/batch/${jobId}/organize`, {
			data: {
				destination: `${DEFAULT_OUTPUT_DIR}/organize-api-${Date.now()}`,
				operation_mode: 'organize',
				copy_only: false,
			},
			failOnStatusCode: false,
		});
		expect(resp.status()).toBe(200);
		expect((await resp.json()).message).toBe('Organization started');
	});

	test('organize creates the requested destination + the template-resolved subfolder on disk', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		await seedInputFiles(['GOOD-001.mp4']);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, jobId);
		const destination = `${DEFAULT_OUTPUT_DIR}/organize-disk-${Date.now()}`;
		expect(existsSync(destination)).toBeFalsy();
		await submitOrganize(request, jobId, destination);
		await waitForJobCompletion(request, jobId, { timeoutMs: 30_000 });
		await expect.poll(() => existsSync(destination), { timeout: 30_000 }).toBeTruthy();
		expect(readdirSync(destination)).toContain('GOOD-001');
		expect(statSync(join(destination, 'GOOD-001')).isDirectory()).toBeTruthy();
	});

	test('job.destination persists the caller-supplied destination through the organize enqueue', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, jobId);
		const destination = `${DEFAULT_OUTPUT_DIR}/organize-dest-${Date.now()}`;
		await submitOrganize(request, jobId, destination);
		expect(
			(await (await request.get(`${BACKEND_BASE}/api/v1/batch/${jobId}?include_data=true`)).json())
				.destination,
		).toBe(destination);
	});
});
