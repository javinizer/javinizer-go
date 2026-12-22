import { mkdirSync } from 'node:fs';
import { writeFile } from 'node:fs/promises';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

import { test as setupTest, expect } from '@playwright/test';

import { ensureFixtureDirs } from './helpers/fixtures';
import { installOfflineEvidenceBrowserGuard } from './helpers/offline-evidence-browser.cjs';

const STORAGE_DIR = dirname(fileURLToPath(import.meta.url));
const STORAGE_PATH = resolve(STORAGE_DIR, '.auth', 'auth-state.json');

setupTest(
	'authenticate against real backend and save storage state',
	async ({ browser, baseURL, request }) => {
		await ensureFixtureDirs();

		for (let i = 0; i < 40; i++) {
			try {
				if ((await request.get('/health')).ok()) break;
			} catch {}
			await new Promise((resolve) => setTimeout(resolve, 500));
		}

		const statusResp = await request.get('/api/v1/auth/status');
		expect(statusResp.ok()).toBeTruthy();
		const statusJson = await statusResp.json();
		expect(statusJson.initialized, 'e2e backend must auto-initialize auth user').toBeTruthy();

		const loginResp = await request.post('/api/v1/auth/login', {
			data: { username: 'admin', password: 'adminpassword123' },
			maxRedirects: 0,
		});
		expect(
			loginResp.ok(),
			`login against real backend failed: ${loginResp.status()} ${await loginResp.text()}`,
		).toBeTruthy();
		const loginJson = await loginResp.json();
		expect(loginJson.authenticated).toBeTruthy();

		for (const actress of process.env.JAVINIZER_E2E_OFFLINE_EVIDENCE === 'true'
			? []
			: [
					{ dmm_id: 1, first_name: 'Test', last_name: 'Actor' },
					{ dmm_id: 2, first_name: 'Asahi', last_name: 'Serina', japanese_name: '朝日芹奈' },
				]) {
			const actressResp = await request.post('/api/v1/actresses', { data: actress });
			expect(
				actressResp.ok(),
				`e2e actress fixture failed: ${actressResp.status()} ${await actressResp.text()}`,
			).toBeTruthy();
			const actressJson = await actressResp.json();
			expect(actressJson.verified, 'e2e actress fixture must be verified').toBeTruthy();
		}

		const setCookieHeader = loginResp.headers()['set-cookie'] ?? '';
		const cookies = parseSetCookieHeader(
			setCookieHeader,
			new URL(baseURL ?? 'http://localhost:5175'),
		);

		if (cookies.length === 0) {
			throw new Error(
				`Expected Set-Cookie on login response but got empty header — backend may not be returning a session cookie. Headers: ${JSON.stringify(loginResp.headers())}`,
			);
		}

		const context = await browser.newContext({ baseURL, serviceWorkers: 'block' });
		if (process.env.JAVINIZER_E2E_OFFLINE_EVIDENCE === 'true') {
			await installOfflineEvidenceBrowserGuard(context);
		}
		await context.addCookies(cookies);

		const page = await context.newPage();
		await page.goto('');
		await page.waitForLoadState('domcontentloaded');

		mkdirSync(dirname(STORAGE_PATH), { recursive: true });

		const state = await context.storageState();
		await writeFile(STORAGE_PATH, JSON.stringify(state));
		await context.close();
	},
);

function parseSetCookieHeader(
	header: string,
	url: URL,
): Array<{ name: string; value: string; domain: string; path: string }> {
	if (!header) return [];

	const first = header.split(';')[0]?.trim() ?? '';
	const eq = first.indexOf('=');
	if (eq <= 0) return [];

	const name = first.slice(0, eq).trim();
	const value = first.slice(eq + 1).trim();
	if (!name) return [];

	return [{ name, value, domain: url.hostname, path: '/' }];
}
