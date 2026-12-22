import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createTestQueryClient } from '$lib/test-setup';
import { makeBatchJob } from '$lib/test-fixtures';
import { cleanup, fireEvent, render, waitFor, within } from '@testing-library/svelte';
import type { QueryClient } from '@tanstack/svelte-query';
import { writable } from 'svelte/store';
import type { BatchJobResponse, ProgressMessage } from '$lib/api/types';
import QueryClientWrapper from './QueryClientWrapper.svelte';
import ProgressModal from './ProgressModal.svelte';
import BackgroundJobIndicator from './BackgroundJobIndicator.svelte';
import HomePage from '../../routes/+page.svelte';

vi.mock('lucide-svelte', () => ({
	Activity: () => {},
	ArrowRight: () => {},
	BookOpen: () => {},
	CheckCircle2: () => {},
	Clock3: () => {},
	FolderOpen: () => {},
	Github: () => {},
	History: () => {},
	Link2: () => {},
	RefreshCw: () => {},
	Settings: () => {},
	TriangleAlert: () => {},
	Users: () => {},
	CircleX: () => {},
	LoaderCircle: () => {},
	X: () => {},
	ChevronUp: () => {},
	ChevronDown: () => {},
	Check: () => {},
	XCircle: () => {},
	Ban: () => {},
	FolderInput: () => {},
	CircleCheckBig: () => {},
	ChevronRight: () => {},
}));

vi.mock('$lib/stores/websocket', async () => {
	const { writable } = await import('svelte/store');
	return {
		websocketStore: writable({
			connected: false,
			skipped: false,
			messages: [],
			messagesByFile: {},
		}),
	};
});

interface Snapshot {
	connected: boolean;
	skipped: boolean;
	messages: ProgressMessage[];
	messagesByFile: Record<string, Record<string, ProgressMessage>>;
}

const { websocketStore } = await import('$lib/stores/websocket');
const feed = websocketStore as unknown as ReturnType<typeof writable<Snapshot>>;
const clients: QueryClient[] = [];

const message = (overrides: Partial<ProgressMessage> = {}): ProgressMessage => ({
	job_id: 'job-a',
	file_index: 0,
	file_path: '',
	status: 'running',
	progress: 99,
	message: 'Working',
	...overrides,
});
const job = (overrides: Partial<BatchJobResponse> = {}): BatchJobResponse =>
	makeBatchJob({
		id: 'job-a',
		status: 'running',
		total_files: 4,
		completed: 1,
		progress: 73,
		destination: '',
		started_at: '',
		...overrides,
	});
const publish = (
	messages: ProgressMessage[] = [],
	messagesByFile: Snapshot['messagesByFile'] = {},
	connected = true,
) => feed.set({ messages, messagesByFile, connected, skipped: false });

function renderConsumers(rest = job()) {
	const client = createTestQueryClient({
		defaultOptions: { queries: { retry: false, enabled: false } },
	});
	clients.push(client);
	for (const [key, data] of [
		[['batch-job-slim', rest.id], rest],
		[['config'], {}],
		[['health'], { status: 'ok', version: 'test', scrapers: [] }],
		[['history', 'stats'], { total: 0 }],
		[['history', 'recent'], { records: [] }],
		[['history', 'window'], { records: [] }],
		[['actresses', 'count'], { total: 0 }],
		[['cwd'], { path: '' }],
	] as const) {
		client.setQueryData(key, data);
	}
	const wrapper = { wrapper: QueryClientWrapper, wrapperProps: { client } };
	const modal = render(ProgressModal, { jobId: rest.id, onClose: vi.fn() }, wrapper);
	const indicator = render(
		BackgroundJobIndicator,
		{ jobId: rest.id, onReopen: vi.fn(), onDismiss: vi.fn() },
		wrapper,
	);
	const home = render(HomePage, {}, wrapper);
	const modalContent = modal.getByText('Overall Progress').parentElement!.parentElement!;
	const activity = home.getByText('Current Activity').parentElement!.parentElement!;
	return { modal: within(modalContent), modalContent, indicator, activity };
}

async function expectProgress(
	views: ReturnType<typeof renderConsumers>,
	finished: number,
	total: number,
	modal: number,
	indicator = modal,
	home: number | null = modal,
) {
	const expand = within(views.indicator.container).queryByRole('button', { name: 'Expand' });
	if (expand) await fireEvent.click(expand);
	await waitFor(() => {
		expect(views.modal.getByText(`${finished} / ${total} files`)).toBeTruthy();
		expect(views.modal.getByText(`${modal.toFixed(1)}%`)).toBeTruthy();
		expect(views.modalContent.querySelector<HTMLElement>('[style*="width"]')?.style.width).toBe(
			`${modal}%`,
		);
		expect(views.indicator.getByText(`${finished} / ${total} files · ${indicator}%`)).toBeTruthy();
		expect(
			views.indicator.container.querySelector<HTMLElement>('[style*="width"]')?.style.width,
		).toBe(`${indicator}%`);
		if (home === null)
			expect(within(views.activity).getByText('No recent job activity yet.')).toBeTruthy();
		else {
			expect(within(views.activity).getByText(`${home}%`)).toBeTruthy();
			expect(views.activity.querySelector<HTMLElement>('[style*="width"]')?.style.width).toBe(
				`${home}%`,
			);
		}
	});
}

beforeEach(() => {
	publish([], {}, false);
	vi.stubGlobal(
		'fetch',
		vi.fn(() => Promise.reject(new Error('Unexpected network request'))),
	);
	vi.stubGlobal(
		'WebSocket',
		vi.fn(() => {
			throw new Error('Unexpected WebSocket connection');
		}),
	);
});
afterEach(() => {
	cleanup();
	clients.splice(0).forEach((client) => client.clear());
	expect(fetch).not.toHaveBeenCalled();
	expect(WebSocket).not.toHaveBeenCalled();
	vi.restoreAllMocks();
	vi.unstubAllGlobals();
});

describe('authoritative counts in the real Home, modal, and indicator', () => {
	const active = message({ file_path: '/a.mkv', progress: 50 });
	const activeWithCounts = message({
		file_path: '/a.mkv',
		progress: 50,
		total_files: 10,
		completed: 2,
	});

	it.each([
		[
			'newest valid same-job counts',
			job(),
			[
				message({ total_files: 10, completed: 1, failed: 0 }),
				message({ total_files: 10, completed: 2, failed: 1 }),
				message({ job_id: 'other', total_files: 100, completed: 99 }),
				message({ total_files: 0, completed: 9 }),
				message({ total_files: -2, completed: 9 }),
				message({ total_files: '20' as unknown as number, completed: 9 }),
				active,
			],
			{ 'job-a': { '/a.mkv': active } },
			[3, 10, 35, 35, 35] as const,
		],
		[
			'aggregate-only counts',
			job(),
			[message({ total_files: 10, completed: 2, failed: 1 })],
			{},
			[3, 10, 30, 30, 30] as const,
		],
		[
			'missing counts default zero (0,0)',
			job({ completed: 2, failed: 1 }),
			[message({ total_files: 10, completed: 0, failed: 0 })],
			{},
			[0, 10, 0, 0, 0] as const,
		],
		[
			'missing counts default zero (undef,undef)',
			job({ completed: 2, failed: 1 }),
			[message({ total_files: 10, completed: undefined, failed: undefined })],
			{},
			[0, 10, 0, 0, 0] as const,
		],
		[
			'missing counts default zero (0,undef)',
			job({ completed: 2, failed: 1 }),
			[message({ total_files: 10, completed: 0, failed: undefined })],
			{},
			[0, 10, 0, 0, 0] as const,
		],
		[
			'missing counts default zero (undef,0)',
			job({ completed: 2, failed: 1 }),
			[message({ total_files: 10, completed: undefined, failed: 0 })],
			{},
			[0, 10, 0, 0, 0] as const,
		],
		[
			'latest activity job on Home',
			job(),
			[
				message({ total_files: 10, completed: 2, failed: 1 }),
				message({ job_id: 'other', total_files: 20, completed: 12 }),
			],
			{},
			[3, 10, 30, 30, 60] as const,
		],
		['no WS fallback', job(), [], {}, [1, 4, 25, 73, null] as const],
		[
			'Home early-scrape fallback',
			job(),
			[active],
			{ 'job-a': { '/a.mkv': active } },
			[1, 4, 38, 38, 50] as const,
		],
		[
			'aggregate progress before totals',
			job(),
			[message({ progress: 17 })],
			{},
			[1, 4, 25, 73, 17] as const,
		],
		[
			'modal REST running-state policy',
			job({ status: 'pending' }),
			[activeWithCounts],
			{ 'job-a': { '/a.mkv': activeWithCounts } },
			[2, 10, 20, 25, 25] as const,
		],
		[
			'REST progress without positive total',
			job({ total_files: 0 }),
			[message({ total_files: 0, progress: 17 })],
			{},
			[1, 0, 73, 73, 17] as const,
		],
	])('%s', async (_name, rest, msgs, byFile, [fin, tot, modPct, indPct, homePct]) => {
		publish(msgs, byFile, msgs.length > 0);
		await expectProgress(renderConsumers(rest), fin, tot, modPct, indPct, homePct);
	});

	it('reacts to history clearing and reconnect snapshots without retaining stale counts', async () => {
		const counts = message({ total_files: 10, completed: 2, failed: 1 });
		publish([counts]);
		const views = renderConsumers();
		await expectProgress(views, 3, 10, 30);
		publish([counts], {}, false);
		await expectProgress(views, 3, 10, 30);
		publish([], {}, false);
		await expectProgress(views, 1, 4, 25, 73, null);
		publish([message({ total_files: 8, completed: 4 })]);
		await expectProgress(views, 4, 8, 50);
	});
});
