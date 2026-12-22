import type { APIRequestContext } from '@playwright/test';
import { expect } from '@playwright/test';
import {
	type AuthLoginResponse,
	type OperationListResponse,
	type OrganizePreviewResponse,
	type SubmitScrapeOptions,
} from './types';

export const BACKEND_BASE = process.env.E2E_BACKEND_BASE ?? 'http://127.0.0.1:18080';

export async function loginAgainstRealBackend(api: APIRequestContext): Promise<AuthLoginResponse> {
	const resp = await api.post(`${BACKEND_BASE}/api/v1/auth/login`, {
		data: { username: 'admin', password: 'adminpassword123' },
	});
	expect(
		resp.ok(),
		`login against real backend failed: ${resp.status()} ${await resp.text()}`,
	).toBeTruthy();
	const body = (await resp.json()) as AuthLoginResponse;
	expect(body.authenticated, 'login response must confirm authenticated=true').toBeTruthy();
	return body;
}

export async function submitScrape(
	api: APIRequestContext,
	opts: SubmitScrapeOptions,
): Promise<string> {
	const resp = await api.post(`${BACKEND_BASE}/api/v1/batch/scrape`, {
		data: {
			files: opts.files,
			selected_scrapers: opts.selectedScrapers ?? ['e2emock'],
			destination: opts.destination ?? '/tmp/javinizer-e2e-output',
			operation_mode: opts.operationMode ?? 'organize',
			update: opts.update ?? false,
		},
	});
	expect(
		resp.ok(),
		`POST /batch/scrape failed: ${resp.status()} ${await resp.text()}`,
	).toBeTruthy();
	const body = await resp.json();
	expect(body.job_id, 'scrape response must include job_id').toBeTruthy();
	return body.job_id as string;
}

export async function submitPreview(
	api: APIRequestContext,
	jobId: string,
	resultId: string,
	destination: string = '/tmp/javinizer-e2e-output',
): Promise<OrganizePreviewResponse> {
	const resp = await api.post(`${BACKEND_BASE}/api/v1/batch/${jobId}/results/${resultId}/preview`, {
		data: { destination, operation_mode: 'organize' },
	});
	expect(resp.ok(), `POST preview failed: ${resp.status()} ${await resp.text()}`).toBeTruthy();
	return (await resp.json()) as OrganizePreviewResponse;
}

export async function submitOrganize(
	api: APIRequestContext,
	jobId: string,
	destination: string,
): Promise<void> {
	const resp = await api.post(`${BACKEND_BASE}/api/v1/batch/${jobId}/organize`, {
		data: { destination, operation_mode: 'organize', copy_only: false },
	});
	expect(resp.ok(), `POST organize failed: ${resp.status()} ${await resp.text()}`).toBeTruthy();
}

export async function fetchJobOperations(
	api: APIRequestContext,
	jobId: string,
): Promise<OperationListResponse> {
	const resp = await api.get(`${BACKEND_BASE}/api/v1/jobs/${jobId}/operations`);
	expect(
		resp.ok(),
		`GET /jobs/${jobId}/operations failed: ${resp.status()} ${await resp.text()}`,
	).toBeTruthy();
	return (await resp.json()) as OperationListResponse;
}
