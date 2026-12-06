/**
 * Frontend-only Playwright config.
 *
 * One of four test distinctions:
 *   1. Frontend-only  — this config. Mocked API (page.route), no backend.
 *      Fast, deterministic, CI-runnable. Serves the built static SPA via Vite
 *      preview (no unbundled dev transforms or dev-SSR proxy errors).
 *   2. Full e2e       — playwright.fullstack.config.ts. Real backend + real
 *      transport + real SQLite. CI-runnable (`make test-e2e-fullstack`).
 *   3. Static-flavor  — playwright.static.config.ts. Production adapter-static
 *      build embedded in the real Go binary (`make test-static-e2e`).
 *   4. Local-only     — test/e2e/live/. Real JAV sites over the public
 *      internet. Never in CI (`make test-e2e-live`, local dev only).
 *
 * What this config pins: pure frontend rendering + interaction logic with
 * the API fully mocked via page.route — component states, env-gated UI (e.g.
 * install_environment=desktop), error/empty/loading states, keyboard nav —
 * without the latency or non-determinism of a real backend. Specs MUST mock
 * every /api endpoint they touch (including /api/v1/auth/status) so no real
 * backend is required.
 *
 * Run with:
 *   make test-e2e-frontend
 *   # or directly:
 *   npx playwright test --config=playwright.frontend.config.ts
 */
import { defineConfig, devices } from '@playwright/test';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = fileURLToPath(new URL('.', import.meta.url));
const FRONTEND_DIR = process.env.E2E_FRONTEND_DIR ?? resolve(__dirname);
const FRONTEND_PORT = Number(process.env.E2E_VITE_PORT ?? 5176);
const PREVIEW_CMD = `npm run preview -- --port ${FRONTEND_PORT} --strictPort`;
const SERVER_CMD =
	process.env.E2E_SKIP_BUILD === '1' ? PREVIEW_CMD : `npm run build && ${PREVIEW_CMD}`;

export default defineConfig({
	testDir: './tests/frontend',
	timeout: 60_000,
	expect: { timeout: 15_000 },
	fullyParallel: true,
	workers: process.env.CI ? 4 : undefined,
	forbidOnly: !!process.env.CI,
	retries: process.env.CI ? 2 : 0,
	reporter: process.env.CI ? 'list' : [['list']],
	use: {
		baseURL: `http://localhost:${FRONTEND_PORT}`,
		trace: 'on-first-retry',
		video: 'retain-on-failure',
	},
	projects: [
		{
			name: 'chromium',
			use: { ...devices['Desktop Chrome'] },
		},
	],
	webServer: {
		command: SERVER_CMD,
		url: `http://localhost:${FRONTEND_PORT}`,
		cwd: FRONTEND_DIR,
		reuseExistingServer: !process.env.CI,
		timeout: 120_000,
	},
});
