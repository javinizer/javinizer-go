import { expect, type APIRequestContext } from '@playwright/test';
import { BACKEND_BASE } from './api';
import type { BatchJobResponse, FileResult, JobStatus, WaitForJobOptions } from './types';

export const TERMINAL_JOB_STATUSES: readonly JobStatus[] = [
	'completed',
	'failed',
	'cancelled',
	'organized',
	'reverted',
];

async function getJob(api: APIRequestContext, jobId: string): Promise<BatchJobResponse> {
	const resp = await api.get(`${BACKEND_BASE}/api/v1/batch/${jobId}?include_data=true`);
	expect(resp.ok(), `GET /batch/${jobId} failed: ${resp.status()}`).toBeTruthy();
	return (await resp.json()) as BatchJobResponse;
}

export async function waitForJobCompletion(
	api: APIRequestContext,
	jobId: string,
	opts: WaitForJobOptions = {},
): Promise<BatchJobResponse> {
	const timeoutMs = opts.timeoutMs ?? 30_000;
	const deadline = Date.now() + timeoutMs;
	let lastStatus = 'pending';
	while (Date.now() < deadline) {
		const job = await getJob(api, jobId);
		lastStatus = job.status;
		if (TERMINAL_JOB_STATUSES.includes(job.status)) {
			if (opts.expectStatus && job.status !== opts.expectStatus)
				throw new Error(`expected job status ${opts.expectStatus}, got ${job.status}`);
			return job;
		}
		await new Promise((r) => setTimeout(r, 500));
	}
	throw new Error(
		`job ${jobId} did not reach terminal status within ${timeoutMs}ms (last: ${lastStatus})`,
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
		const job = await getJob(api, jobId);
		lastResult = soleResult(job).result;
		if (lastResult.status === expectedStatus || TERMINAL_JOB_STATUSES.includes(job.status))
			return lastResult;
		await new Promise((r) => setTimeout(r, 200));
	}
	throw new Error(`job ${jobId} result did not reach ${expectedStatus} within ${timeoutMs}ms`);
}

export function soleResult(job: BatchJobResponse): { filePath: string; result: FileResult } {
	const entries = Object.entries(job.results);
	if (entries.length !== 1) throw new Error(`expected 1 result, got ${entries.length}`);
	const [filePath, result] = entries[0];
	return { filePath, result };
}
