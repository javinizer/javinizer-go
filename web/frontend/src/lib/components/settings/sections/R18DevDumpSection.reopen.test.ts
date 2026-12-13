import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { tick } from 'svelte';
import R18DevDumpSection from './R18DevDumpSection.svelte';
import type { DumpStatus } from '$lib/api/types';

type Frame = { job_id: string; message: string; status: string; progress: number; error?: string };
const api = vi.hoisted(() => ({
	getDumpStatus: vi.fn(),
	uploadDump: vi.fn(),
	downloadDump: vi.fn(),
	clearDump: vi.fn(),
}));
const configApi = vi.hoisted(() => ({ getConfig: vi.fn(), updateConfig: vi.fn() }));
const ws = vi.hoisted(() => ({
	messages: [] as Frame[],
	subscribers: new Set<(s: { messages: Frame[] }) => void>(),
}));
vi.mock('$lib/api/client', () => ({
	apiClient: {
		r18dev: api,
		config: { getConfig: configApi.getConfig },
		updateConfig: configApi.updateConfig,
	},
}));
vi.mock('$lib/stores/websocket', () => ({
	websocketStore: {
		subscribe: (fn: (s: { messages: Frame[] }) => void) => {
			ws.subscribers.add(fn);
			fn({ messages: ws.messages });
			return () => ws.subscribers.delete(fn);
		},
		clearMessages: () => {
			ws.messages = [];
			for (const fn of ws.subscribers) fn({ messages: [] });
		},
	},
}));

if (!window.matchMedia) {
	window.matchMedia = (query: string) => ({
		matches: false,
		media: query,
		onchange: null,
		addEventListener() {},
		removeEventListener() {},
		addListener() {},
		removeListener() {},
		dispatchEvent: () => false,
	});
}
if (!Element.prototype.animate) {
	Element.prototype.animate = function () {
		const animation = {
			onfinish: null as (() => void) | null,
			oncancel: null,
			effect: null,
			playState: 'finished',
			currentTime: 0,
			cancel() {},
			finish() {
				animation.onfinish?.();
			},
			addEventListener() {},
			removeEventListener() {},
		};
		queueMicrotask(() => animation.onfinish?.());
		return animation as unknown as Animation;
	};
}

const status = (overrides: Partial<DumpStatus> = {}): DumpStatus => ({
	present: false,
	enabled: true,
	running: false,
	path: '/synthetic/dump.db',
	...overrides,
});
const oldFailure = 'synthetic previous upload failed';
const errorFrame = (error: string): Frame => ({
	job_id: 'r18dev-dump-download',
	message: 'error',
	status: 'error',
	progress: 0,
	error,
});
function deferred<T>() {
	let resolve!: (value: T) => void;
	let reject!: (reason: Error) => void;
	const promise = new Promise<T>((yes, no) => {
		resolve = yes;
		reject = no;
	});
	return { promise, resolve, reject };
}
async function settle() {
	await act(async () => {
		await Promise.resolve();
		await tick();
	});
}
async function mountSection() {
	const view = render(R18DevDumpSection);
	await settle();
	await fireEvent.click(document.querySelector('button[aria-expanded]') as HTMLElement);
	await settle();
	return view;
}
async function chooseUpload() {
	await fireEvent.change(document.querySelector('input[type="file"]') as HTMLInputElement, {
		target: { files: [new File(['synthetic'], 'synthetic.db')] },
	});
	await settle();
}
async function advancePoll() {
	await act(async () => {
		await vi.advanceTimersByTimeAsync(3000);
	});
}
async function queuedRefreshes(button: HTMLElement) {
	// Queue both events before the loading render removes the button.
	await act(() => {
		button.click();
		button.click();
	});
	await settle();
}

describe('R18DevDumpSection reopened status', () => {
	beforeEach(() => {
		vi.useFakeTimers();
		vi.resetAllMocks();
		ws.messages = [];
		ws.subscribers.clear();
		api.getDumpStatus.mockResolvedValue(status());
		api.uploadDump.mockResolvedValue({ message: 'upload staged' });
		api.downloadDump.mockResolvedValue(undefined);
		api.clearDump.mockResolvedValue(undefined);
		configApi.getConfig.mockResolvedValue({ metadata: {} });
		configApi.updateConfig.mockResolvedValue({});
	});
	afterEach(() => {
		cleanup();
		vi.clearAllTimers();
		vi.useRealTimers();
	});

	it.each([
		{ present: false, kind: 'validation' },
		{ present: true, kind: 'validation' },
		{ present: false, kind: 'import' },
		{ present: true, kind: 'reload' },
		{ present: false, kind: undefined },
	])(
		'restores a completed failure on mount: present=$present kind=$kind',
		async ({ present, kind }) => {
			api.getDumpStatus.mockResolvedValue(
				status({ present, last_error: oldFailure, last_error_kind: kind }),
			);
			await mountSection();
			expect(screen.getByText(kind ? `[${kind}] ${oldFailure}` : oldFailure)).toBeTruthy();
			await advancePoll();
			expect(api.getDumpStatus).toHaveBeenCalledTimes(1);
		},
	);

	it('restores a failure completed after the accepted upload page was unmounted', async () => {
		const first = await mountSection();
		await chooseUpload();
		expect(api.uploadDump).toHaveBeenCalledTimes(1);
		first.unmount();
		api.getDumpStatus.mockResolvedValue(
			status({ last_error: oldFailure, last_error_kind: 'import' }),
		);
		await mountSection();
		expect(screen.getByText(`[import] ${oldFailure}`)).toBeTruthy();
		await advancePoll();
		expect(api.getDumpStatus).toHaveBeenCalledTimes(2);
	});

	it.each([false, true])(
		'leaves successful terminal status free of stale errors: present=%s',
		async (present) => {
			ws.messages = [errorFrame('synthetic stale WebSocket error')];
			api.getDumpStatus.mockResolvedValue(
				status({ present, last_error: '', last_error_kind: 'validation' }),
			);
			await mountSection();
			expect(screen.queryByText(/synthetic stale/)).toBeNull();
			expect(screen.queryByText(/\[validation\]/)).toBeNull();
			await advancePoll();
			expect(api.getDumpStatus).toHaveBeenCalledTimes(1);
		},
	);

	it('ignores an older saved error while a job is running and follows its eventual failure', async () => {
		api.getDumpStatus.mockResolvedValue(
			status({ running: true, last_error: oldFailure, last_error_kind: 'validation' }),
		);
		await mountSection();
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
		await advancePoll();
		expect(api.getDumpStatus).toHaveBeenCalledTimes(2);
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
		api.getDumpStatus.mockResolvedValue(
			status({ last_error: 'synthetic current failure', last_error_kind: 'staging' }),
		);
		await advancePoll();
		expect(screen.getByText('[staging] synthetic current failure')).toBeTruthy();
	});

	it.each(
		['done', 'error'].flatMap((terminal) =>
			[false, true].flatMap((present) =>
				[false, true].map((fails) => ({ terminal, present, fails })),
			),
		),
	)(
		'ignores a stale $terminal frame throughout a newer running job: present=$present fails=$fails',
		async ({ terminal, present, fails }) => {
			ws.messages = [
				{ ...errorFrame('stale terminal failure'), message: terminal, status: terminal },
			];
			let current = status({ present, running: true });
			api.getDumpStatus.mockImplementation(() => Promise.resolve(current));
			await mountSection();
			for (let i = 0; i < 3; i++) {
				await advancePoll();
				expect(api.getDumpStatus).toHaveBeenCalledTimes(i + 2);
				expect(screen.queryByRole('button', { name: /Upload Dump/ })).toBeNull();
				expect(screen.queryByRole('button', { name: /^Clear Dump$/ })).toBeNull();
				expect(screen.queryByText(/stale terminal failure/)).toBeNull();
				// A changed sidecar snapshot must not override running:true either.
				current = status({ present: true, running: true, imported_at: '2026-10-19T00:00:00Z' });
			}
			current = status({
				present: true,
				last_error: fails ? 'new job failed' : '',
				last_error_kind: fails ? 'reload' : '',
			});
			await advancePoll();
			expect(api.getDumpStatus).toHaveBeenCalledTimes(5);
			expect(screen.getByRole('button', { name: /Upload Dump/ })).toBeTruthy();
			expect(screen.queryByText(/stale terminal failure/)).toBeNull();
			if (fails) expect(screen.getByText('[reload] new job failed')).toBeTruthy();
			else expect(screen.queryByText(/new job failed/)).toBeNull();
			await advancePoll();
			expect(api.getDumpStatus).toHaveBeenCalledTimes(5);
		},
	);

	it.each(
		['done', 'error'].flatMap((terminal) => [false, true].map((fails) => ({ terminal, fails }))),
	)(
		'ignores the retained $terminal frame if the resumed job finishes before its first poll: fails=$fails',
		async ({ terminal, fails }) => {
			ws.messages = [
				{ ...errorFrame('retained old failure'), message: terminal, status: terminal },
			];
			api.getDumpStatus.mockResolvedValueOnce(status({ running: true })).mockResolvedValue(
				status({
					present: true,
					last_error: fails ? 'finished new job failure' : '',
					last_error_kind: fails ? 'import' : '',
				}),
			);
			await mountSection();
			await advancePoll();
			expect(screen.getByRole('button', { name: /Upload Dump/ })).toBeTruthy();
			expect(screen.queryByText(/retained old failure/)).toBeNull();
			if (fails) expect(screen.getByText('[import] finished new job failure')).toBeTruthy();
			await advancePoll();
			expect(api.getDumpStatus).toHaveBeenCalledTimes(2);
		},
	);

	it.each(['done', 'error'])(
		'keeps polling when a $terminal frame cannot be confirmed because status fails',
		async (terminal) => {
			ws.messages = [{ ...errorFrame('unconfirmed failure'), message: terminal, status: terminal }];
			api.getDumpStatus
				.mockResolvedValueOnce(status({ running: true }))
				.mockRejectedValueOnce(new Error('temporary status failure'))
				.mockResolvedValueOnce(status({ running: true }))
				.mockResolvedValue(status({ present: true }));
			await mountSection();
			await advancePoll();
			expect(screen.queryByText('unconfirmed failure')).toBeNull();
			await advancePoll();
			expect(api.getDumpStatus).toHaveBeenCalledTimes(3);
			expect(screen.queryByRole('button', { name: /Upload Dump/ })).toBeNull();
			await advancePoll();
			expect(api.getDumpStatus).toHaveBeenCalledTimes(4);
			expect(screen.getByRole('button', { name: /Upload Dump/ })).toBeTruthy();
			expect(screen.queryByText('unconfirmed failure')).toBeNull();
		},
	);

	it('keeps the current WebSocket terminal error when its status refresh has no saved error', async () => {
		await mountSection();
		await chooseUpload();
		ws.messages = [errorFrame('synthetic current WebSocket failure')];
		for (const fn of ws.subscribers) fn({ messages: ws.messages });
		await settle();
		await advancePoll();
		expect(screen.getByText('synthetic current WebSocket failure')).toBeTruthy();
		await advancePoll();
		expect(api.getDumpStatus).toHaveBeenCalledTimes(2);
	});

	it('does not resurrect the saved upload failure after Clear succeeds', async () => {
		api.getDumpStatus
			.mockResolvedValueOnce(
				status({ present: true, last_error: oldFailure, last_error_kind: 'validation' }),
			)
			.mockResolvedValue(status({ last_error: oldFailure, last_error_kind: 'validation' }));
		await mountSection();
		await fireEvent.click(screen.getByRole('button', { name: /^Clear Dump$/ }));
		await settle();
		const buttons = screen.getAllByRole('button', { name: /^Clear Dump$/ });
		await fireEvent.click(buttons[buttons.length - 1]);
		await settle();
		expect(api.clearDump).toHaveBeenCalledTimes(1);
		expect(api.getDumpStatus).toHaveBeenCalledTimes(2);
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
	});

	it('clears a restored error when an explicit refresh reports success', async () => {
		api.getDumpStatus
			.mockResolvedValueOnce(
				status({ present: true, last_error: oldFailure, last_error_kind: 'validation' }),
			)
			.mockResolvedValue(status({ present: true }));
		await mountSection();
		await fireEvent.click(screen.getByRole('button', { name: /^Refresh$/ }));
		await settle();
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
	});

	it('restores a newly completed server failure on an explicit refresh', async () => {
		api.getDumpStatus
			.mockResolvedValueOnce(status({ present: true }))
			.mockResolvedValue(
				status({ present: true, last_error: oldFailure, last_error_kind: 'reload' }),
			);
		await mountSection();
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: /^Refresh$/ }));
		await settle();
		expect(screen.getByText(`[reload] ${oldFailure}`)).toBeTruthy();
	});

	it('preserves a newer synchronous upload failure instead of reusing the saved error', async () => {
		api.getDumpStatus.mockResolvedValue(
			status({ last_error: oldFailure, last_error_kind: 'validation' }),
		);
		api.uploadDump.mockRejectedValue(new Error('synthetic request rejected'));
		await mountSection();
		await chooseUpload();
		expect(screen.getByText('synthetic request rejected')).toBeTruthy();
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
		expect(api.getDumpStatus).toHaveBeenCalledTimes(1);
	});

	it.each(['resolve', 'reject'])(
		'freshness: a newer Refresh wins over an older %s',
		async (outcome) => {
			const older = deferred<DumpStatus>();
			api.getDumpStatus
				.mockResolvedValueOnce(status({ present: true }))
				.mockReturnValueOnce(older.promise)
				.mockResolvedValueOnce(
					status({
						present: true,
						enabled: false,
						last_error: 'new Refresh result',
						last_error_kind: 'reload',
					}),
				);
			await mountSection();
			const button = screen.getByRole('button', { name: /^Refresh$/ });
			await queuedRefreshes(button);
			expect(api.getDumpStatus).toHaveBeenCalledTimes(3);
			if (outcome === 'resolve') older.resolve(status({ present: true, last_error: oldFailure }));
			else older.reject(new Error('obsolete status request failed'));
			await settle();
			expect(screen.getByText('[reload] new Refresh result')).toBeTruthy();
			expect(screen.getByRole('switch').getAttribute('aria-checked')).toBe('false');
			expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
			expect(screen.queryByText('obsolete status request failed')).toBeNull();
		},
	);

	it('freshness: an older response cannot end the newer Refresh loading state', async () => {
		const older = deferred<DumpStatus>();
		const newer = deferred<DumpStatus>();
		api.getDumpStatus
			.mockResolvedValueOnce(status({ present: true }))
			.mockReturnValueOnce(older.promise)
			.mockReturnValueOnce(newer.promise);
		await mountSection();
		const button = screen.getByRole('button', { name: /^Refresh$/ });
		await queuedRefreshes(button);
		older.resolve(status({ present: true, last_error: oldFailure }));
		await settle();
		expect(screen.queryByRole('button', { name: /^Refresh$/ })).toBeNull();
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
		newer.resolve(status({ present: true }));
		await settle();
		expect(screen.getByRole('button', { name: /^Refresh$/ })).toBeTruthy();
	});

	it('freshness: Clear completion wins over an older explicit Refresh response', async () => {
		const clear = deferred<void>();
		const older = deferred<DumpStatus>();
		api.clearDump.mockReturnValueOnce(clear.promise);
		api.getDumpStatus
			.mockResolvedValueOnce(status({ present: true }))
			.mockReturnValueOnce(older.promise)
			.mockResolvedValue(status({ last_error: oldFailure }));
		await mountSection();
		await fireEvent.click(screen.getByRole('button', { name: /^Clear Dump$/ }));
		const buttons = screen.getAllByRole('button', { name: /^Clear Dump$/ });
		await fireEvent.click(buttons[buttons.length - 1]);
		await settle();
		await fireEvent.click(screen.getByRole('button', { name: /^Refresh$/ }));
		await settle();
		clear.resolve();
		await settle();
		expect(api.getDumpStatus).toHaveBeenCalledTimes(3);
		older.resolve(status({ present: true, last_error: oldFailure }));
		await settle();
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
		expect(screen.queryByText('Dump is present and ready')).toBeNull();
	});

	it.each(['WebSocket', 'poll'])(
		'freshness: %s completion wins over an older config status response',
		async (completion) => {
			const older = deferred<DumpStatus>();
			api.getDumpStatus
				.mockResolvedValueOnce(status({ present: true }))
				.mockReturnValueOnce(older.promise)
				.mockResolvedValue(
					status({ present: true, last_error: 'new completion result', last_error_kind: 'reload' }),
				);
			await mountSection();
			await chooseUpload();
			await fireEvent.click(screen.getByRole('switch'));
			await settle();
			expect(api.getDumpStatus).toHaveBeenCalledTimes(2);
			if (completion === 'WebSocket') {
				ws.messages = [errorFrame('new completion result')];
				for (const fn of ws.subscribers) fn({ messages: ws.messages });
				await settle();
			}
			await advancePoll();
			expect(screen.getByText('[reload] new completion result')).toBeTruthy();
			older.resolve(status({ present: true, running: true, last_error: oldFailure }));
			await settle();
			expect(screen.getByText('[reload] new completion result')).toBeTruthy();
			await advancePoll();
			expect(api.getDumpStatus).toHaveBeenCalledTimes(3);
		},
	);

	it('freshness: a late running response cannot clear a newer config failure or restart polling', async () => {
		const older = deferred<DumpStatus>();
		api.getDumpStatus
			.mockResolvedValueOnce(status({ present: true }))
			.mockReturnValueOnce(older.promise);
		await mountSection();
		await fireEvent.click(screen.getByRole('button', { name: /^Refresh$/ }));
		configApi.updateConfig.mockRejectedValueOnce(new Error('new configuration failure'));
		await fireEvent.click(screen.getByRole('switch'));
		await settle();
		older.resolve(status({ present: true, running: true, last_error: oldFailure }));
		await settle();
		expect(screen.getByText('new configuration failure')).toBeTruthy();
		await advancePoll();
		expect(api.getDumpStatus).toHaveBeenCalledTimes(2);
	});

	it('freshness: a newer config status owns enabled metadata as well as its diagnostic', async () => {
		const older = deferred<DumpStatus>();
		api.getDumpStatus
			.mockReturnValueOnce(older.promise)
			.mockResolvedValue(status({ present: true, enabled: false }));
		await mountSection();
		await fireEvent.click(screen.getByRole('switch'));
		await settle();
		older.resolve(status({ present: true, enabled: true, last_error: oldFailure }));
		await settle();
		expect(screen.getByRole('switch').getAttribute('aria-checked')).toBe('false');
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
	});

	it('freshness: an unmounted component cannot resume polling from a late status response', async () => {
		const older = deferred<DumpStatus>();
		api.getDumpStatus.mockReturnValueOnce(older.promise).mockResolvedValue(status());
		const view = await mountSection();
		view.unmount();
		older.resolve(status({ running: true }));
		await settle();
		await advancePoll();
		expect(api.getDumpStatus).toHaveBeenCalledTimes(1);
	});

	it('preserves saved lookup settings and unsaved edits across a toggle', async () => {
		const saved = {
			enabled: true,
			path: 'dump.db',
			lookup_strategy: 'legacy' as const,
			max_age_days: 30,
		};
		const dump = { ...saved };
		configApi.getConfig.mockResolvedValue({ metadata: { r18dev_dump: { ...saved } } });
		api.getDumpStatus.mockResolvedValueOnce(status()).mockResolvedValue(status({ enabled: false }));
		render(R18DevDumpSection, { props: { dump } });
		await settle();
		await fireEvent.click(document.querySelector('button[aria-expanded]') as HTMLElement);
		const strategy = screen.getByRole('combobox') as HTMLSelectElement;
		const age = screen.getByRole('spinbutton') as HTMLInputElement;
		expect(strategy.value).toBe('legacy');
		expect(age.value).toBe('30');
		await fireEvent.change(strategy, { target: { value: 'balanced' } });
		await fireEvent.change(age, { target: { value: '7' } });
		await fireEvent.click(screen.getByRole('switch'));
		await settle();
		expect(configApi.updateConfig.mock.calls[0][0].metadata.r18dev_dump).toEqual({
			...saved,
			enabled: false,
		});
		expect(dump).toEqual({
			enabled: false,
			path: 'dump.db',
			lookup_strategy: 'balanced',
			max_age_days: 7,
		});
	});

	it('freshness: an obsolete mount response cannot change an in-flight toggle intent', async () => {
		const older = deferred<DumpStatus>();
		const config = deferred<{ metadata: Record<string, unknown> }>();
		api.getDumpStatus
			.mockReturnValueOnce(older.promise)
			.mockResolvedValue(status({ enabled: false }));
		configApi.getConfig.mockReturnValueOnce(config.promise);
		await mountSection();
		await fireEvent.click(screen.getByRole('switch'));
		await settle();
		older.resolve(status({ enabled: true, last_error: oldFailure }));
		await settle();
		expect(screen.getByRole('switch').getAttribute('aria-checked')).toBe('false');
		config.resolve({ metadata: {} });
		await settle();
		expect(configApi.updateConfig).toHaveBeenCalledTimes(1);
		const payload = configApi.updateConfig.mock.calls[0][0];
		expect(payload.metadata.r18dev_dump.enabled).toBe(false);
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
	});

	it('freshness: an obsolete mount rejection cannot hide a newer configuration error', async () => {
		const older = deferred<DumpStatus>();
		api.getDumpStatus.mockReturnValueOnce(older.promise);
		configApi.updateConfig.mockRejectedValueOnce(new Error('new configuration failure'));
		await mountSection();
		await fireEvent.click(screen.getByRole('switch'));
		await settle();
		older.reject(new Error('obsolete mount status failure'));
		await settle();
		expect(screen.getByText('new configuration failure')).toBeTruthy();
		expect(screen.queryByText('obsolete mount status failure')).toBeNull();
	});

	it.each([true, false])(
		'freshness: a newer config outcome supersedes an in-flight poll: success=%s',
		async (success) => {
			const older = deferred<DumpStatus>();
			api.getDumpStatus
				.mockResolvedValueOnce(status({ present: true, running: true }))
				.mockReturnValueOnce(older.promise);
			if (success) {
				api.getDumpStatus
					.mockResolvedValueOnce(status({ present: true, running: true, enabled: false }))
					.mockResolvedValue(
						status({
							present: true,
							last_error: 'fresh polled failure',
							last_error_kind: 'staging',
						}),
					);
			} else {
				configApi.updateConfig.mockRejectedValueOnce(new Error('new configuration failure'));
				api.getDumpStatus.mockResolvedValue(status({ present: true }));
			}
			await mountSection();
			await advancePoll();
			expect(api.getDumpStatus).toHaveBeenCalledTimes(2);
			await fireEvent.click(screen.getByRole('switch'));
			await settle();
			older.resolve(status({ present: true, last_error: oldFailure, last_error_kind: 'import' }));
			await settle();
			expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
			await advancePoll();
			if (success) expect(screen.getByText('[staging] fresh polled failure')).toBeTruthy();
			else expect(screen.getByText('new configuration failure')).toBeTruthy();
			expect(api.getDumpStatus).toHaveBeenCalledTimes(success ? 4 : 3);
		},
	);

	it.each(['upload', 'download'])(
		'a fresh mount observes the job while an old %s acknowledgement arrives late',
		async (operation) => {
			const ack = deferred<void>();
			let current = status({ present: true });
			api.getDumpStatus.mockImplementation(() => Promise.resolve(current));
			if (operation === 'upload') api.uploadDump.mockReturnValueOnce(ack.promise);
			else api.downloadDump.mockReturnValueOnce(ack.promise);
			const first = await mountSection();
			if (operation === 'upload') await chooseUpload();
			else {
				await fireEvent.click(screen.getByRole('button', { name: /Check for Updates/i }));
				await settle();
			}
			first.unmount();
			current = status({ present: true, running: true });
			await mountSection();
			expect(api.getDumpStatus).toHaveBeenCalledTimes(2);
			ack.resolve();
			await settle();
			await advancePoll();
			await advancePoll();
			await advancePoll();
			expect(api.getDumpStatus).toHaveBeenCalledTimes(5);
			current = status({
				present: true,
				last_error: 'fresh mount observed failure',
				last_error_kind: 'import',
			});
			await advancePoll();
			expect(screen.getByText('[import] fresh mount observed failure')).toBeTruthy();
			expect(api.getDumpStatus).toHaveBeenCalledTimes(6);
		},
	);
});
