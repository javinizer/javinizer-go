import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$app/environment', () => ({ browser: true }));
vi.mock('$lib/utils/desktop', () => ({ isDesktopApp: vi.fn(() => true) }));
vi.mock('$lib/stores/toast', () => ({
	toastStore: { error: vi.fn(), success: vi.fn(), warning: vi.fn() },
}));

class FakeWebSocket {
	static readonly CONNECTING = 0;
	static readonly OPEN = 1;
	static readonly CLOSING = 2;
	static readonly CLOSED = 3;
	static instances: FakeWebSocket[] = [];

	readyState = FakeWebSocket.CONNECTING;
	url: string;
	onopen: (() => void) | null = null;
	onclose: (() => void) | null = null;
	onerror: (() => void) | null = null;
	onmessage: ((ev: { data: string }) => void) | null = null;
	closed = false;

	constructor(url: string) {
		this.url = url;
		FakeWebSocket.instances.push(this);
	}

	close() {
		this.closed = true;
		this.readyState = FakeWebSocket.CLOSED;
	}
}

describe('websocketStore desktop connect race protection (P2-76)', () => {
	beforeEach(() => {
		FakeWebSocket.instances = [];
		vi.stubGlobal('WebSocket', FakeWebSocket);
	});

	afterEach(() => {
		vi.unstubAllGlobals();
		vi.resetModules();
	});

	it('opens only one socket across concurrent connect() calls while /desktop/runtime is in flight', async () => {
		let resolveFetch!: (resp: { ok: boolean; json: () => Promise<{ ws_url: string }> }) => void;
		const fetchMock = vi.fn(
			() =>
				new Promise((resolve) => {
					resolveFetch = resolve;
				}),
		);
		vi.stubGlobal('fetch', fetchMock);

		const { websocketStore } = await import('./websocket');
		websocketStore.connect();
		websocketStore.connect();
		websocketStore.connect();

		expect(fetchMock).toHaveBeenCalledTimes(1);
		resolveFetch({ ok: true, json: async () => ({ ws_url: 'ws://127.0.0.1:9999/ws/progress' }) });
		await vi.waitFor(() => expect(FakeWebSocket.instances).toHaveLength(1));
		websocketStore.disconnect();
	});

	it('does not leak a socket when disconnect() runs before /desktop/runtime resolves', async () => {
		let resolveFetch!: (resp: { ok: boolean; json: () => Promise<{ ws_url: string }> }) => void;
		vi.stubGlobal(
			'fetch',
			vi.fn(
				() =>
					new Promise((resolve) => {
						resolveFetch = resolve;
					}),
			),
		);

		const { websocketStore } = await import('./websocket');
		websocketStore.connect();
		websocketStore.disconnect();

		resolveFetch({ ok: true, json: async () => ({ ws_url: 'ws://127.0.0.1:9999/ws/progress' }) });
		await Promise.resolve();
		await Promise.resolve();

		expect(FakeWebSocket.instances).toHaveLength(0);
	});
});
