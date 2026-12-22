import { spawn, type ChildProcess } from 'node:child_process';
import { resolve } from 'node:path';
import { test, expect, type APIRequestContext } from '@playwright/test';
import { BACKEND_BASE, loginAgainstRealBackend } from '../helpers';

const RESTART_PORT = 18081;
const RESTART_BASE = `http://127.0.0.1:${RESTART_PORT}`;
const REPO_ROOT = resolve(process.cwd(), '../..');

async function freeRestartPort(): Promise<void> {
	const { execFileSync } = await import('node:child_process');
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
}

function spawnRestartBackend(): ChildProcess {
	return spawn('go', ['run', './cmd/javinizer-e2e'], {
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
}

function killRestartBackend(child: ChildProcess | undefined): void {
	if (!child || child.pid === undefined) return;
	try {
		process.kill(-child.pid, 'SIGKILL');
	} catch {}
}

async function waitForBackendReady(base: string, timeoutMs = 90_000): Promise<void> {
	const deadline = Date.now() + timeoutMs;
	while (Date.now() < deadline) {
		try {
			const resp = await fetch(`${base}/health`);
			if (resp.ok) return;
		} catch {}
		await new Promise((r) => setTimeout(r, 500));
	}
	throw new Error(`restarted backend at ${base} did not become ready within ${timeoutMs}ms`);
}

async function loginAndCaptureCookie(api: APIRequestContext): Promise<string> {
	const resp = await api.post(`${BACKEND_BASE}/api/v1/auth/login`, {
		data: { username: 'admin', password: 'adminpassword123', remember_me: true },
	});
	expect(resp.ok(), `login failed: ${resp.status()}`).toBeTruthy();
	const setCookie = resp.headers()['set-cookie'];
	expect(setCookie, 'login must set a session cookie').toBeTruthy();
	const match = /javinizer_session=([^;]+)/.exec(setCookie);
	expect(match, 'the cookie must be javinizer_session').toBeTruthy();
	return match![1];
}

test.describe('Login persistency: Remember me survives server restart', () => {
	test.setTimeout(120_000);
	let restartedBackend: ChildProcess | undefined;

	test.afterEach(() => {
		killRestartBackend(restartedBackend);
		restartedBackend = undefined;
	});

	test('a remember-me session authenticates against a freshly-started backend', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const cookieValue = await loginAndCaptureCookie(request);

		const originalStatus = await request.get(`${BACKEND_BASE}/api/v1/auth/status`, {
			headers: { Cookie: `javinizer_session=${cookieValue}` },
		});
		expect(originalStatus.ok()).toBeTruthy();
		const originalBody = await originalStatus.json();
		expect(originalBody.authenticated, 'session must be valid on the original backend').toBe(true);

		await freeRestartPort();
		restartedBackend = spawnRestartBackend();

		await waitForBackendReady(RESTART_BASE);

		const restartedStatus = await request.get(`${RESTART_BASE}/api/v1/auth/status`, {
			headers: { Cookie: `javinizer_session=${cookieValue}` },
		});
		expect(
			restartedStatus.ok(),
			`auth/status on restarted backend failed: ${restartedStatus.status()}`,
		).toBeTruthy();
		const restartedBody = await restartedStatus.json();
		expect(restartedBody.authenticated, 'remember-me session must survive server restart').toBe(
			true,
		);
		expect(
			restartedBody.username,
			'the restarted backend must recognize the session username',
		).toBe('admin');

		const protectedResp = await request.get(`${RESTART_BASE}/api/v1/batch`, {
			headers: { Cookie: `javinizer_session=${cookieValue}` },
		});
		expect(
			protectedResp.ok(),
			'a protected endpoint must accept the persisted session',
		).toBeTruthy();
	});

	test('a non-remember-me session does NOT survive server restart', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const resp = await request.post(`${BACKEND_BASE}/api/v1/auth/login`, {
			data: { username: 'admin', password: 'adminpassword123', remember_me: false },
		});
		expect(resp.ok()).toBeTruthy();
		const setCookie = resp.headers()['set-cookie'];
		const match = /javinizer_session=([^;]+)/.exec(setCookie);
		expect(match).toBeTruthy();
		const cookieValue = match![1];

		await freeRestartPort();
		restartedBackend = spawnRestartBackend();
		await waitForBackendReady(RESTART_BASE);

		const restartedStatus = await request.get(`${RESTART_BASE}/api/v1/auth/status`, {
			headers: { Cookie: `javinizer_session=${cookieValue}` },
		});
		expect(restartedStatus.ok()).toBeTruthy();
		const restartedBody = await restartedStatus.json();
		expect(restartedBody.authenticated, 'ephemeral session must NOT survive restart').toBe(false);
	});
});
