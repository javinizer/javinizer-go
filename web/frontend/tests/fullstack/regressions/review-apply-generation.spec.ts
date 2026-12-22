import { expect, test, type APIRequestContext } from '@playwright/test';
import { rm } from 'node:fs/promises';
import { join } from 'node:path';
import type { BatchJobResponse, OrganizeRequest } from '../../../src/lib/api/types';
import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	DEST_PLACEHOLDER,
	loginAgainstRealBackend,
	seedInputFiles,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

async function readJob(request: APIRequestContext, jobId: string): Promise<BatchJobResponse> {
	const r = await request.get(`${BACKEND_BASE}/api/v1/batch/${jobId}?include_data=true`);
	expect(r.status(), await r.text()).toBe(200);
	return r.json() as Promise<BatchJobResponse>;
}
async function waitForFailedApply(
	request: APIRequestContext,
	jobId: string,
	generation: number,
	source: string,
) {
	await expect
		.poll(
			async () => {
				const s = await readJob(request, jobId);
				return {
					generation: s.apply_generation,
					status: s.status,
					fileStatus: s.results[source]?.status,
				};
			},
			{ timeout: 30_000 },
		)
		.toEqual({ generation, status: 'completed', fileStatus: 'failed' });
	const snapshot = await readJob(request, jobId);
	expect(snapshot.results[source].error && snapshot.results[source].movie).toBeTruthy();
	return snapshot;
}

test('copied recovery receipt sends its original generation and the real server rejects it after a competing apply', async ({
	page,
	context,
	browser,
	baseURL,
	request,
}) => {
	await loginAgainstRealBackend(request);
	const filename = 'GOOD-981.mp4';
	const source = join(DEFAULT_INPUT_DIR, filename);
	await seedInputFiles([filename]);
	const jobId = await submitScrape(request, { files: [source] });
	await waitForJobCompletion(request, jobId, { expectStatus: 'completed' });
	const destination = join(DEFAULT_OUTPUT_DIR, `receipt-${jobId}`);
	const key = `javinizer.review.applyRecovery.${jobId}`;
	const endpoint = `/api/v1/batch/${jobId}/organize`;
	const otherContext = await browser.newContext({
		baseURL,
		storageState: await context.storageState(),
	});
	try {
		await page.goto(`/review/${jobId}?view=detail`);
		await page.getByLabel('File operation', { exact: true }).selectOption('copy');
		await page.getByPlaceholder(DEST_PLACEHOLDER).fill(destination);
		await page.getByRole('checkbox', { name: /Skip NFO Generation/ }).check();
		await page.getByRole('checkbox', { name: /Skip Media Download/ }).check();
		await rm(source);
		const acceptedP = page.waitForResponse(
			(r) => new URL(r.url()).pathname === endpoint && r.request().method() === 'POST',
		);
		await page
			.getByRole('button', { name: /^Organize 1 File$/ })
			.first()
			.click();
		const response = await acceptedP;
		expect(response.status(), await response.text()).toBe(200);
		const receipt = (await response.json()) as { apply_generation: number };
		expect(Number.isSafeInteger(receipt.apply_generation) && receipt.apply_generation > 0).toBe(
			true,
		);
		const originalRequest = response.request().postDataJSON() as OrganizeRequest;
		expect(originalRequest).not.toHaveProperty('expected_apply_generation');
		expect(originalRequest).toMatchObject({
			destination,
			copy_only: true,
			skip_nfo: true,
			skip_download: true,
		});
		const failedSnapshot = await waitForFailedApply(
			request,
			jobId,
			receipt.apply_generation,
			source,
		);
		await expect(page.getByRole('button', { name: 'Retry Failed', exact: true })).toBeEnabled();
		const originalRecord = await page.evaluate((k) => sessionStorage.getItem(k), key);
		expect(JSON.parse(originalRecord!)).toMatchObject({
			acceptedApplyGeneration: receipt.apply_generation,
			organizeOperation: 'copy',
			destination,
		});

		const clone = await otherContext.newPage();
		let staleReads = 0;
		await clone.route(`**/api/v1/batch/${jobId}?include_data=true`, async (route) => {
			expect(route.request().method()).toBe('GET');
			staleReads += 1;
			await route.fulfill({ json: failedSnapshot });
		});
		await clone.goto(`/review/${jobId}?view=detail`);
		expect(await clone.evaluate((k) => sessionStorage.getItem(k), key)).toBeNull();
		await clone.evaluate(({ k, r }) => sessionStorage.setItem(k, r!), {
			k: key,
			r: originalRecord,
		});
		await clone.reload();
		const retry = clone.getByRole('button', { name: 'Retry Failed', exact: true });
		await expect(retry).toBeEnabled();
		expect(staleReads).toBeGreaterThanOrEqual(2);

		const competing = await otherContext.request.post(endpoint, {
			data: { ...originalRequest, retry_file_paths: [source] },
		});
		expect(competing.status(), await competing.text()).toBe(200);
		const newerReceipt = (await competing.json()) as { apply_generation: number };
		expect(
			Number.isSafeInteger(newerReceipt.apply_generation) &&
				newerReceipt.apply_generation > receipt.apply_generation,
		).toBe(true);
		const beforeRejection = await waitForFailedApply(
			request,
			jobId,
			newerReceipt.apply_generation,
			source,
		);
		await expect(retry).toBeEnabled();
		const rejectedP = clone.waitForResponse(
			(r) => new URL(r.url()).pathname === endpoint && r.request().method() === 'POST',
		);
		await retry.click();
		const rejected = await rejectedP;
		expect(rejected.request().postDataJSON()).toEqual({
			...originalRequest,
			retry_file_paths: [source],
			expected_apply_generation: receipt.apply_generation,
		});
		expect(rejected.status(), await rejected.text()).toBe(409);
		expect(await rejected.json()).toMatchObject({ code: 'APPLY_GENERATION_MISMATCH' });
		await expect.poll(() => clone.evaluate((k) => sessionStorage.getItem(k), key)).toBeNull();
		await expect(retry.and(clone.locator(':enabled'))).toHaveCount(0);
		await clone.reload();
		await expect(clone.getByRole('tab', { name: /^Failed/ })).toHaveAttribute(
			'aria-selected',
			'true',
		);
		await expect(retry.and(clone.locator(':enabled'))).toHaveCount(0);
		expect(await clone.evaluate((k) => sessionStorage.getItem(k), key)).toBeNull();
		expect(await page.evaluate((k) => sessionStorage.getItem(k), key)).toBe(originalRecord);
		const after = await readJob(request, jobId);
		expect(after.apply_generation).toBe(newerReceipt.apply_generation);
		expect(after.results).toEqual(beforeRejection.results);
		expect(after.operation_count).toBe(beforeRejection.operation_count);
		expect(after.apply_plan).toEqual(beforeRejection.apply_plan);
	} finally {
		await otherContext.close();
		await rm(source, { force: true });
		await rm(destination, { recursive: true, force: true });
	}
});
