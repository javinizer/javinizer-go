import { test, expect, type APIRequestContext } from '@playwright/test';

import { BACKEND_BASE, loginAgainstRealBackend } from '../helpers';

test.describe('Health: GET /health reports real registry + version metadata', () => {
	test('unauthenticated GET /health returns 200 with status=ok + scrapers list including e2emock', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		const resp = await request.get(`${BACKEND_BASE}/health`);
		expect(resp.ok(), `GET /health must return 2xx, got ${resp.status()}`).toBeTruthy();

		const body = await resp.json();
		expect(body.status, 'health.status must be "ok" when the server is wired').toBe('ok');

		expect(Array.isArray(body.scrapers), 'health.scrapers must be an array').toBeTruthy();
		expect(body.scrapers, 'health.scrapers must include the e2emock entry').toContain('e2emock');
		expect(
			body.scrapers,
			'health.scrapers must contain ONLY e2emock in the e2e setup',
		).toHaveLength(1);

		expect(body.version, 'health.version must be non-empty').toBeTruthy();
		expect(body.commit, 'health.commit must be non-empty').toBeTruthy();
		expect(body.build_date, 'health.build_date must be non-empty').toBeTruthy();
	});

	test('GET /health is reachable via the real Vite proxy from the browser context', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);

		const resp = await request.get('/health');
		expect(resp.ok(), `proxied /health must return 2xx, got ${resp.status()}`).toBeTruthy();
		const body = await resp.json();
		expect(body.status).toBe('ok');
	});
});
