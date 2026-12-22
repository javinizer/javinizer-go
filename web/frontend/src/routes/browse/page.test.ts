import { describe, it, expect, vi, beforeEach, afterEach, afterAll, beforeAll } from 'vitest';
import { cleanup, render, fireEvent, waitFor, within } from '@testing-library/svelte';
import { tick } from 'svelte';
import { notifyManager } from '@tanstack/svelte-query';
import { createMemoryStorage, createTestQueryClient } from '$lib/test-setup';
import {
	deferred,
	expectBrowserPath,
	makeBrowseEntry,
	makeBrowseResponse,
	openPathInput,
} from '$lib/test-fixtures';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import BrowsePage from './+page.svelte';
import { goto as mockGoto, replaceState as mockReplaceState } from '$app/navigation';
import {
	createOrganizeController,
	type OrganizeStatus,
} from '../review/[jobId]/logic/organize-controller';
import { decodeBrowseBootstrap, encodeBrowseBootstrap } from '$lib/browse-bootstrap';

const navigationPage = vi.hoisted(() => ({
	state: {} as App.PageState,
	url: new URL('http://localhost/browse'),
}));
vi.mock('$app/stores', async () => {
	const { readable } = await import('svelte/store');
	return { page: readable(navigationPage) };
});
vi.mock('$lib/api/client', () => ({
	apiClient: {
		getConfig: vi.fn(),
		getScrapers: vi.fn(),
		listProfiles: vi.fn(),
		getCurrentWorkingDirectory: vi.fn(),
		browse: vi.fn(),
		scan: vi.fn(),
		batchScrape: vi.fn(),
		getBatchJob: vi.fn(),
	},
}));
vi.mock('$lib/stores/background-job.svelte', () => ({ startJob: vi.fn() }));
vi.mock('$lib/stores/pending-scrape.svelte', () => ({
	setPendingScrape: vi.fn(),
	clearPendingScrape: vi.fn(),
	buildPendingScrapeSnapshot: vi.fn((input: Record<string, unknown>) => ({
		...input,
		update: false,
	})),
}));

const STORAGE_KEY_SCRAPE_STATE = 'javinizer_browse_scrape_state';
const savedSession = (globalThis as { sessionStorage?: Storage }).sessionStorage;
const savedLocal = (globalThis as { localStorage?: Storage }).localStorage;
beforeAll(() => {
	(globalThis as { sessionStorage?: Storage }).sessionStorage = createMemoryStorage();
	(globalThis as { localStorage?: Storage }).localStorage = createMemoryStorage();
});
afterAll(() => {
	(globalThis as { sessionStorage?: Storage }).sessionStorage = savedSession;
	(globalThis as { localStorage?: Storage }).localStorage = savedLocal;
});

const client = createTestQueryClient();
const apiClient = vi.mocked((await import('$lib/api/client')).apiClient);
const pendingSet = vi.mocked((await import('$lib/stores/pending-scrape.svelte')).setPendingScrape);

const mockConfig = (operation_mode = 'organize') => ({
	output: { folder_format: '', file_format: '', subfolder_format: [], operation_mode },
	api: { security: { allowed_directories: [] } },
});

const mockBrowse = (path: string, names = ['a.mp4', 'b.mp4']) =>
	makeBrowseResponse(
		path,
		names.map((n) => makeBrowseEntry(`${path}/${n}`, false, { size: 0 })),
	);

const makeBootstrap = (overrides: Record<string, unknown> = {}) => ({
	version: 1 as const,
	applyPlan: null,
	initialPath: '/old',
	destinationPath: '/output',
	forceRefresh: false,
	showScraperSelector: false,
	selectedScrapers: [] as string[],
	manualScrapeMode: false,
	planExpanded: true,
	...overrides,
});

const cookieBootstrap = () => {
	const raw = document.cookie
		.split('; ')
		.find((v) => v.startsWith('javinizer_browse_bootstrap='))
		?.split('=')[1];
	return raw ? decodeBrowseBootstrap(raw) : undefined;
};

const seedScrapeState = (overrides: Record<string, unknown> = {}) =>
	sessionStorage.setItem(
		STORAGE_KEY_SCRAPE_STATE,
		JSON.stringify({
			selectedFiles: [],
			operationMode: 'scrape',
			operationModeOverride: 'organize',
			operationModeOverrideTouched: false,
			forceRefresh: false,
			showScraperSelector: false,
			selectedScrapers: [],
			scalarStrategy: 'prefer-nfo',
			arrayStrategy: 'merge',
			manualScrapeMode: false,
			...overrides,
		}),
	);

const renderPage = (props: Record<string, unknown> = {}) =>
	render(BrowsePage, props, { wrapper: QueryClientWrapper, wrapperProps: { client } });

const navigateInput = async (view: ReturnType<typeof renderPage>, value: string) => {
	const input = await openPathInput(view);
	await fireEvent.input(input, { target: { value } });
	await fireEvent.keyDown(input, { key: 'Enter' });
	return input;
};

afterEach(() => {
	cleanup();
	vi.restoreAllMocks();
});

beforeEach(() => {
	vi.clearAllMocks();
	navigationPage.state = {};
	vi.mocked(mockReplaceState).mockImplementation((_url, state) => {
		navigationPage.state = state;
	});
	client.clear();
	document.cookie = 'javinizer_browse_bootstrap=; Max-Age=0; Path=/';
	apiClient.getConfig.mockResolvedValue(mockConfig() as never);
	apiClient.getScrapers.mockResolvedValue([
		{ name: 'javbus', display_title: 'javbus', enabled: true },
		{ name: 'javdb', display_title: 'javdb', enabled: false },
	] as never);
	apiClient.listProfiles.mockResolvedValue({ profiles: [], total: 0 } as never);
	apiClient.getCurrentWorkingDirectory.mockResolvedValue({ path: '/library' } as never);
	apiClient.browse.mockResolvedValue(mockBrowse('/library') as never);
	apiClient.batchScrape.mockResolvedValue({ job_id: 'job-1' } as never);
	sessionStorage.clear();
	localStorage.clear();
});

describe('/browse D4 — sessionStorage hydrate + Manual Scrape checkbox', () => {
	it.each([
		{
			name: 'legacy update snapshot maps to leave-in-place',
			seed: { operationMode: 'update' },
			check: async (v: ReturnType<typeof renderPage>) => {
				const leave = (await v.findByRole('radio', {
					name: /Leave video files in place/,
				})) as HTMLInputElement;
				await waitFor(() => expect(leave.checked).toBe(true));
			},
		},
		{
			name: 'untouched legacy scrape uses configured mode',
			configMode: 'in-place',
			input: '/library',
			output: '/other',
			seed: { operationMode: 'scrape' },
			check: async (v: ReturnType<typeof renderPage>) => {
				expect(await v.findByText('Rename in place', { exact: true })).toBeTruthy();
			},
		},
		{
			name: 'same-source legacy output implies rename-file',
			input: '/library',
			output: '/library',
			seed: { operationMode: 'scrape' },
			check: async (v: ReturnType<typeof renderPage>) => {
				expect(await v.findByText('Rename video file only', { exact: true })).toBeTruthy();
			},
		},
		{
			name: 'canonical v2 organize destination overrides stale localStorage',
			output: '/stale',
			seed: {
				version: 2,
				applyPlan: {
					version: 1,
					video_operation: 'organize',
					destination: '/persisted',
					nfo_output: 'write',
					media_policy: 'missing',
				},
			},
			check: async (v: ReturnType<typeof renderPage>) => {
				expect(await v.findByText('Destination: /persisted')).toBeTruthy();
			},
		},
		{
			name: 'preserves v2 null plan and migration warning',
			seed: {
				version: 2,
				applyPlan: null,
				planMigrationWarning: 'Select an operation again.',
				selectedFiles: ['/library/a.mp4'],
			},
			check: async (v: ReturnType<typeof renderPage>) => {
				await waitFor(() => expect(v.getByText('Select an operation again.')).toBeTruthy());
				expect((v.getAllByRole('radio') as HTMLInputElement[]).every((r) => !r.checked)).toBe(true);
			},
		},
	])('hydrates $name', async ({ configMode, input, output, seed, check }) => {
		if (configMode) apiClient.getConfig.mockResolvedValue(mockConfig(configMode) as never);
		if (input) localStorage.setItem('javinizer_input_path', input);
		if (output) localStorage.setItem('javinizer_output_path', output);
		seedScrapeState(seed);
		await check(renderPage());
	});

	it('hydrates selectedFiles on mount and toggles Manual Scrape into /manual handoff', async () => {
		seedScrapeState({
			selectedFiles: ['/library/kept-a.mp4', '/library/kept-b.mp4'],
			showScraperSelector: true,
			selectedScrapers: ['javbus'],
		});
		apiClient.browse.mockResolvedValue(
			mockBrowse('/library', ['kept-a.mp4', 'kept-b.mp4']) as never,
		);
		const v1 = renderPage();
		await v1.findAllByText('2 videos');
		expect(v1.getAllByText('kept-a.mp4').length).toBeGreaterThan(0);
		expect(v1.getAllByText('kept-b.mp4').length).toBeGreaterThan(0);
		expect(v1.getByText(/Scrape 2 Files/)).toBeTruthy();
		expect(pendingSet).not.toHaveBeenCalled();
		v1.unmount();

		seedScrapeState({ selectedFiles: ['/library/pick.mp4'] });
		apiClient.browse.mockResolvedValue(mockBrowse('/library', ['pick.mp4']) as never);
		const v2 = renderPage();
		await v2.findByText('pick.mp4');
		expect(v2.getByText(/Scrape 1 File/)).toBeTruthy();
		await fireEvent.click(v2.getByRole('button', { name: /Options/ }));
		const manualCheckbox = v2.getByLabelText(/Review & override IDs/) as HTMLInputElement;
		expect(manualCheckbox.checked).toBe(false);
		await fireEvent.click(manualCheckbox);
		expect(manualCheckbox.checked).toBe(true);
		expect(v2.getByText('Continue to manual review')).toBeTruthy();
		expect(v2.getByText('Manual')).toBeTruthy();
		expect(JSON.parse(sessionStorage.getItem(STORAGE_KEY_SCRAPE_STATE)!)).toMatchObject({
			manualScrapeMode: true,
			selectedFiles: ['/library/pick.mp4'],
		});
		await fireEvent.click(v2.getByText('Continue to manual review'));
		await waitFor(() => expect(pendingSet).toHaveBeenCalledTimes(1));
		expect(mockGoto).toHaveBeenCalledWith('/manual');
	});
});

describe('/browse — phantom selection pruning and SSR cookie persistence', () => {
	it('drops disappeared files on refresh, persists live-browsed dir in cookie, and prunes stale SSR selections', async () => {
		apiClient.browse
			.mockResolvedValueOnce(mockBrowse('/library', ['a.mp4', 'b.mp4']) as never)
			.mockResolvedValueOnce(mockBrowse('/library', ['b.mp4']) as never);
		const v1 = renderPage();
		await v1.findByText('a.mp4');
		await fireEvent.click(v1.getByText('a.mp4'));
		await v1.findAllByText('1 video');
		await fireEvent.click(v1.getByTitle('Refresh'));
		await waitFor(() =>
			expect(
				(v1.getByRole('button', { name: /^(Scrape|Update) 0 Files$/ }) as HTMLButtonElement)
					.disabled,
			).toBe(true),
		);
		v1.unmount();

		apiClient.browse.mockResolvedValue(mockBrowse('/library', []) as never);
		apiClient.getCurrentWorkingDirectory.mockResolvedValue({ path: '/cwd' } as never);
		const v2 = renderPage({
			data: { browseBootstrap: makeBootstrap({ initialPath: '/seed', destinationPath: '' }) },
		});
		await v2.findByRole('radio', { name: /Organize into another location/ });
		await waitFor(() => expect(cookieBootstrap()?.initialPath).toBe('/library'));
		v2.unmount();

		apiClient.browse.mockClear();
		seedScrapeState({ selectedFiles: ['/library/stale.mp4', '/library/kept.mp4'] });
		const v3 = renderPage({
			data: {
				initialPath: '/library',
				initialBrowse: mockBrowse('/library', ['kept.mp4']),
			},
		});
		await v3.findAllByText('kept.mp4');
		await waitFor(() => {
			expect(v3.queryByText('stale.mp4')).toBeNull();
			expect(v3.getAllByText('1 video').length).toBeGreaterThan(0);
		});
		expect(apiClient.browse).not.toHaveBeenCalled();
	});

	it.each([
		['other directory', '/elsewhere/kept.mp4', 'kept.mp4'],
		['subfolder', '/library/sub/deep.mp4', 'deep.mp4'],
	])('preserves selections from %s when refreshing /library', async (_label, path, name) => {
		apiClient.browse.mockResolvedValue(mockBrowse('/library', ['a.mp4']) as never);
		seedScrapeState({ selectedFiles: [path] });
		const view = renderPage();
		await view.findByText('a.mp4');
		expect(view.getByText(name)).toBeTruthy();
		await fireEvent.click(view.getByTitle('Refresh'));
		await waitFor(() => expect(apiClient.browse).toHaveBeenCalledTimes(2));
		expect(view.getByText(name)).toBeTruthy();
		expect((view.getByRole('button', { name: /1 File/ }) as HTMLButtonElement).disabled).toBe(
			false,
		);
	});
});

describe('browse location restoration and restore boundaries', () => {
	it.each(['Review Continue', 'Manual Back'])(
		'restores the last navigated path on %s with retained layout data',
		async () => {
			const data = { browseBootstrap: makeBootstrap({ destinationPath: '' }) };
			apiClient.browse.mockImplementation(async ({ path }) => mockBrowse(path) as never);
			const first = renderPage({ data });
			await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/old'));
			await waitFor(() => expectBrowserPath(first, '/old'));
			await navigateInput(first, '/last-scraped');
			await waitFor(() =>
				expect(localStorage.getItem('javinizer_input_path')).toBe('/last-scraped'),
			);
			first.unmount();
			for (let i = 0; i < 2; i++) {
				apiClient.browse.mockClear();
				const next = renderPage({ data });
				await waitFor(() =>
					expect(apiClient.browse).toHaveBeenCalledExactlyOnceWith({
						path: '/last-scraped',
						scope: 'operation',
					}),
				);
				expect(localStorage.getItem('javinizer_input_path')).toBe('/last-scraped');
				next.unmount();
			}
		},
	);

	it('restores saved path without bootstrap, honors SSR/explicit paths, and tolerates denied storage', async () => {
		const bootstrap = makeBootstrap();
		localStorage.setItem('javinizer_input_path', '/last-scraped');
		apiClient.browse.mockImplementation(async ({ path }) => mockBrowse(path) as never);
		const v0 = renderPage();
		await waitFor(() => expect(apiClient.browse).toHaveBeenCalled());
		expect(apiClient.browse.mock.calls[0][0].path).toBe('/last-scraped');
		v0.unmount();

		apiClient.browse.mockClear();
		localStorage.setItem('javinizer_input_path', '/stale-local');
		const vSsr = renderPage({
			data: {
				initialPath: '/server',
				initialBrowse: mockBrowse('/server'),
				browseBootstrap: bootstrap,
			},
		});
		await vSsr.findByText('a.mp4');
		expectBrowserPath(vSsr, '/server');
		expect(apiClient.browse).not.toHaveBeenCalled();
		expect(localStorage.getItem('javinizer_input_path')).toBe('/server');
		vSsr.unmount();

		const vAfterSsr = renderPage({ data: { browseBootstrap: bootstrap } });
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledExactlyOnceWith({
				path: '/server',
				scope: 'operation',
			}),
		);
		vAfterSsr.unmount();

		apiClient.browse.mockClear();
		sessionStorage.clear();
		localStorage.setItem('javinizer_input_path', '/saved');
		localStorage.setItem('javinizer_output_path', '/separate-output');
		const vExp = renderPage({ data: { initialPath: '/explicit', browseBootstrap: bootstrap } });
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledExactlyOnceWith({
				path: '/explicit',
				scope: 'operation',
			}),
		);
		expect(localStorage.getItem('javinizer_output_path')).toBe('/separate-output');
		await waitFor(() => expect(cookieBootstrap()?.destinationPath).toBe('/output'));
		vExp.unmount();

		for (const fn of ['getItem', 'setItem', 'removeItem'] as const) {
			vi.spyOn(localStorage, fn).mockImplementation(() => {
				throw new Error('storage denied');
			});
		}
		const vDenied = renderPage({ data: { browseBootstrap: bootstrap } });
		await vDenied.findByText('a.mp4');
		expect(vDenied.queryByText('storage denied')).toBeNull();
		await fireEvent.click(vDenied.getByRole('button', { name: 'Reset Paths' }));
		await waitFor(() => expectBrowserPath(vDenied, '/library'));
	});

	it('handles invalid saved path, failed CWD lookup, and Reset Paths boundaries', async () => {
		const bootstrap = makeBootstrap();
		localStorage.setItem('javinizer_input_path', '/missing');
		document.cookie = `javinizer_browse_bootstrap=${encodeBrowseBootstrap(bootstrap)}; Path=/`;
		const save = vi.spyOn(localStorage, 'setItem');
		apiClient.browse.mockRejectedValueOnce(new Error('Directory no longer exists'));
		const vErr = renderPage({ data: { browseBootstrap: bootstrap } });
		await vErr.findByText('Directory no longer exists');
		expect(apiClient.browse).toHaveBeenCalledExactlyOnceWith({
			path: '/missing',
			scope: 'operation',
		});
		expect(save).not.toHaveBeenCalledWith('javinizer_input_path', expect.anything());
		expect(cookieBootstrap()?.initialPath).toBe('/old');
		vErr.unmount();
		save.mockRestore();

		localStorage.clear();
		apiClient.browse.mockImplementation(async ({ path }) => mockBrowse(path) as never);
		apiClient.getCurrentWorkingDirectory.mockRejectedValueOnce(new Error('CWD unavailable'));
		client.clear();
		const vCwd = renderPage();
		await navigateInput(vCwd, '/recovered');
		await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/recovered'));
		vCwd.unmount();

		localStorage.clear();
		client.clear();
		apiClient.browse.mockClear();
		apiClient.scan.mockResolvedValue({ files: [] } as never);
		const vReset = renderPage();
		await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/library'));
		await fireEvent.click(vReset.getByRole('button', { name: 'Add all JAV files' }));
		await waitFor(() => expect(apiClient.scan).toHaveBeenCalledTimes(1));
		await waitFor(() =>
			expect(
				(vReset.getByRole('button', { name: 'Add all JAV files' }) as HTMLButtonElement).disabled,
			).toBe(false),
		);
		await navigateInput(vReset, '/another');
		await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/another'));
		await fireEvent.click(vReset.getByRole('button', { name: 'Reset Paths' }));
		await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/library'));
		expect(apiClient.browse.mock.calls.map(([r]) => r.path)).toEqual([
			'/library',
			'/another',
			'/library',
		]);
		expect(apiClient.scan).toHaveBeenCalledTimes(1);
		vReset.unmount();

		apiClient.browse.mockClear();
		const vSsrReset = renderPage({
			data: { initialPath: '/server', initialBrowse: mockBrowse('/server') },
		});
		await vSsrReset.findByText('a.mp4');
		await fireEvent.click(vSsrReset.getByRole('button', { name: 'Reset Paths' }));
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledExactlyOnceWith({
				path: '/library',
				scope: 'operation',
			}),
		);
	});
});

describe('Docker update return, controller redirect, and stale async guards', () => {
	it.each(['completed', 'organized', 'failed'])(
		'keeps nested source after %s update, repeated remount, and fresh bootstrap',
		async (status) => {
			const data = { browseBootstrap: makeBootstrap() };
			const source = '/old/nested';
			apiClient.browse.mockImplementation(
				async ({ path }) =>
					(path === '/old'
						? makeBrowseResponse(path, [makeBrowseEntry(source, true)])
						: mockBrowse(path)) as never,
			);
			apiClient.getBatchJob.mockResolvedValue({
				status,
				failed: status === 'failed' ? 1 : 0,
			} as never);
			const first = renderPage({ data });
			await fireEvent.click(await first.findByRole('button', { name: /nested/ }));
			await waitFor(() => expectBrowserPath(first, source));
			await fireEvent.click(first.getByRole('radio', { name: /Leave video files in place/ }));
			await fireEvent.click(first.getByRole('button', { name: /a.mp4/ }));
			await fireEvent.click(first.getByRole('button', { name: /^Update 1/ }));
			await waitFor(() =>
				expect(apiClient.batchScrape).toHaveBeenCalledWith(
					expect.objectContaining({
						files: [`${source}/a.mp4`],
						apply_plan: expect.objectContaining({ video_operation: 'leave-in-place' }),
					}),
				),
			);
			await waitFor(() => expect(apiClient.getBatchJob).toHaveBeenCalledWith('job-1'));
			expectBrowserPath(first, source);
			first.unmount();
			for (let i = 0; i < 2; i++) {
				apiClient.browse.mockClear();
				const next = renderPage({ data });
				await waitFor(() =>
					expect(apiClient.browse).toHaveBeenCalledExactlyOnceWith({
						path: source,
						scope: 'operation',
					}),
				);
				expectBrowserPath(next, source);
				next.unmount();
			}
			const decoded = cookieBootstrap();
			expect(decoded?.initialPath).toBe(source);
			apiClient.browse.mockClear();
			const refreshed = renderPage({ data: { browseBootstrap: decoded } });
			await waitFor(() =>
				expect(apiClient.browse).toHaveBeenCalledExactlyOnceWith({
					path: source,
					scope: 'operation',
				}),
			);
			expectBrowserPath(refreshed, source);
		},
	);

	it('restores last source on real organize-controller redirect and preserves stale local storage on quota failure', async () => {
		const data = { browseBootstrap: makeBootstrap() };
		apiClient.browse.mockImplementation(async ({ path }) => mockBrowse(path) as never);
		const before = renderPage({ data });
		await waitFor(() => expectBrowserPath(before, '/old'));
		await navigateInput(before, '/last-updated');
		await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/last-updated'));
		before.unmount();

		apiClient.browse.mockClear();
		let status: OrganizeStatus = 'idle';
		let expected: string[] = [];
		const statuses = new Map<string, { status: string }>();
		const sourceFile = '/last-updated/a.mp4';
		const job = {
			id: 'job-1',
			status: 'completed',
			results: {
				[sourceFile]: {
					file_path: sourceFile,
					status: 'completed',
					movie: { id: 'GOOD-001', title: 'Synthetic metadata' },
				},
			},
			failed: 0,
			apply_generation: 0,
		};
		const controller = createOrganizeController({
			getJobId: () => 'job-1',
			getIsUpdateMode: () => true,
			getJob: () => job as never,
			setJob: () => {},
			getDestinationPath: () => '/output',
			getOrganizeOperation: () => 'move',
			getOperationMode: () => 'organize',
			getEditedMovies: () => new Map(),
			saveAllEdits: async () => {},
			getOrganizeStatus: () => status,
			setOrganizeStatus: (next) => {
				status = next;
			},
			setOrganizing: () => {},
			setOrganizeProgress: () => {},
			getFileStatuses: () => statuses,
			getExpectedOrganizeFilePaths: () => expected,
			setExpectedOrganizeFilePaths: (next) => {
				expected = next;
			},
			clearWebSocketMessages: () => {},
			toastSuccess: () => {},
			toastError: () => {},
			toastInfo: () => {},
			navigateBrowse: () => {
				void mockGoto('/browse');
			},
			api: {
				getBatchJob: async () => job as never,
				organizeBatchJob: async () => ({ apply_generation: ++job.apply_generation }),
				updateBatchJob: async () => ({ apply_generation: ++job.apply_generation }),
			},
			completionDelayMs: 0,
			redirectDelayMs: 0,
			pollIntervalMs: 1,
		});
		vi.mocked(mockGoto).mockImplementation(async () => {
			renderPage({ data });
		});
		try {
			await controller.updateAll();
			await waitFor(() => expect(mockGoto).toHaveBeenCalledWith('/browse'));
			await waitFor(() =>
				expect(apiClient.browse).toHaveBeenCalledExactlyOnceWith({
					path: '/last-updated',
					scope: 'operation',
				}),
			);
			expect(status).toBe('completed');
			expect(expected).toEqual([sourceFile]);
			expect(statuses.get(sourceFile)?.status).toBe('success');
		} finally {
			controller.cleanup();
			vi.mocked(mockGoto).mockReset();
		}

		cleanup();
		localStorage.setItem('javinizer_input_path', '/old');
		const originalSetItem = localStorage.setItem.bind(localStorage);
		vi.spyOn(localStorage, 'setItem').mockImplementation((key, value) => {
			if (key === 'javinizer_input_path')
				throw new DOMException('Synthetic write failure', 'QuotaExceededError');
			originalSetItem(key, value);
		});
		const qBefore = renderPage({ data });
		await waitFor(() => expectBrowserPath(qBefore, '/old'));
		await navigateInput(qBefore, '/new');
		await waitFor(() => expectBrowserPath(qBefore, '/new'));
		await waitFor(() => expect(cookieBootstrap()?.initialPath).toBe('/new'));
		expect(localStorage.getItem('javinizer_input_path')).toBe('/old');
		qBefore.unmount();
		apiClient.browse.mockClear();
		const qAfter = renderPage({ data });
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledExactlyOnceWith({
				path: '/old',
				scope: 'operation',
			}),
		);
		expectBrowserPath(qAfter, '/old');
	});

	it.each(['before leaving Browse', 'after returning from Review'])(
		'does not let a held old listing overwrite source storage %s',
		async (releasePoint) => {
			const oldListing = deferred<ReturnType<typeof mockBrowse>>();
			try {
				const data = { browseBootstrap: makeBootstrap() };
				apiClient.browse.mockImplementation(({ path }) =>
					path === '/old'
						? (oldListing.promise as never)
						: (Promise.resolve(mockBrowse(path)) as never),
				);
				const first = renderPage({ data });
				await waitFor(() =>
					expect(apiClient.browse).toHaveBeenCalledWith({ path: '/old', scope: 'operation' }),
				);
				await navigateInput(first, '/new');
				await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/new'));
				if (releasePoint === 'before leaving Browse') {
					oldListing.resolve(mockBrowse('/old'));
					await oldListing.promise;
					await tick();
					expectBrowserPath(first, '/new');
				}
				first.unmount();
				const returned = renderPage({ data });
				await returned.findByRole('button', { name: /a.mp4/ });
				expect(apiClient.browse.mock.calls.filter(([r]) => r.path === '/new')).toHaveLength(2);
				await waitFor(() => expectBrowserPath(returned, '/new'));
				if (releasePoint === 'after returning from Review') {
					oldListing.resolve(mockBrowse('/old'));
					await oldListing.promise;
					await tick();
				}
				expect(localStorage.getItem('javinizer_input_path')).toBe('/new');
				expectBrowserPath(returned, '/new');
				expect(cookieBootstrap()?.initialPath).toBe('/new');
			} finally {
				oldListing.resolve(mockBrowse('/old'));
				await oldListing.promise;
				await tick();
			}
		},
	);

	it('ignores older shared CWD resolution and unsuperseded unmounted refresh', async () => {
		const oldCwd = deferred<{ path: string }>();
		const request = client.fetchQuery({ queryKey: ['cwd'], queryFn: () => oldCwd.promise });
		try {
			localStorage.setItem('javinizer_input_path', '/new');
			apiClient.browse.mockImplementation(async ({ path }) => mockBrowse(path) as never);
			const first = renderPage();
			await waitFor(() => expectBrowserPath(first, '/new'));
			first.unmount();
			const returned = renderPage();
			await returned.findByRole('button', { name: /a.mp4/ });
			await waitFor(() => expectBrowserPath(returned, '/new'));
			oldCwd.resolve({ path: '/old' });
			await request;
			await new Promise<void>((resolve) => notifyManager.schedule(resolve));
			await tick();
			expect(client.getQueryData(['cwd'])).toEqual({ path: '/old' });
			expect(localStorage.getItem('javinizer_input_path')).toBe('/new');
			expectBrowserPath(returned, '/new');
			expect(apiClient.browse.mock.calls.map(([r]) => r.path)).toEqual(['/new', '/new']);
			returned.unmount();
		} finally {
			oldCwd.resolve({ path: '/old' });
			await request.catch(() => {});
		}

		const heldRefresh = deferred<ReturnType<typeof mockBrowse>>();
		let oldRequests = 0;
		localStorage.setItem('javinizer_input_path', '/old');
		localStorage.setItem('javinizer_output_path', '/output');
		apiClient.browse.mockImplementation(({ path }) => {
			if (path === '/old' && ++oldRequests === 2) return heldRefresh.promise as never;
			return Promise.resolve(mockBrowse(path)) as never;
		});
		try {
			const first = renderPage();
			await first.findByRole('button', { name: /a.mp4/ });
			await fireEvent.click(first.getByTitle('Refresh'));
			await waitFor(() => expect(oldRequests).toBe(2));
			first.unmount();
			const returned = renderPage();
			await returned.findByRole('button', { name: /a.mp4/ });
			const input = await navigateInput(returned, '/new');
			await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/new'));
			heldRefresh.resolve(mockBrowse('/old'));
			await heldRefresh.promise;
			await tick();
			expect(localStorage.getItem('javinizer_input_path')).toBe('/new');
			expect(input.value).toBe('/new');
		} finally {
			heldRefresh.resolve(mockBrowse('/old'));
			await heldRefresh.promise;
			await tick();
		}
	});
});

describe('Jobs completion source handoff, offline evidence, folder selection, and plan loading', () => {
	it('consumes one-shot job source across normal, quota-failed, and missing-source visits', async () => {
		localStorage.setItem('javinizer_input_path', '/old');
		navigationPage.state = { browseReturnPath: '/job-source' };
		apiClient.browse.mockImplementation(async ({ path }) => mockBrowse(path) as never);
		const v1 = renderPage();
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledWith(
				expect.objectContaining({ path: '/job-source' }),
			),
		);
		await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/job-source'));
		expect(navigationPage.state.browseReturnPath).toBeUndefined();
		v1.unmount();

		localStorage.setItem('javinizer_input_path', '/later');
		apiClient.browse.mockClear();
		const v1b = renderPage();
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledWith(expect.objectContaining({ path: '/later' })),
		);
		v1b.unmount();

		localStorage.setItem('javinizer_input_path', '/old');
		navigationPage.state = { browseReturnPath: '/job-source' };
		const save = localStorage.setItem.bind(localStorage);
		const setSpy = vi.spyOn(localStorage, 'setItem').mockImplementation((key, value) => {
			if (key === 'javinizer_input_path') throw new DOMException('blocked', 'QuotaExceededError');
			save(key, value);
		});
		const v2 = renderPage();
		await waitFor(() => expectBrowserPath(v2, '/job-source'));
		await v2.findByText('a.mp4', { exact: true });
		expect(localStorage.getItem('javinizer_input_path')).toBe('/old');
		expect(navigationPage.state.browseReturnPath).toBeUndefined();
		v2.unmount();
		setSpy.mockRestore();

		localStorage.setItem('javinizer_input_path', '/old');
		navigationPage.state = { browseReturnPath: '/vanished' };
		apiClient.browse.mockRejectedValueOnce(new Error('synthetic missing source'));
		const v3 = renderPage();
		await v3.findByText('synthetic missing source');
		expect(localStorage.getItem('javinizer_input_path')).toBe('/old');
		expect(navigationPage.state.browseReturnPath).toBeUndefined();
		v3.unmount();
		apiClient.browse.mockClear();
		renderPage();
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledWith({ path: '/old', scope: 'operation' }),
		);
	});

	it.each([false, true])(
		'offline evidence never restores from persisted browse state (enabled=%s)',
		async (enabled) => {
			localStorage.setItem('javinizer_input_path', '/library');
			localStorage.setItem('javinizer_output_path', '/out');
			seedScrapeState({
				selectedFiles: ['/library/a.mp4'],
				selectedScrapers: ['javbus'],
				showScraperSelector: true,
				showOfflineEvidence: true,
			});
			apiClient.getBatchJob.mockResolvedValue({ status: 'completed', results: {} } as never);
			const view = renderPage();
			await fireEvent.click(view.getByRole('button', { name: /Options/ }));
			const option = (await view.findByRole('checkbox', {
				name: /Show offline R18/,
			})) as HTMLInputElement;
			expect(option.checked).toBe(false);
			if (enabled) await fireEvent.click(option);
			await fireEvent.click(await view.findByRole('button', { name: /Scrape 1 File/ }));
			await waitFor(() => expect(apiClient.batchScrape).toHaveBeenCalledTimes(1));
			const request = apiClient.batchScrape.mock.calls[0][0];
			if (enabled) expect(request.show_offline_evidence).toBe(true);
			else expect(request).not.toHaveProperty('show_offline_evidence');
			await waitFor(() => expect(option.checked).toBe(false));
			expect(
				JSON.parse(sessionStorage.getItem(STORAGE_KEY_SCRAPE_STATE) ?? '{}'),
			).not.toHaveProperty('showOfflineEvidence');
		},
	);

	it('handles folder selection, movie ID badges, Clear All, and apply-plan loading states', async () => {
		const panel = () => within(document.querySelector<HTMLElement>('#browse-selection')!);
		const folderListing = makeBrowseResponse('/library', [
			makeBrowseEntry('/library/Season', true),
			makeBrowseEntry('/library/a.mp4', false, { size: 0, movie_id: 'AAA-001' }),
		]);
		apiClient.browse.mockResolvedValue(folderListing as never);
		apiClient.scan.mockResolvedValue({
			files: [
				{
					name: 'x.mp4',
					path: '/library/Season/x.mp4',
					is_dir: false,
					size: 1,
					mod_time: '',
					matched: true,
					movie_id: 'XXX-001',
				},
				{
					name: 'y.mp4',
					path: '/library/Season/disc2/y.mp4',
					is_dir: false,
					size: 1,
					mod_time: '',
					matched: true,
				},
				{
					name: 'junk.mp4',
					path: '/library/Season/junk.mp4',
					is_dir: false,
					size: 1,
					mod_time: '',
					matched: false,
				},
			],
			count: 3,
		} as never);
		const view = renderPage();
		await view.findByText('a.mp4');
		expect(panel().getByText('No videos selected yet')).toBeTruthy();

		const folderBox = view.getByRole('checkbox', { name: 'Select all JAV files in Season' });
		await fireEvent.click(folderBox);
		expect(apiClient.scan).toHaveBeenCalledWith(
			expect.objectContaining({ path: '/library/Season', recursive: true }),
		);
		await waitFor(() => expect(folderBox.getAttribute('aria-checked')).toBe('true'));
		expect(panel().getByText('2 videos')).toBeTruthy();
		expect(panel().getByText('XXX-001')).toBeTruthy();
		expect(panel().getByTitle('/library/Season/disc2')).toBeTruthy();
		expect(panel().queryByText('junk.mp4')).toBeNull();
		expect(view.getByRole('button', { name: /^Scrape 2 Files/ })).toBeTruthy();

		await fireEvent.click(panel().getByRole('button', { name: 'Remove x.mp4' }));
		expect(folderBox.getAttribute('aria-checked')).toBe('mixed');
		await fireEvent.click(folderBox);
		await waitFor(() => expect(folderBox.getAttribute('aria-checked')).toBe('true'));
		await fireEvent.click(folderBox);
		expect(folderBox.getAttribute('aria-checked')).toBe('false');
		expect(panel().getByText('No videos selected yet')).toBeTruthy();

		await fireEvent.click(view.getByRole('checkbox', { name: 'Select a.mp4' }));
		expect(panel().getByText('AAA-001')).toBeTruthy();
		await fireEvent.click(panel().getByText('Clear All'));
		expect(panel().getByText('No videos selected yet')).toBeTruthy();
		view.unmount();

		client.clear();
		const cfgReq = deferred<unknown>();
		apiClient.getConfig.mockReturnValueOnce(cfgReq.promise as never);
		const vLoad = renderPage();
		await vLoad.findByText('a.mp4');
		expect(vLoad.queryByText('Select a video file operation.')).toBeNull();
		expect(vLoad.queryByRole('alert')).toBeNull();
		cfgReq.resolve(mockConfig());
		await waitFor(() =>
			expect(vLoad.getAllByText(/Organize videos into another location/).length).toBeGreaterThan(0),
		);
		expect(vLoad.queryByText('Select a video file operation.')).toBeNull();
		vLoad.unmount();

		client.clear();
		sessionStorage.setItem(
			STORAGE_KEY_SCRAPE_STATE,
			JSON.stringify({ version: 2, applyPlan: null, selectedFiles: [] }),
		);
		const vNull = renderPage();
		expect(await vNull.findByText('Select a video file operation.')).toBeTruthy();
	});
});
