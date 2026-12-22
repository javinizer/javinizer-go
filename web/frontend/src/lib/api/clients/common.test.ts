import { describe, it, expect, vi, afterEach, beforeEach } from 'vitest';

vi.mock('$app/environment', () => ({ browser: true }));

import { abortError, textResponse } from '../../../../test/harness/fetch';
import { getAPIBaseURL, BaseClient, SystemClient } from './common';

describe('getAPIBaseURL', () => {
	afterEach(() => vi.unstubAllEnvs());

	it.each([
		[true, 'http://localhost:8765', 'http://localhost:8765'],
		[false, 'http://localhost:8765', ''],
		[true, '', ''],
	])('DEV=%s VITE_API_URL=%j -> %j', (dev, url, want) => {
		vi.stubEnv('DEV', dev);
		vi.stubEnv('VITE_API_URL', url);
		expect(getAPIBaseURL()).toBe(want);
	});
});

describe('BaseClient.request lifecycle', () => {
	const client = new BaseClient('http://api.test');
	let fetchMock: ReturnType<typeof vi.fn>;
	const rejectOnAbort = (_url: string, init: RequestInit) =>
		new Promise((_res, rej) => {
			init.signal?.addEventListener('abort', () => rej(abortError()), { once: true });
		});

	beforeEach(() => {
		fetchMock = vi.fn();
		vi.stubGlobal('fetch', fetchMock);
		BaseClient.setSessionID(null);
	});
	afterEach(() => {
		vi.useRealTimers();
		vi.unstubAllGlobals();
		BaseClient.setSessionID(null);
	});

	it('forwards signal, preserves session header, and sets Content-Type only for non-FormData', async () => {
		fetchMock.mockResolvedValue(textResponse('{"ok":true}'));
		BaseClient.setSessionID('session-123');
		const controller = new AbortController();
		await expect(client.request('/batch', { signal: controller.signal })).resolves.toEqual({
			ok: true,
		});
		const [, init1] = fetchMock.mock.calls[0] as [string, RequestInit];
		expect(init1.credentials).toBe('same-origin');
		expect(init1.signal).toBe(controller.signal);
		expect(init1.headers).toEqual({
			'Content-Type': 'application/json',
			'X-Session-ID': 'session-123',
		});

		const form = new FormData();
		form.append('file', new Blob(['x']), 'dump.db');
		await client.request('/upload', { method: 'POST', body: form });
		const [, init2] = fetchMock.mock.calls[1] as [string, RequestInit];
		expect(init2.headers).toEqual({ 'X-Session-ID': 'session-123' });
		expect(init2.body).toBe(form);

		BaseClient.setSessionID(null);
		await client.request('/json', { method: 'POST', body: '{}' });
		const [, init3] = fetchMock.mock.calls[2] as [string, RequestInit];
		expect((init3.headers as Record<string, string>)['Content-Type']).toBe('application/json');
	});

	it('times out before headers, during stalled body, and before later caller cancel; clears on success', async () => {
		vi.useFakeTimers();
		fetchMock.mockImplementation(rejectOnAbort);
		const r1 = client.request('/slow', { timeoutMs: 10 });
		const a1 = expect(r1).rejects.toMatchObject({ name: 'ApiError', code: 'REQUEST_TIMEOUT' });
		await vi.advanceTimersByTimeAsync(10);
		await a1;
		expect(vi.getTimerCount()).toBe(0);

		let rejectBody: ((reason: unknown) => void) | undefined;
		fetchMock.mockImplementation((_url: string, init: RequestInit) => {
			const body = new Promise<string>((_res, rej) => {
				rejectBody = rej;
				init.signal?.addEventListener('abort', () => rej(abortError()), { once: true });
			});
			return Promise.resolve({ ok: true, text: () => body } as unknown as Response);
		});
		const r2 = client.request('/body-stall', { timeoutMs: 10 });
		const a2 = expect(r2).rejects.toMatchObject({ code: 'REQUEST_TIMEOUT' });
		await vi.advanceTimersByTimeAsync(10);
		await a2;
		expect(rejectBody).toBeDefined();
		expect(vi.getTimerCount()).toBe(0);

		fetchMock.mockImplementation(rejectOnAbort);
		const ctrl = new AbortController();
		const r3 = client.request('/timeout-first', { signal: ctrl.signal, timeoutMs: 10 });
		const a3 = expect(r3).rejects.toMatchObject({ code: 'REQUEST_TIMEOUT' });
		await vi.advanceTimersByTimeAsync(10);
		ctrl.abort();
		await a3;
		expect(vi.getTimerCount()).toBe(0);

		fetchMock.mockResolvedValue(textResponse('{"ok":true}'));
		await expect(client.request('/fast', { timeoutMs: 50 })).resolves.toEqual({ ok: true });
		expect(vi.getTimerCount()).toBe(0);
	});

	it.each(['headers', 'error-body'] as const)(
		'preserves caller cancellation during %s without relabeling as timeout',
		async (stage) => {
			vi.useFakeTimers();
			const controller = new AbortController();
			if (stage === 'headers') {
				fetchMock.mockImplementation(rejectOnAbort);
			} else {
				fetchMock.mockResolvedValue({
					ok: false,
					status: 500,
					statusText: 'Server Error',
					json: () =>
						controller.signal.aborted
							? Promise.reject(abortError())
							: new Promise((_res, rej) => {
									controller.signal.addEventListener('abort', () => rej(abortError()), {
										once: true,
									});
								}),
				} as unknown as Response);
			}
			const request = client.request('/cancel', { signal: controller.signal, timeoutMs: 50 });
			controller.abort();
			await expect(request).rejects.toMatchObject({ name: 'AbortError' });
			await vi.advanceTimersByTimeAsync(50);
			expect(vi.getTimerCount()).toBe(0);
		},
	);
});

describe('SystemClient.withSessionParam', () => {
	const client = new SystemClient('');
	let originalLocation: Location;
	beforeEach(() => {
		originalLocation = window.location;
		BaseClient.setSessionID(null);
	});
	afterEach(() => {
		Object.defineProperty(window, 'location', {
			value: originalLocation,
			writable: true,
			configurable: true,
		});
		BaseClient.setSessionID(null);
	});

	it.each([
		[
			'browser no-op',
			false,
			'abc',
			'http://localhost:8765/api/v1/temp/image?url=x',
			'http://localhost:8765/api/v1/temp/image?url=x',
		],
		[
			'non-api URL no-op',
			true,
			'abc',
			'https://example.com/image.jpg',
			'https://example.com/image.jpg',
		],
		['missing session no-op', true, null, '/api/v1/temp/image?url=x', '/api/v1/temp/image?url=x'],
		[
			'appends ?session=',
			true,
			'abc 123',
			'/api/v1/temp/posters/job/ID.jpg',
			'/api/v1/temp/posters/job/ID.jpg?session=abc%20123',
		],
		[
			'appends &session=',
			true,
			'tok',
			'/api/v1/temp/image?url=https://x/y.jpg',
			'/api/v1/temp/image?url=https://x/y.jpg&session=tok',
		],
	])('%s', (_name, desktop, session, input, want) => {
		if (desktop) {
			Object.defineProperty(window, 'location', {
				value: {
					protocol: 'wails:',
					hostname: 'wails.localhost',
					origin: 'wails://wails.localhost',
					href: 'wails://wails.localhost/',
				},
				writable: true,
				configurable: true,
			});
		}
		BaseClient.setSessionID(session);
		expect(client.withSessionParam(input)).toBe(want);
	});
});
