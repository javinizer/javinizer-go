import { mkdirSync } from 'node:fs';
import { writeFile } from 'node:fs/promises';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { expect, test as setupTest } from '@playwright/test';
import { ensureFixtureDirs } from './helpers/fixtures';
import { installOfflineEvidenceBrowserGuard } from './helpers/offline-evidence-browser.cjs';

const STORAGE_PATH = resolve(dirname(fileURLToPath(import.meta.url)), '.auth', 'auth-state.json');

setupTest(
	'authenticate against real backend and save storage state',
	async ({ browser, baseURL, request }) => {
		await ensureFixtureDirs();
		for (let i = 0; i < 40; i++) {
			try {
				if ((await request.get('/health')).ok()) break;
			} catch {}
			await new Promise((r) => setTimeout(r, 500));
		}
		const status = await request.get('/api/v1/auth/status');
		expect(status.ok()).toBeTruthy();
		expect((await status.json()).initialized).toBeTruthy();
		const login = await request.post('/api/v1/auth/login', {
			data: { username: 'admin', password: 'adminpassword123' },
			maxRedirects: 0,
		});
		expect(login.ok(), `${login.status()} ${await login.text()}`).toBeTruthy();
		expect((await login.json()).authenticated).toBeTruthy();
		const actresses =
			process.env.JAVINIZER_E2E_OFFLINE_EVIDENCE === 'true'
				? []
				: [
						{ dmm_id: 1, first_name: 'Test', last_name: 'Actor' },
						{ dmm_id: 2, first_name: 'Asahi', last_name: 'Serina', japanese_name: '朝日芹奈' },
					];
		for (const data of actresses) {
			const r = await request.post('/api/v1/actresses', { data });
			expect(r.ok(), `${r.status()} ${await r.text()}`).toBeTruthy();
			expect((await r.json()).verified).toBeTruthy();
		}
		const first = (login.headers()['set-cookie'] ?? '').split(';')[0]?.trim() ?? '';
		const eq = first.indexOf('=');
		if (eq <= 0)
			throw new Error(
				`Expected Set-Cookie on login response, got: ${JSON.stringify(login.headers())}`,
			);
		const url = new URL(baseURL ?? 'http://localhost:5175');
		const context = await browser.newContext({ baseURL, serviceWorkers: 'block' });
		if (process.env.JAVINIZER_E2E_OFFLINE_EVIDENCE === 'true')
			await installOfflineEvidenceBrowserGuard(context);
		await context.addCookies([
			{
				name: first.slice(0, eq).trim(),
				value: first.slice(eq + 1).trim(),
				domain: url.hostname,
				path: '/',
			},
		]);
		const page = await context.newPage();
		await page.goto('');
		await page.waitForLoadState('domcontentloaded');
		mkdirSync(dirname(STORAGE_PATH), { recursive: true });
		await writeFile(STORAGE_PATH, JSON.stringify(await context.storageState()));
		await context.close();
	},
);
