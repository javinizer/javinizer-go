import type { APIRequestContext } from '@playwright/test';
import { expect } from '@playwright/test';
import { BACKEND_BASE } from './api';
import {
	type BatchJobResponse,
	type FileResult,
	type JobStatus,
	type WaitForJobOptions,
} from './types';

export const TERMINAL_JOB_STATUSES: readonly JobStatus[] = [
	'completed',
	'failed',
	'cancelled',
	'organized',
	'reverted',
];

export async function waitForJobCompletion(
	api: APIRequestContext,
	jobId: string,
	opts: WaitForJobOptions = {},
): Promise<BatchJobResponse> {
	const timeoutMs = opts.timeoutMs ?? 30_000;
	const expected = opts.expectStatus;
	const deadline = Date.now() + timeoutMs;
	let lastStatus: JobStatus | string = 'pending';

	while (Date.now() < deadline) {
		const resp = await api.get(`${BACKEND_BASE}/api/v1/batch/${jobId}?include_data=true`);
		expect(resp.ok(), `GET /batch/${jobId} failed: ${resp.status()}`).toBeTruthy();
		const job = (await resp.json()) as BatchJobResponse;
		lastStatus = job.status;
		if (TERMINAL_JOB_STATUSES.includes(job.status)) {
			if (expected && job.status !== expected) {
				throw new Error(
					`expected job status ${expected}, got ${job.status} — job: ${JSON.stringify(job, null, 2)}`,
				);
			}
			return job;
		}
		await new Promise((resolve) => setTimeout(resolve, 500));
	}
	throw new Error(
		`job ${jobId} did not reach terminal status within ${timeoutMs}ms (last status: ${lastStatus})`,
	);
}

export async function waitForFileResultStatus(
	api: APIRequestContext,
	jobId: string,
	expectedStatus: string,
	opts: WaitForJobOptions = {},
): Promise<FileResult> {
	const timeoutMs = opts.timeoutMs ?? 30_000;
	const deadline = Date.now() + timeoutMs;
	let lastResult: FileResult | undefined;
	while (Date.now() < deadline) {
		const resp = await api.get(`${BACKEND_BASE}/api/v1/batch/${jobId}?include_data=true`);
		expect(resp.ok(), `GET /batch/${jobId} failed: ${resp.status()}`).toBeTruthy();
		const job = (await resp.json()) as BatchJobResponse;
		try {
			lastResult = soleResult(job).result;
		} catch {
			throw new Error(`job ${jobId} has no file results to poll`);
		}
		if (lastResult.status === expectedStatus) {
			return lastResult;
		}
		if (TERMINAL_JOB_STATUSES.includes(job.status) && lastResult.status !== expectedStatus) {
			return lastResult;
		}
		await new Promise((resolve) => setTimeout(resolve, 200));
	}
	throw new Error(`
		job ${jobId} per-file result did not reach status ${expectedStatus} within ${timeoutMs}ms
		(last per-file status: ${lastResult?.status ?? 'unknown'})
	`);
}

export function soleResult(job: BatchJobResponse): { filePath: string; result: FileResult } {
	const entries = Object.entries(job.results);
	if (entries.length !== 1) {
		throw new Error(
			`expected exactly 1 result, got ${entries.length}: ${JSON.stringify(job.results, null, 2)}`,
		);
	}
	const [filePath, result] = entries[0];
	return { filePath, result };
}
