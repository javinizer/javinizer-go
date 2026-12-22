import { execFileSync, spawn, type ChildProcess } from 'node:child_process';
import { resolve } from 'node:path';
import { expect, test, type APIRequestContext } from '@playwright/test';
import { BACKEND_BASE, loginAgainstRealBackend } from '../helpers';

const RESTART_PORT = 18081;
const RESTART_BASE = `http://127.0.0.1:${RESTART_PORT}`;
const REPO_ROOT = resolve(process.cwd(), '../..');

async function restartWithBackend(): Promise<ChildProcess> {
	try {
		const pids = execFileSync('lsof', ['-ti', `:${RESTART_PORT}`], { encoding: 'utf8' })
			.trim()
			.split('\n')
			.filter(Boolean);
		for (const pid of pids) {
			try {
				process.kill(Number(pid), 'SIGKILL');
			} catch {}
		}
		if (pids.length) await new Promise((r) => setTimeout(r, 500));
	} catch {}
	const child = spawn('go', ['run', './cmd/javinizer-e2e'], {
		cwd: REPO_ROOT,
		detached: true,
		env: {
			...process.env,
			JAVINIZER_E2E_PORT: String(RESTART_PORT),
			JAVINIZER_E2E_AUTH: 'true',
			JAVINIZER_E2E_USERNAME: 'admin',
			JAVINIZER_E2E_PASSWORD: 'adminpassword123',
		},
		stdio: 'ignore',
	});
	const deadline = Date.now() + 90_000;
	while (Date.now() < deadline) {
		try {
			if ((await fetch(`${RESTART_BASE}/health`)).ok) return child;
		} catch {}
		await new Promise((r) => setTimeout(r, 500));
	}
	throw new Error(`restarted backend at ${RESTART_BASE} did not become ready`);
}

async function loginCookie(api: APIRequestContext, remember_me: boolean) {
	const resp = await api.post(`${BACKEND_BASE}/api/v1/auth/login`, {
		data: { username: 'admin', password: 'adminpassword123', remember_me },
	});
	expect(resp.ok()).toBeTruthy();
	const match = /javinizer_session=([^;]+)/.exec(resp.headers()['set-cookie'] ?? '');
	expect(match).toBeTruthy();
	return `javinizer_session=${match![1]}`;
}

test.describe('Login persistency: Remember me survives server restart', () => {
	test.setTimeout(120_000);
	let restarted: ChildProcess | undefined;
	test.afterEach(() => {
		if (restarted?.pid !== undefined) {
			try {
				process.kill(-restarted.pid, 'SIGKILL');
			} catch {}
		}
		restarted = undefined;
	});

	for (const [name, remember] of [
		['a remember-me session authenticates against a freshly-started backend', true],
		['a non-remember-me session does NOT survive server restart', false],
	] as const) {
		test(name, async ({ request }) => {
			await loginAgainstRealBackend(request);
			const Cookie = await loginCookie(request, remember);
			if (remember)
				expect(
					(
						await (
							await request.get(`${BACKEND_BASE}/api/v1/auth/status`, { headers: { Cookie } })
						).json()
					).authenticated,
				).toBe(true);
			restarted = await restartWithBackend();
			const status = await request.get(`${RESTART_BASE}/api/v1/auth/status`, {
				headers: { Cookie },
			});
			expect(status.ok()).toBeTruthy();
			const body = await status.json();
			expect(body.authenticated).toBe(remember);
			if (remember) {
				expect(body.username).toBe('admin');
				expect(
					(await request.get(`${RESTART_BASE}/api/v1/batch`, { headers: { Cookie } })).ok(),
				).toBeTruthy();
			}
		});
	}
});
