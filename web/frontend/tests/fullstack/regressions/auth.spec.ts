import { expect, test } from '@playwright/test';
import { BACKEND_BASE, DEFAULT_INPUT_DIR, loginAgainstRealBackend } from '../helpers';

const scrapeData = { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`], selected_scrapers: ['e2emock'] };

test.describe('Auth: real auth manager + middleware enforce auth on protected endpoints', () => {
	test('POST /api/v1/batch/scrape without a session cookie returns 401 + authentication required', async ({
		request,
	}) => {
		const resp = await request.post(`${BACKEND_BASE}/api/v1/batch/scrape`, {
			data: scrapeData,
			failOnStatusCode: false,
			headers: { Cookie: '' },
		});
		expect(resp.status()).toBe(401);
		expect((await resp.json()).error).toBe('authentication required');
	});

	test('GET /api/v1/auth/status (unauthenticated) reports the bootstrapped admin user is initialized', async ({
		request,
	}) => {
		const resp = await request.get(`${BACKEND_BASE}/api/v1/auth/status`, {
			headers: { Cookie: '' },
		});
		expect(resp.ok()).toBeTruthy();
		expect(await resp.json()).toMatchObject({ initialized: true, authenticated: false });
	});

	test('POST /api/v1/auth/login with admin/adminpassword123 returns authenticated=true + sets a session cookie', async ({
		request,
	}) => {
		const resp = await request.post(`${BACKEND_BASE}/api/v1/auth/login`, {
			data: { username: 'admin', password: 'adminpassword123' },
			headers: { Cookie: '' },
			failOnStatusCode: false,
		});
		expect(resp.ok()).toBeTruthy();
		expect(await resp.json()).toMatchObject({ authenticated: true, username: 'admin' });
		expect((resp.headers()['set-cookie'] ?? '').toLowerCase()).toContain('httponly');
	});

	test('POST /api/v1/auth/login with WRONG password does not authenticate', async ({ request }) => {
		const resp = await request.post(`${BACKEND_BASE}/api/v1/auth/login`, {
			data: { username: 'admin', password: 'wrong-password' },
			headers: { Cookie: '' },
			failOnStatusCode: false,
		});
		expect(resp.status()).toBe(401);
		expect((await resp.json().catch(() => ({}))).authenticated).not.toBe(true);
	});

	test('authenticated POST /api/v1/batch/scrape (using storageState cookie) succeeds with 200 + job_id', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const resp = await request.post(`${BACKEND_BASE}/api/v1/batch/scrape`, {
			data: scrapeData,
			failOnStatusCode: false,
		});
		expect(resp.status()).toBe(200);
		expect((await resp.json()).job_id).toBeTruthy();
	});
});
