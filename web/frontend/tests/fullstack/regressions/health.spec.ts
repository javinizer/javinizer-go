import { expect, test } from '@playwright/test';
import { BACKEND_BASE, loginAgainstRealBackend } from '../helpers';

test.describe('Health: GET /health reports real registry + version metadata', () => {
	test('unauthenticated GET /health returns 200 with status=ok + scrapers list including e2emock', async ({
		request,
	}) => {
		const resp = await request.get(`${BACKEND_BASE}/health`);
		expect(resp.ok()).toBeTruthy();
		const body = await resp.json();
		expect(body.status).toBe('ok');
		expect(body.scrapers).toEqual(['e2emock']);
		expect(body.version && body.commit && body.build_date).toBeTruthy();
	});

	test('GET /health is reachable via the real Vite proxy from the browser context', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const resp = await request.get('/health');
		expect(resp.ok()).toBeTruthy();
		expect((await resp.json()).status).toBe('ok');
	});
});
