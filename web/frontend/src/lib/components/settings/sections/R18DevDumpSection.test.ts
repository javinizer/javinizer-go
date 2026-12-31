import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import R18DevDumpSection from './R18DevDumpSection.svelte';
import type { DumpSearchResult, DumpStatus } from '$lib/api/types';
import { deferred, settle } from '$lib/test-fixtures';
import { makeDumpStatus as status } from '../../../../../test/harness/fixtures';
import { getWebsocketMock } from '../../../../../test/harness/mocks';
import en from '../../../../../messages/en.json';
import enXA from '../../../../../messages/en-XA.json';
import ja from '../../../../../messages/ja.json';
import zhHans from '../../../../../messages/zh-Hans.json';
import zhHant from '../../../../../messages/zh-Hant.json';

type Frame = { job_id: string; message: string; status: string; progress: number; error?: string };
const api = vi.hoisted(() => ({
	r18dev: {
		getDumpStatus: vi.fn(),
		searchDump: vi.fn(),
		uploadDump: vi.fn(),
		uploadDumpFromDesktop: vi.fn(),
		downloadDump: vi.fn(),
		clearDump: vi.fn(),
	},
	config: { getConfig: vi.fn() },
	updateConfig: vi.fn(),
	request: vi.fn(),
}));
const desktop = vi.hoisted(() => ({ isDesktopApp: vi.fn() }));
const ws = getWebsocketMock<Frame>('r18dev-dump-section');

vi.mock('$lib/api/client', () => ({ apiClient: api }));
vi.mock('$lib/utils/desktop', () => desktop);
vi.mock('$lib/stores/websocket', async () => {
	const { getWebsocketMock: getMock } = await import('../../../../../test/harness/mocks');
	return { websocketStore: getMock<Frame>('r18dev-dump-section').store };
});

const oldFailure = 'synthetic previous upload failed';
const currentError = 'independent current configuration rejected';
const errorFrame = (error: string, terminal = 'error'): Frame => ({
	job_id: 'r18dev-dump-download',
	message: terminal,
	status: terminal,
	progress: 0,
	error,
});
const emitWs = (frames: Frame[]) => ws.emit(frames);
const dumpFile = (name = 'r18dotdev_dump_2026-09-20.sql.gz') => new File(['dump-bytes'], name);
const expandSection = () =>
	fireEvent.click(document.querySelector('button[aria-expanded]') as HTMLElement);
const mountSection = async (props?: Record<string, unknown>) => {
	const view = props ? render(R18DevDumpSection, { props }) : render(R18DevDumpSection);
	await settle();
	await expandSection();
	await settle();
	return view;
};
const chooseUpload = async (name = 'synthetic.db') => {
	await fireEvent.change(document.querySelector('input[type="file"]') as HTMLInputElement, {
		target: { files: [dumpFile(name)] },
	});
	await settle();
};
const advancePoll = () => act(() => vi.advanceTimersByTimeAsync(3000));
const clickClearConfirm = async () => {
	await fireEvent.click(screen.getByRole('button', { name: /^Clear Dump$/ }));
	await settle();
	const buttons = screen.getAllByRole('button', { name: /^Clear Dump$/ });
	await fireEvent.click(buttons[buttons.length - 1]);
	await settle();
};
const queuedRefreshes = async (count = 2) => {
	const button = screen.getByRole('button', { name: /^Refresh$/ });
	await act(() => {
		for (let i = 0; i < count; i++) button.click();
	});
	await settle();
};

function resetMocks(present = false) {
	vi.resetAllMocks();
	ws.clear();
	api.r18dev.getDumpStatus.mockResolvedValue(status({ present }));
	api.r18dev.uploadDump.mockResolvedValue({ message: 'upload staged' });
	api.r18dev.downloadDump.mockResolvedValue(undefined);
	api.r18dev.clearDump.mockResolvedValue(undefined);
	api.config.getConfig.mockResolvedValue({ metadata: {} });
	api.updateConfig.mockResolvedValue({});
	api.request.mockResolvedValue({});
}

describe('R18DevDumpSection upload and search', () => {
	beforeEach(() => resetMocks(false));
	afterEach(() => {
		cleanup();
		vi.clearAllTimers();
		vi.useRealTimers();
	});

	it('selecting a file calls uploadDump and does not change dump settings', async () => {
		const dump = { enabled: true, path: '/tmp/x.db' };
		api.r18dev.uploadDump.mockRejectedValue(new Error('stop-here'));
		await mountSection({ dump });
		const input = document.querySelector('input[type="file"]') as HTMLInputElement;
		expect(input.getAttribute('accept')).toBe('.db,.gz');
		await chooseUpload('r18dotdev_dump_2026-09-20.sql.gz');
		expect(api.r18dev.uploadDump).toHaveBeenCalledTimes(1);
		expect((api.r18dev.uploadDump.mock.calls[0][0] as File).name).toBe(
			'r18dotdev_dump_2026-09-20.sql.gz',
		);
		expect(dump).toEqual({ enabled: true, path: '/tmp/x.db' });
	});

	it.each([
		{ app: 'browser', isDesktop: false, opened: 1, native: 0 },
		{ app: 'desktop', isDesktop: true, opened: 0, native: 1 },
	])('Upload Dump uses the $app file picker', async ({ isDesktop, opened, native }) => {
		desktop.isDesktopApp.mockReturnValue(isDesktop);
		api.r18dev.uploadDumpFromDesktop.mockResolvedValue(false);
		await mountSection();
		const picker = vi.spyOn(document.querySelector('input[type="file"]') as HTMLElement, 'click');
		await fireEvent.click(screen.getByRole('button', { name: /Upload Dump/ }));
		await settle();
		expect(picker).toHaveBeenCalledTimes(opened);
		expect(api.r18dev.uploadDumpFromDesktop).toHaveBeenCalledTimes(native);
	});

	it.each([
		{ name: 'cancelling returns to the buttons', result: false, statusCalls: 0 },
		{ name: 'an accepted upload is followed to completion', result: true, statusCalls: 1 },
	])('desktop: $name', async ({ result, statusCalls }) => {
		vi.useFakeTimers();
		desktop.isDesktopApp.mockReturnValue(true);
		api.r18dev.uploadDumpFromDesktop.mockResolvedValue(result);
		await mountSection();
		const before = api.r18dev.getDumpStatus.mock.calls.length;
		await fireEvent.click(screen.getByRole('button', { name: /Upload Dump/ }));
		await settle();
		await advancePoll();
		expect(api.r18dev.getDumpStatus.mock.calls.length - before).toBe(statusCalls);
		expect(screen.getByRole('button', { name: /Upload Dump/ })).toBeTruthy();
	});

	it('shows the server-provided sync error verbatim', async () => {
		api.r18dev.uploadDump.mockRejectedValue(new Error('multipart: no file part'));
		await mountSection();
		await chooseUpload('junk.bin');
		expect(screen.getByText('multipart: no file part')).toBeTruthy();
	});

	it.each([
		{
			name: 'WS terminal error frame',
			present: false,
			kind: 'validation',
			error: 'invalid dump sidecar: missing required table videos',
			viaWs: true,
		},
		{
			name: 'last_error over presence fallback',
			present: true,
			kind: 'reload',
			error: 'dump installed but registry reload failed: simulated',
			viaWs: false,
		},
		{
			name: 'async validation failure',
			present: false,
			kind: 'validation',
			error: 'invalid dump sidecar: missing required column videos.dvd_id_norm',
			viaWs: false,
		},
	])('renders error kind for $name', async ({ present, kind, error, viaWs }) => {
		vi.useFakeTimers();
		api.r18dev.getDumpStatus
			.mockResolvedValueOnce(status({ present: false }))
			.mockResolvedValue(
				status({ present, last_error: error, last_error_kind: kind, row_count: present ? 1 : 0 }),
			);
		await mountSection();
		await chooseUpload('test.db');
		if (viaWs) {
			emitWs([errorFrame(error)]);
			await settle();
		}
		await advancePoll();
		expect(screen.getByText(`[${kind}] ${error}`)).toBeTruthy();
	});

	it.each([
		{
			query: 'LULU-441',
			result: {
				query: 'LULU-441',
				content_id: null,
				dvd_id: null,
				state: 'no_dvd_id',
				matches: [
					{ content_id: 'lulu00441', release_date: '2026-07-03', service_code: 'digital' },
					{ content_id: 'lulu441', release_date: '2026-07-07', service_code: 'mono' },
				],
			} satisfies DumpSearchResult,
			expectTexts: [/lulu00441/, /lulu441/, /no dvd_id/],
			absentTexts: [/No match/i],
		},
		{
			query: 'ABF-030',
			result: {
				query: 'ABF-030',
				content_id: '118abf030',
				dvd_id: null,
				state: 'mapped',
				matches: [{ content_id: '118abf030', dvd_id: 'ABF-030' }],
			} satisfies DumpSearchResult,
			expectTexts: ['118abf030'],
			absentTexts: [/no dvd_id/],
		},
	])('renders search results for $query', async ({ query, result, expectTexts, absentTexts }) => {
		api.r18dev.getDumpStatus.mockResolvedValue(status({ present: true, row_count: 1847688 }));
		api.r18dev.searchDump.mockResolvedValue(result);
		render(R18DevDumpSection);
		await expandSection();
		await fireEvent.input(await screen.findByRole('textbox'), { target: { value: query } });
		await fireEvent.click(screen.getByRole('button', { name: /search/i }));
		await waitFor(() => expect(screen.getByText(expectTexts[0])).toBeTruthy());
		for (const expected of expectTexts) expect(screen.getByText(expected)).toBeTruthy();
		for (const absent of absentTexts) expect(screen.queryByText(absent)).toBeNull();
	});
});

describe('R18DevDumpSection download size label', () => {
	const catalogs = { en, 'en-XA': enXA, ja, 'zh-Hans': zhHans, 'zh-Hant': zhHant };
	beforeEach(() => resetMocks(false));
	afterEach(() => cleanup());

	it('shows the current dump size instead of the outdated 250MB on the download button', async () => {
		await mountSection();
		const downloadButton = screen.getByRole('button', { name: /Download Dump/ });
		expect(downloadButton.textContent).toContain('~2GB');
		expect(downloadButton.textContent).not.toMatch(/250\s*MB/i);
		expect(screen.queryByText(/250\s*MB/i)).toBeNull();
	});

	it('keeps the download label size in sync across every locale catalog', () => {
		for (const [locale, catalog] of Object.entries(catalogs)) {
			const label = catalog.settings_r18dev_download_dump;
			expect(label, locale).toBeTruthy();
			expect(label, locale).toContain('2GB');
			expect(label, locale).not.toMatch(/250\s*MB/i);
		}
	});
});

describe('R18DevDumpSection status, ordering, freshness, and lifetime', () => {
	beforeEach(() => {
		vi.useFakeTimers();
		resetMocks(false);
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
			api.r18dev.getDumpStatus.mockResolvedValue(
				status({ present, last_error: oldFailure, last_error_kind: kind }),
			);
			await mountSection();
			expect(screen.getByText(kind ? `[${kind}] ${oldFailure}` : oldFailure)).toBeTruthy();
			await advancePoll();
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(1);
		},
	);

	it('restores a failure completed after the accepted upload page was unmounted', async () => {
		const first = await mountSection();
		await chooseUpload();
		expect(api.r18dev.uploadDump).toHaveBeenCalledTimes(1);
		first.unmount();
		api.r18dev.getDumpStatus.mockResolvedValue(
			status({ last_error: oldFailure, last_error_kind: 'import' }),
		);
		await mountSection();
		expect(screen.getByText(`[import] ${oldFailure}`)).toBeTruthy();
		await advancePoll();
		expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(2);
	});

	it.each([false, true])(
		'leaves successful terminal status free of stale errors: present=%s',
		async (present) => {
			ws.messages = [errorFrame('synthetic stale WebSocket error')];
			api.r18dev.getDumpStatus.mockResolvedValue(
				status({ present, last_error: '', last_error_kind: 'validation' }),
			);
			await mountSection();
			expect(screen.queryByText(/synthetic stale/)).toBeNull();
			expect(screen.queryByText(/\[validation\]/)).toBeNull();
			await advancePoll();
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(1);
		},
	);

	it('ignores an older saved error while running and follows its eventual failure', async () => {
		api.r18dev.getDumpStatus
			.mockResolvedValueOnce(
				status({ running: true, last_error: oldFailure, last_error_kind: 'validation' }),
			)
			.mockResolvedValueOnce(
				status({ running: true, last_error: oldFailure, last_error_kind: 'validation' }),
			)
			.mockResolvedValue(
				status({
					present: true,
					last_error: 'synthetic current failure',
					last_error_kind: 'staging',
				}),
			);
		await mountSection();
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
		await advancePoll();
		expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(2);
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
		await advancePoll();
		expect(screen.getByText('[staging] synthetic current failure')).toBeTruthy();
		await advancePoll();
		expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(3);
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
			ws.messages = [errorFrame('stale terminal failure', terminal)];
			let current = status({ present, running: true });
			api.r18dev.getDumpStatus.mockImplementation(() => Promise.resolve(current));
			await mountSection();
			for (let i = 0; i < 3; i++) {
				await advancePoll();
				expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(i + 2);
				expect(screen.queryByRole('button', { name: /Upload Dump/ })).toBeNull();
				expect(screen.queryByRole('button', { name: /^Clear Dump$/ })).toBeNull();
				expect(screen.queryByText(/stale terminal failure/)).toBeNull();
				current = status({ present: true, running: true, imported_at: '2026-10-19T00:00:00Z' });
			}
			current = status({
				present: true,
				last_error: fails ? 'new job failed' : '',
				last_error_kind: fails ? 'reload' : '',
			});
			await advancePoll();
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(5);
			expect(screen.getByRole('button', { name: /Upload Dump/ })).toBeTruthy();
			expect(screen.queryByText(/stale terminal failure/)).toBeNull();
			if (fails) expect(screen.getByText('[reload] new job failed')).toBeTruthy();
			else expect(screen.queryByText(/new job failed/)).toBeNull();
			await advancePoll();
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(5);
		},
	);

	it.each(
		['done', 'error'].flatMap((terminal) => [false, true].map((fails) => ({ terminal, fails }))),
	)(
		'ignores retained $terminal frame if resumed job finishes before first poll: fails=$fails',
		async ({ terminal, fails }) => {
			ws.messages = [errorFrame('retained old failure', terminal)];
			api.r18dev.getDumpStatus.mockResolvedValueOnce(status({ running: true })).mockResolvedValue(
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
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(2);
		},
	);

	it.each(['done', 'error'])(
		'keeps polling when a $terminal frame cannot be confirmed because status fails',
		async (terminal) => {
			ws.messages = [errorFrame('unconfirmed failure', terminal)];
			api.r18dev.getDumpStatus
				.mockResolvedValueOnce(status({ running: true }))
				.mockRejectedValueOnce(new Error('temporary status failure'))
				.mockResolvedValueOnce(status({ running: true }))
				.mockResolvedValue(status({ present: true }));
			await mountSection();
			await advancePoll();
			expect(screen.queryByText('unconfirmed failure')).toBeNull();
			await advancePoll();
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(3);
			expect(screen.queryByRole('button', { name: /Upload Dump/ })).toBeNull();
			await advancePoll();
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(4);
			expect(screen.getByRole('button', { name: /Upload Dump/ })).toBeTruthy();
			expect(screen.queryByText('unconfirmed failure')).toBeNull();
		},
	);

	it.each([
		{
			name: 'without saved error',
			statusReply: status(),
			expected: 'synthetic current WebSocket failure',
		},
		{
			name: 'with older saved error and kind',
			statusReply: status({ last_error: oldFailure, last_error_kind: 'validation' }),
			expected: '[validation] synthetic current WebSocket failure',
		},
	])(
		'keeps current WebSocket error text across status refresh $name',
		async ({ statusReply, expected }) => {
			await mountSection();
			await chooseUpload();
			api.r18dev.getDumpStatus.mockResolvedValue(statusReply);
			emitWs([errorFrame('synthetic current WebSocket failure')]);
			await settle();
			await advancePoll();
			expect(screen.getByText(expected)).toBeTruthy();
			expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
			await advancePoll();
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(2);
		},
	);

	it('does not resurrect saved upload failure after Clear succeeds', async () => {
		api.r18dev.getDumpStatus
			.mockResolvedValueOnce(
				status({ present: true, last_error: oldFailure, last_error_kind: 'validation' }),
			)
			.mockResolvedValue(status({ last_error: oldFailure, last_error_kind: 'validation' }));
		await mountSection();
		await clickClearConfirm();
		expect(api.r18dev.clearDump).toHaveBeenCalledTimes(1);
		expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(2);
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
	});

	it.each([
		{
			name: 'clears restored error when refresh reports success',
			first: status({ present: true, last_error: oldFailure, last_error_kind: 'validation' }),
			second: status({ present: true }),
			expected: null,
		},
		{
			name: 'restores newly completed server failure on refresh',
			first: status({ present: true }),
			second: status({ present: true, last_error: oldFailure, last_error_kind: 'reload' }),
			expected: `[reload] ${oldFailure}`,
		},
	])('$name', async ({ first, second, expected }) => {
		api.r18dev.getDumpStatus.mockResolvedValueOnce(first).mockResolvedValue(second);
		await mountSection();
		await fireEvent.click(screen.getByRole('button', { name: /^Refresh$/ }));
		await settle();
		if (expected) expect(screen.getByText(expected)).toBeTruthy();
		else expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
	});

	it('preserves newer synchronous upload failure instead of reusing saved error', async () => {
		api.r18dev.getDumpStatus.mockResolvedValue(
			status({ last_error: oldFailure, last_error_kind: 'validation' }),
		);
		api.r18dev.uploadDump.mockRejectedValue(new Error('synthetic request rejected'));
		await mountSection();
		await chooseUpload();
		expect(screen.getByText('synthetic request rejected')).toBeTruthy();
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
		expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(1);
	});

	it.each(['mount', 'refresh'])(
		'a delayed %s response cannot replace a newer config failure',
		async (mode) => {
			api.r18dev.getDumpStatus.mockResolvedValue(status({ present: true }));
			const pending = deferred<DumpStatus>();
			if (mode === 'mount') api.r18dev.getDumpStatus.mockReturnValueOnce(pending.promise);
			await mountSection();
			if (mode === 'refresh') {
				api.r18dev.getDumpStatus.mockReturnValueOnce(pending.promise);
				await fireEvent.click(screen.getByRole('button', { name: /^Refresh$/ }));
				await settle();
			}
			const toggle = screen.getByRole('switch');
			expect(toggle.hasAttribute('disabled')).toBe(false);
			api.updateConfig.mockRejectedValueOnce(new Error(currentError));
			await fireEvent.click(toggle);
			await settle();
			expect(api.updateConfig).toHaveBeenCalledTimes(1);
			pending.resolve(status({ last_error: oldFailure, last_error_kind: 'validation' }));
			await settle();
			expect(screen.getByText(currentError)).toBeTruthy();
			expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
		},
	);

	it('older mount response cannot resurrect error after newer config status succeeds', async () => {
		const pending = deferred<DumpStatus>();
		api.r18dev.getDumpStatus.mockReturnValueOnce(pending.promise).mockResolvedValueOnce(status());
		await mountSection();
		await fireEvent.click(screen.getByRole('switch'));
		await settle();
		expect(api.updateConfig).toHaveBeenCalledTimes(1);
		expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(2);
		pending.resolve(status({ last_error: oldFailure, last_error_kind: 'validation' }));
		await settle();
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
	});

	it('current config failure remains visible when no older status request is pending', async () => {
		await mountSection();
		api.updateConfig.mockRejectedValueOnce(new Error(currentError));
		await fireEvent.click(screen.getByRole('switch'));
		await settle();
		expect(screen.getByText(currentError)).toBeTruthy();
	});

	it.each(['resolve', 'reject'])(
		'freshness: a newer Refresh wins over an older %s',
		async (outcome) => {
			const older = deferred<DumpStatus>();
			api.r18dev.getDumpStatus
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
			await queuedRefreshes(2);
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(3);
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
		api.r18dev.getDumpStatus
			.mockResolvedValueOnce(status({ present: true }))
			.mockReturnValueOnce(older.promise)
			.mockReturnValueOnce(newer.promise);
		await mountSection();
		await queuedRefreshes(2);
		older.resolve(status({ present: true, last_error: oldFailure }));
		await settle();
		expect(screen.queryByRole('button', { name: /^Refresh$/ })).toBeNull();
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
		newer.resolve(status({ present: true }));
		await settle();
		expect(screen.getByRole('button', { name: /^Refresh$/ })).toBeTruthy();
	});

	it.each([
		[0, 1, 2],
		[0, 2, 1],
		[1, 0, 2],
		[1, 2, 0],
		[2, 0, 1],
		[2, 1, 0],
	])('latest of three Refresh requests owns completed failure: %s %s %s', async (a, b, c) => {
		const requests = [deferred<DumpStatus>(), deferred<DumpStatus>(), deferred<DumpStatus>()];
		api.r18dev.getDumpStatus.mockResolvedValueOnce(status({ present: true }));
		for (const req of requests) api.r18dev.getDumpStatus.mockReturnValueOnce(req.promise);
		await mountSection();
		await queuedRefreshes(3);
		expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(4);
		let latest = false;
		for (const i of [a, b, c]) {
			requests[i].resolve(
				status({
					present: true,
					last_error: `ordered failure ${i}`,
					last_error_kind: 'reload',
					enabled: i !== 2,
				}),
			);
			await settle();
			if (i === 2) latest = true;
			if (latest) {
				expect(screen.getByText('[reload] ordered failure 2')).toBeTruthy();
				expect(screen.getByRole('switch').getAttribute('aria-checked')).toBe('false');
			} else expect(screen.queryByRole('button', { name: /^Refresh$/ })).toBeNull();
			expect(screen.queryByText('[reload] ordered failure 0')).toBeNull();
			expect(screen.queryByText('[reload] ordered failure 1')).toBeNull();
		}
	});

	it('current status rejection stays current after an older successful reply', async () => {
		const old = deferred<DumpStatus>();
		const fresh = deferred<DumpStatus>();
		api.r18dev.getDumpStatus
			.mockResolvedValueOnce(status({ present: true }))
			.mockReturnValueOnce(old.promise)
			.mockReturnValueOnce(fresh.promise);
		await mountSection();
		await queuedRefreshes(2);
		fresh.reject(new Error('current status request failed'));
		await settle();
		expect(screen.getByText('current status request failed')).toBeTruthy();
		old.resolve(status({ present: true, last_error: 'obsolete successful payload' }));
		await settle();
		expect(screen.getByText('current status request failed')).toBeTruthy();
		expect(screen.queryByText('obsolete successful payload')).toBeNull();
	});

	it('download surfaces its completed failure after polling', async () => {
		api.r18dev.getDumpStatus.mockResolvedValueOnce(status({ present: true })).mockResolvedValue(
			status({
				present: true,
				last_error: 'download validation failed',
				last_error_kind: 'validation',
			}),
		);
		await mountSection();
		await fireEvent.click(screen.getByRole('button', { name: /Check for Updates/i }));
		await settle();
		expect(api.r18dev.downloadDump).toHaveBeenCalledWith(true);
		await advancePoll();
		expect(screen.getByText('[validation] download validation failed')).toBeTruthy();
		await advancePoll();
		expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(2);
	});

	it('freshness: Clear completion wins over an older explicit Refresh response', async () => {
		const clear = deferred<void>();
		const older = deferred<DumpStatus>();
		api.r18dev.clearDump.mockReturnValueOnce(clear.promise);
		api.r18dev.getDumpStatus
			.mockResolvedValueOnce(status({ present: true }))
			.mockReturnValueOnce(older.promise)
			.mockResolvedValue(status({ last_error: oldFailure }));
		await mountSection();
		await clickClearConfirm();
		await fireEvent.click(screen.getByRole('button', { name: /^Refresh$/ }));
		await settle();
		clear.resolve();
		await settle();
		expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(3);
		older.resolve(status({ present: true, last_error: oldFailure }));
		await settle();
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
		expect(screen.queryByText('Dump is present and ready')).toBeNull();
	});

	it.each(['WebSocket', 'poll'])(
		'freshness: %s completion wins over an older config status response',
		async (completion) => {
			const older = deferred<DumpStatus>();
			api.r18dev.getDumpStatus
				.mockResolvedValueOnce(status({ present: true }))
				.mockReturnValueOnce(older.promise)
				.mockResolvedValue(
					status({ present: true, last_error: 'new completion result', last_error_kind: 'reload' }),
				);
			await mountSection();
			await chooseUpload();
			await fireEvent.click(screen.getByRole('switch'));
			await settle();
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(2);
			if (completion === 'WebSocket') {
				emitWs([errorFrame('new completion result')]);
				await settle();
			}
			await advancePoll();
			expect(screen.getByText('[reload] new completion result')).toBeTruthy();
			older.resolve(status({ present: true, running: true, last_error: oldFailure }));
			await settle();
			expect(screen.getByText('[reload] new completion result')).toBeTruthy();
			await advancePoll();
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(3);
		},
	);

	it('freshness: late running response cannot clear newer config failure or restart polling', async () => {
		const older = deferred<DumpStatus>();
		api.r18dev.getDumpStatus
			.mockResolvedValueOnce(status({ present: true }))
			.mockReturnValueOnce(older.promise);
		await mountSection();
		await fireEvent.click(screen.getByRole('button', { name: /^Refresh$/ }));
		api.updateConfig.mockRejectedValueOnce(new Error('new configuration failure'));
		await fireEvent.click(screen.getByRole('switch'));
		await settle();
		older.resolve(status({ present: true, running: true, last_error: oldFailure }));
		await settle();
		expect(screen.getByText('new configuration failure')).toBeTruthy();
		await advancePoll();
		expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(2);
	});

	it('freshness: newer config status owns enabled metadata as well as its diagnostic', async () => {
		const older = deferred<DumpStatus>();
		api.r18dev.getDumpStatus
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

	it('preserves saved lookup settings and unsaved edits across a toggle', async () => {
		const saved = {
			enabled: true,
			path: 'dump.db',
			lookup_strategy: 'legacy' as const,
			max_age_days: 30,
		};
		const dump = { ...saved };
		api.config.getConfig.mockResolvedValue({ metadata: { r18dev_dump: { ...saved } } });
		api.r18dev.getDumpStatus
			.mockResolvedValueOnce(status())
			.mockResolvedValue(status({ enabled: false }));
		await mountSection({ dump });
		const strategy = screen.getByRole('combobox') as HTMLSelectElement;
		const age = screen.getByRole('spinbutton') as HTMLInputElement;
		expect(strategy.value).toBe('legacy');
		expect(age.value).toBe('30');
		await fireEvent.change(strategy, { target: { value: 'balanced' } });
		await fireEvent.change(age, { target: { value: '7' } });
		await fireEvent.click(screen.getByRole('switch'));
		await settle();
		expect(api.updateConfig.mock.calls[0][0].metadata.r18dev_dump).toEqual({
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

	it('freshness: obsolete mount response cannot change in-flight toggle intent', async () => {
		const older = deferred<DumpStatus>();
		const config = deferred<{ metadata: Record<string, unknown> }>();
		api.r18dev.getDumpStatus
			.mockReturnValueOnce(older.promise)
			.mockResolvedValue(status({ enabled: false }));
		api.config.getConfig.mockReturnValueOnce(config.promise);
		await mountSection();
		await fireEvent.click(screen.getByRole('switch'));
		await settle();
		older.resolve(status({ enabled: true, last_error: oldFailure }));
		await settle();
		expect(screen.getByRole('switch').getAttribute('aria-checked')).toBe('false');
		config.resolve({ metadata: {} });
		await settle();
		expect(api.updateConfig).toHaveBeenCalledTimes(1);
		expect(api.updateConfig.mock.calls[0][0].metadata.r18dev_dump.enabled).toBe(false);
		expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
	});

	it('freshness: obsolete mount rejection cannot hide a newer configuration error', async () => {
		const older = deferred<DumpStatus>();
		api.r18dev.getDumpStatus.mockReturnValueOnce(older.promise);
		api.updateConfig.mockRejectedValueOnce(new Error('new configuration failure'));
		await mountSection();
		await fireEvent.click(screen.getByRole('switch'));
		await settle();
		older.reject(new Error('obsolete mount status failure'));
		await settle();
		expect(screen.getByText('new configuration failure')).toBeTruthy();
		expect(screen.queryByText('obsolete mount status failure')).toBeNull();
	});

	it.each([true, false])(
		'freshness: newer config outcome supersedes an in-flight poll: success=%s',
		async (success) => {
			const older = deferred<DumpStatus>();
			api.r18dev.getDumpStatus
				.mockResolvedValueOnce(status({ present: true, running: true }))
				.mockReturnValueOnce(older.promise);
			if (success) {
				api.r18dev.getDumpStatus
					.mockResolvedValueOnce(status({ present: true, running: true, enabled: false }))
					.mockResolvedValue(
						status({
							present: true,
							last_error: 'fresh polled failure',
							last_error_kind: 'staging',
						}),
					);
			} else {
				api.updateConfig.mockRejectedValueOnce(new Error('new configuration failure'));
				api.r18dev.getDumpStatus.mockResolvedValue(status({ present: true }));
			}
			await mountSection();
			await advancePoll();
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(2);
			await fireEvent.click(screen.getByRole('switch'));
			await settle();
			older.resolve(status({ present: true, last_error: oldFailure, last_error_kind: 'import' }));
			await settle();
			expect(screen.queryByText(new RegExp(oldFailure))).toBeNull();
			await advancePoll();
			if (success) expect(screen.getByText('[staging] fresh polled failure')).toBeTruthy();
			else expect(screen.getByText('new configuration failure')).toBeTruthy();
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(success ? 4 : 3);
		},
	);

	it.each(['resolve', 'reject'])(
		'unmount stops polling when initial status %ss late',
		async (outcome) => {
			const initial = deferred<DumpStatus>();
			api.r18dev.getDumpStatus.mockReturnValueOnce(initial.promise).mockResolvedValue(status());
			const view = await mountSection();
			view.unmount();
			if (outcome === 'resolve') initial.resolve(status({ running: true }));
			else initial.reject(new Error('late status failure'));
			await settle();
			await advancePoll();
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(1);
		},
	);

	it.each(['upload', 'download'])(
		'unmount before %s acknowledgement does not restart polling',
		async (operation) => {
			api.r18dev.getDumpStatus.mockResolvedValueOnce(status({ present: true }));
			const ack = deferred<void>();
			if (operation === 'upload') api.r18dev.uploadDump.mockReturnValueOnce(ack.promise);
			else api.r18dev.downloadDump.mockReturnValueOnce(ack.promise);
			const view = await mountSection();
			api.r18dev.getDumpStatus.mockResolvedValue(status({ running: true }));
			if (operation === 'upload') await chooseUpload('test.db');
			else {
				await fireEvent.click(screen.getByRole('button', { name: /Check for Updates/i }));
				await settle();
			}
			expect(
				operation === 'upload' ? api.r18dev.uploadDump : api.r18dev.downloadDump,
			).toHaveBeenCalledTimes(1);
			view.unmount();
			ack.resolve();
			await settle();
			for (let i = 0; i < 3; i++) await advancePoll();
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(1);
		},
	);

	it('unmount after upload acknowledgement stops its sleeping poll loop', async () => {
		const view = await mountSection();
		await chooseUpload('test.db');
		view.unmount();
		await advancePoll();
		expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(1);
	});

	it.each(['upload', 'download'])(
		'fresh mount observes job while old %s acknowledgement arrives late',
		async (operation) => {
			const ack = deferred<void>();
			let current = status({ present: true });
			api.r18dev.getDumpStatus.mockImplementation(() => Promise.resolve(current));
			if (operation === 'upload') api.r18dev.uploadDump.mockReturnValueOnce(ack.promise);
			else api.r18dev.downloadDump.mockReturnValueOnce(ack.promise);
			const first = await mountSection();
			if (operation === 'upload') await chooseUpload();
			else {
				await fireEvent.click(screen.getByRole('button', { name: /Check for Updates/i }));
				await settle();
			}
			first.unmount();
			current = status({ present: true, running: true });
			await mountSection();
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(2);
			ack.resolve();
			await settle();
			for (let i = 0; i < 3; i++) await advancePoll();
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(5);
			current = status({
				present: true,
				last_error: 'fresh mount observed failure',
				last_error_kind: 'import',
			});
			await advancePoll();
			expect(screen.getByText('[import] fresh mount observed failure')).toBeTruthy();
			expect(api.r18dev.getDumpStatus).toHaveBeenCalledTimes(6);
		},
	);
});
