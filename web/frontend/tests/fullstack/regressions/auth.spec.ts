import { test, expect, type APIRequestContext } from '@playwright/test';

import { BACKEND_BASE, loginAgainstRealBackend } from '../helpers';
import { DEFAULT_INPUT_DIR } from '../helpers/fixtures';

test.describe('Auth: real auth manager + middleware enforce auth on protected endpoints', () => {
	test('POST /api/v1/batch/scrape without a session cookie returns 401 + authentication required', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		const resp = await request.post(`${BACKEND_BASE}/api/v1/batch/scrape`, {
			data: { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`], selected_scrapers: ['e2emock'] },
			failOnStatusCode: false,
			headers: { Cookie: '' },
		});

		expect(resp.status(), 'unauthenticated scrape must return 401, not silently succeed').toBe(401);
		const body = await resp.json();
		expect(body.error, 'error message must be the canonical "authentication required"').toBe(
			'authentication required',
		);
	});

	test('GET /api/v1/auth/status (unauthenticated) reports the bootstrapped admin user is initialized', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		const resp = await request.get(`${BACKEND_BASE}/api/v1/auth/status`, {
			headers: { Cookie: '' },
		});
		expect(resp.ok()).toBeTruthy();
		const body = await resp.json();
		expect(body.initialized, 'e2e backend must auto-initialize the admin user').toBeTruthy();
		expect(
			body.authenticated,
			'unauthenticated /auth/status must report authenticated=false',
		).toBeFalsy();
	});

	test('POST /api/v1/auth/login with admin/adminpassword123 returns authenticated=true + sets a session cookie', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		const resp = await request.post(`${BACKEND_BASE}/api/v1/auth/login`, {
			data: { username: 'admin', password: 'adminpassword123' },
			headers: { Cookie: '' },
			failOnStatusCode: false,
		});
		expect(
			resp.ok(),
			`login must succeed with valid credentials, got ${resp.status()}`,
		).toBeTruthy();
		const body = await resp.json();
		expect(body.authenticated, 'login response must confirm authenticated=true').toBeTruthy();
		expect(body.username, 'login response must echo the username').toBe('admin');

		const setCookie = resp.headers()['set-cookie'] ?? '';
		expect(setCookie, 'login must set a session cookie via Set-Cookie header').toBeTruthy();
		expect(setCookie.toLowerCase(), 'session cookie must be HttpOnly (XSS protection)').toContain(
			'httponly',
		);
	});

	test('POST /api/v1/auth/login with WRONG password does not authenticate', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		const resp = await request.post(`${BACKEND_BASE}/api/v1/auth/login`, {
			data: { username: 'admin', password: 'wrong-password' },
			headers: { Cookie: '' },
			failOnStatusCode: false,
		});
		expect(resp.status(), 'wrong password must not return 2xx').toBe(401);

		const body = await resp.json().catch(() => ({}));
		expect(body.authenticated, 'wrong-password login must not report authenticated=true').not.toBe(
			true,
		);
	});

	test('authenticated POST /api/v1/batch/scrape (using storageState cookie) succeeds with 200 + job_id', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const resp = await request.post(`${BACKEND_BASE}/api/v1/batch/scrape`, {
			data: { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`], selected_scrapers: ['e2emock'] },
			failOnStatusCode: false,
		});
		expect(resp.status(), 'authenticated scrape must return 200').toBe(200);
		const body = await resp.json();
		expect(body.job_id, 'authenticated scrape must return a job_id').toBeTruthy();
	});
});
