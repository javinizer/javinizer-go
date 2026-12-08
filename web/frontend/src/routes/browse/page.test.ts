import { describe, it, expect, vi, beforeEach, afterEach, afterAll, beforeAll } from 'vitest';
import { cleanup, render, fireEvent, waitFor, within } from '@testing-library/svelte';
import { tick } from 'svelte';
import { QueryClient, notifyManager } from '@tanstack/svelte-query';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import BrowsePage from './+page.svelte';
import { goto as mockGoto, replaceState as mockReplaceState } from '$app/navigation';
import {
	createOrganizeController,
	type OrganizeStatus,
} from '../review/[jobId]/logic/organize-controller';
import { decodeBrowseBootstrap, encodeBrowseBootstrap } from '$lib/browse-bootstrap';

const BROWSER_PATH_PLACEHOLDER = 'Enter path (e.g., /path/to/videos)';

function expectBrowserPath(view: { container: HTMLElement }, path: string) {
	expect(
		view.container.querySelector('[data-current-path]')?.getAttribute('data-current-path'),
	).toBe(path);
}

async function openPathInput(view: {
	queryByTitle: (title: string) => HTMLElement | null;
	getByPlaceholderText: (text: string) => HTMLElement;
}): Promise<HTMLInputElement> {
	await waitFor(() => {
		if (!view.queryByTitle('Edit path')) view.getByPlaceholderText(BROWSER_PATH_PLACEHOLDER);
	});
	const edit = view.queryByTitle('Edit path');
	if (edit) await fireEvent.click(edit);
	return view.getByPlaceholderText(BROWSER_PATH_PLACEHOLDER) as HTMLInputElement;
}

const navigationPage = vi.hoisted(() => ({
	state: {} as App.PageState,
	url: new URL('http://localhost/browse'),
}));
vi.mock('$app/stores', async () => {
	const { readable } = await import('svelte/store');
	return { page: readable(navigationPage) };
});

// STORAGE_KEY must mirror +page.svelte exactly. A Back round-trip from /manual
// preserves /browse selection because this snapshot is re-read on mount.
const STORAGE_KEY_SCRAPE_STATE = 'javinizer_browse_scrape_state';

// This project's jsdom env does not expose localStorage/sessionStorage on the
// global scope, but +page.svelte reads bare `localStorage`/`sessionStorage`
// without a typeof guard. Install a minimal Map-backed Storage shim so the
// component's $effects and the test's seed/read both work.
function createStorage(): Storage {
	let store = new Map<string, string>();
	return {
		get length() {
			return store.size;
		},
		clear: () => {
			store.clear();
		},
		getItem: (k: string) => (store.has(k) ? (store.get(k) as string) : null),
		key: (i: number) => Array.from(store.keys())[i] ?? null,
		removeItem: (k: string) => {
			store.delete(k);
		},
		setItem: (k: string, v: string) => {
			store.set(k, String(v));
		},
	};
}

const savedSession = (globalThis as { sessionStorage?: Storage }).sessionStorage;
const savedLocal = (globalThis as { localStorage?: Storage }).localStorage;

beforeAll(() => {
	(globalThis as { sessionStorage?: Storage }).sessionStorage = createStorage();
	(globalThis as { localStorage?: Storage }).localStorage = createStorage();
});

// jsdom lacks the Web Animations API; +page.svelte uses animate:flip and
// transition:fade/slide on mount-rendered blocks, so polyfill animate().
// jsdom lacks matchMedia — Svelte's MediaQuery (used for prefers-reduced-motion) needs it.
if (!window.matchMedia) {
	window.matchMedia = (q: string) => ({
		matches: false,
		media: q,
		onchange: null,
		addEventListener: () => {},
		removeEventListener: () => {},
		addListener: () => {},
		removeListener: () => {},
		dispatchEvent: () => false,
	});
}
const savedAnimate = window.Element.prototype.animate;
const savedGetAnimations = window.Element.prototype.getAnimations;
window.Element.prototype.getAnimations = function () {
	return [];
};
window.Element.prototype.animate = function () {
	return {
		onfinish: null as ((this: unknown, ev: AnimationPlaybackEvent) => unknown) | null,
		oncancel: null as ((this: unknown, ev: AnimationPlaybackEvent) => unknown) | null,
		cancel() {},
		finish() {},
		play() {},
		pause() {},
		currentTime: 0,
	} as unknown as Animation;
};

afterAll(() => {
	window.Element.prototype.animate = savedAnimate;
	window.Element.prototype.getAnimations = savedGetAnimations;
	(globalThis as { sessionStorage?: Storage }).sessionStorage = savedSession;
	(globalThis as { localStorage?: Storage }).localStorage = savedLocal;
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

vi.mock('$lib/stores/background-job.svelte', () => ({
	startJob: vi.fn(),
}));

// Spies are created inside the factory (hoisting-safe) and captured below via
// dynamic import, matching the manual/page.test.ts pattern.
vi.mock('$lib/stores/pending-scrape.svelte', () => ({
	setPendingScrape: vi.fn(),
	clearPendingScrape: vi.fn(),
	buildPendingScrapeSnapshot: vi.fn((input: Record<string, unknown>) => ({
		...input,
		update: false,
	})),
}));

const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
const mod = await import('$lib/api/client');
const apiClient = vi.mocked(mod.apiClient);
const pending = await import('$lib/stores/pending-scrape.svelte');
const pendingSet = vi.mocked(pending.setPendingScrape);

function mockScraper(name: string, enabled = true) {
	return {
		name,
		display_title: name,
		enabled,
	};
}

function mockConfig() {
	return {
		output: {
			folder_format: '',
			file_format: '',
			subfolder_format: [],
			operation_mode: 'organize',
		},
		api: { security: { allowed_directories: [] } },
	};
}

function mockBrowseResponse(path: string) {
	return {
		current_path: path,
		parent_path: '',
		items: [
			{
				name: 'a.mp4',
				path: `${path}/a.mp4`,
				is_dir: false,
				size: 0,
				mod_time: '2024-01-01T00:00:00Z',
			},
			{
				name: 'b.mp4',
				path: `${path}/b.mp4`,
				is_dir: false,
				size: 0,
				mod_time: '2024-01-01T00:00:00Z',
			},
		],
	};
}

function renderPage(props: Record<string, unknown> = {}) {
	return render(BrowsePage, props, {
		wrapper: QueryClientWrapper,
		wrapperProps: { client },
	});
}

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
		mockScraper('javbus', true),
		mockScraper('javdb', false),
	] as never);
	apiClient.listProfiles.mockResolvedValue({ profiles: [], total: 0 } as never);
	apiClient.getCurrentWorkingDirectory.mockResolvedValue({ path: '/library' } as never);
	apiClient.browse.mockResolvedValue(mockBrowseResponse('/library') as never);
	apiClient.batchScrape.mockResolvedValue({ job_id: 'job-1' } as never);
	sessionStorage.clear();
	localStorage.clear();
});

describe('/browse D4 — sessionStorage hydrate + Manual Scrape checkbox', () => {
	it('migrates a legacy update snapshot without treating its hidden organize value as contradictory', async () => {
		sessionStorage.setItem(
			STORAGE_KEY_SCRAPE_STATE,
			JSON.stringify({
				operationMode: 'update',
				operationModeOverride: 'organize',
				operationModeOverrideTouched: false,
				selectedFiles: [],
				selectedScrapers: [],
				scalarStrategy: 'prefer-nfo',
				arrayStrategy: 'merge',
			}),
		);
		const { findByRole } = renderPage();
		const leave = (await findByRole('radio', {
			name: /Leave video files in place/,
		})) as HTMLInputElement;
		await waitFor(() => expect(leave.checked).toBe(true));
	});

	it('uses configured effective mode for an untouched legacy scrape snapshot', async () => {
		apiClient.getConfig.mockResolvedValue({
			...mockConfig(),
			output: { ...mockConfig().output, operation_mode: 'in-place' },
		} as never);
		localStorage.setItem('javinizer_input_path', '/library');
		localStorage.setItem('javinizer_output_path', '/other');
		sessionStorage.setItem(
			STORAGE_KEY_SCRAPE_STATE,
			JSON.stringify({
				operationMode: 'scrape',
				operationModeOverride: 'organize',
				operationModeOverrideTouched: false,
				selectedFiles: [],
				selectedScrapers: [],
			}),
		);
		const { findByText } = renderPage();
		expect(await findByText('Rename in place', { exact: true })).toBeTruthy();
	});

	it('restores the legacy implied rename-file mode for same-source output', async () => {
		localStorage.setItem('javinizer_input_path', '/library');
		localStorage.setItem('javinizer_output_path', '/library');
		sessionStorage.setItem(
			STORAGE_KEY_SCRAPE_STATE,
			JSON.stringify({
				operationMode: 'scrape',
				operationModeOverride: 'organize',
				operationModeOverrideTouched: false,
				selectedFiles: [],
				selectedScrapers: [],
			}),
		);
		const { findByText } = renderPage();
		expect(await findByText('Rename video file only', { exact: true })).toBeTruthy();
	});
	it('hydrates the canonical organize destination instead of stale local storage', async () => {
		localStorage.setItem('javinizer_output_path', '/stale');
		sessionStorage.setItem(
			STORAGE_KEY_SCRAPE_STATE,
			JSON.stringify({
				version: 2,
				applyPlan: {
					version: 1,
					video_operation: 'organize',
					destination: '/persisted',
					nfo_output: 'write',
					media_policy: 'missing',
				},
				selectedFiles: [],
				forceRefresh: false,
				showScraperSelector: false,
				selectedScrapers: [],
				manualScrapeMode: false,
			}),
		);
		const { findByText } = renderPage();
		expect(await findByText('Destination: /persisted')).toBeTruthy();
	});

	it('preserves a version-2 null plan and warning across refresh', async () => {
		sessionStorage.setItem(
			STORAGE_KEY_SCRAPE_STATE,
			JSON.stringify({
				version: 2,
				applyPlan: null,
				planMigrationWarning: 'Select an operation again.',
				selectedFiles: ['/library/a.mp4'],
				forceRefresh: false,
				showScraperSelector: false,
				selectedScrapers: [],
				manualScrapeMode: false,
			}),
		);
		const { getByText, getAllByRole } = renderPage();
		await waitFor(() => expect(getByText('Select an operation again.')).toBeTruthy());
		expect((getAllByRole('radio') as HTMLInputElement[]).every((radio) => !radio.checked)).toBe(
			true,
		);
	});

	it('4.5 (P0-5): hydrates selectedFiles + globals from sessionStorage on mount (Back round-trip preserves selection)', async () => {
		const seed = {
			selectedFiles: ['/library/kept-a.mp4', '/library/kept-b.mp4'],
			operationMode: 'scrape',
			operationModeOverride: 'organize',
			operationModeOverrideTouched: false,
			forceRefresh: false,
			showScraperSelector: true,
			selectedScrapers: ['javbus'],
			selectedPreset: undefined,
			scalarStrategy: 'prefer-nfo',
			arrayStrategy: 'merge',
			manualScrapeMode: false,
		};
		sessionStorage.setItem(STORAGE_KEY_SCRAPE_STATE, JSON.stringify(seed));

		// The seeded selections genuinely exist in /library (a real Back
		// round-trip would list them), so the browse mock reflects that —
		// otherwise phantom-selection pruning would (correctly) drop them.
		apiClient.browse.mockResolvedValue({
			current_path: '/library',
			parent_path: '',
			items: [
				{
					name: 'kept-a.mp4',
					path: '/library/kept-a.mp4',
					is_dir: false,
					size: 0,
					mod_time: '2024-01-01T00:00:00Z',
				},
				{
					name: 'kept-b.mp4',
					path: '/library/kept-b.mp4',
					is_dir: false,
					size: 0,
					mod_time: '2024-01-01T00:00:00Z',
				},
			],
		} as never);

		const { findAllByText, getByText, getAllByText } = renderPage();

		await findAllByText('2 videos');
		expect(getAllByText('kept-a.mp4').length).toBeGreaterThan(0);
		expect(getAllByText('kept-b.mp4').length).toBeGreaterThan(0);

		// manualScrapeMode:false ⇒ primary action stays the Scrape path.
		expect(getByText(/Scrape 2 Files/)).toBeTruthy();
		expect(pendingSet).not.toHaveBeenCalled();
	});

	it('4.6 (P1-26): toggling "Manual Scrape" flips the primary action, snapshots manualScrapeMode=true, and goto(\'/manual\')', async () => {
		// Pre-seed a single selection so the action button is enabled.
		sessionStorage.setItem(
			STORAGE_KEY_SCRAPE_STATE,
			JSON.stringify({
				selectedFiles: ['/library/pick.mp4'],
				operationMode: 'scrape',
				operationModeOverride: 'organize',
				operationModeOverrideTouched: false,
				forceRefresh: false,
				showScraperSelector: false,
				selectedScrapers: [],
				selectedPreset: undefined,
				scalarStrategy: 'prefer-nfo',
				arrayStrategy: 'merge',
				manualScrapeMode: false,
			}),
		);

		// The seeded selection genuinely exists in /library, so the browse mock
		// reflects that (otherwise phantom-selection pruning would drop it).
		apiClient.browse.mockResolvedValue({
			current_path: '/library',
			parent_path: '',
			items: [
				{
					name: 'pick.mp4',
					path: '/library/pick.mp4',
					is_dir: false,
					size: 0,
					mod_time: '2024-01-01T00:00:00Z',
				},
			],
		} as never);

		const { findByText, getByLabelText, getByText, getByRole } = renderPage();
		await findByText('pick.mp4');

		// Primary action is the Scrape path before toggling.
		expect(getByText(/Scrape 1 File/)).toBeTruthy();

		// Open the Options panel so the Manual Scrape checkbox is rendered.
		const optionsBtn = getByRole('button', { name: /Options/ });
		await fireEvent.click(optionsBtn);

		// Toggle the Manual Scrape checkbox on. Two option checkboxes share the
		// "Manual Scr..." prefix, so disambiguate by the unique description in the
		// checkbox's accessible name.
		const manualCheckbox = getByLabelText(/Review & override IDs/) as HTMLInputElement;
		expect(manualCheckbox.checked).toBe(false);
		await fireEvent.click(manualCheckbox);
		expect(manualCheckbox.checked).toBe(true);

		// (a) Primary action flips to the manual path.
		expect(getByText('Continue to manual review')).toBeTruthy();
		// A "Manual" active-option indicator badge appears.
		expect(getByText('Manual')).toBeTruthy();

		// (b) The persist $event wrote a snapshot with manualScrapeMode=true.
		const raw = sessionStorage.getItem(STORAGE_KEY_SCRAPE_STATE);
		expect(raw).not.toBeNull();
		const snapshot = JSON.parse(raw as string);
		expect(snapshot.manualScrapeMode).toBe(true);
		expect(snapshot.selectedFiles).toEqual(['/library/pick.mp4']);

		// (c) Clicking the primary action calls goto('/manual') with a snapshot.
		const actionBtn = getByText('Continue to manual review');
		await fireEvent.click(actionBtn);
		await waitFor(() => expect(pendingSet).toHaveBeenCalledTimes(1));
		expect(mockGoto).toHaveBeenCalledWith('/manual');
	});
});

describe('/browse — phantom selection pruning on refresh', () => {
	it('drops a selected file that has been moved out of the listed directory after Refresh', async () => {
		// Initial listing: a.mp4 + b.mp4 both present.
		apiClient.browse.mockResolvedValueOnce({
			current_path: '/library',
			parent_path: '',
			items: [
				{
					name: 'a.mp4',
					path: '/library/a.mp4',
					is_dir: false,
					size: 0,
					mod_time: '2024-01-01T00:00:00Z',
				},
				{
					name: 'b.mp4',
					path: '/library/b.mp4',
					is_dir: false,
					size: 0,
					mod_time: '2024-01-01T00:00:00Z',
				},
			],
		} as never);
		// After Refresh: a.mp4 was organized + moved out; only b.mp4 remains.
		apiClient.browse.mockResolvedValueOnce({
			current_path: '/library',
			parent_path: '',
			items: [
				{
					name: 'b.mp4',
					path: '/library/b.mp4',
					is_dir: false,
					size: 0,
					mod_time: '2024-01-01T00:00:00Z',
				},
			],
		} as never);

		const { findByText, findAllByText, getByText, getByTitle, getByRole } = renderPage();
		await findByText('a.mp4');

		// Select a.mp4 (only the file-list row renders it pre-selection).
		await fireEvent.click(getByText('a.mp4'));
		await findAllByText('1 video');

		// Refresh the directory — a.mp4 is gone from disk.
		await fireEvent.click(getByTitle('Refresh'));

		await waitFor(() => {
			const action = getByRole('button', { name: /^(Scrape|Update) 0 Files$/ });
			expect((action as HTMLButtonElement).disabled).toBe(true);
		});
	});

	it('preserves selections from other directories when refreshing an unrelated folder', async () => {
		// /library contains only a.mp4; a selection from /elsewhere is unrelated.
		apiClient.browse.mockResolvedValue({
			current_path: '/library',
			parent_path: '',
			items: [
				{
					name: 'a.mp4',
					path: '/library/a.mp4',
					is_dir: false,
					size: 0,
					mod_time: '2024-01-01T00:00:00Z',
				},
			],
		} as never);

		sessionStorage.setItem(
			STORAGE_KEY_SCRAPE_STATE,
			JSON.stringify({
				selectedFiles: ['/elsewhere/kept.mp4'],
				operationMode: 'scrape',
				operationModeOverride: 'organize',
				operationModeOverrideTouched: false,
				forceRefresh: false,
				showScraperSelector: false,
				selectedScrapers: [],
				selectedPreset: undefined,
				scalarStrategy: 'prefer-nfo',
				arrayStrategy: 'merge',
				manualScrapeMode: false,
			}),
		);

		const { findByText, getByTitle, getByText, getByRole } = renderPage();
		await findByText('a.mp4');

		// The unrelated selection is restored on hydrate and survives a refresh
		// of /library (it never lived there). Wait for the refresh browse call
		// to actually complete before asserting, so the test is not satisfied
		// trivially by the pre-refresh hydrated DOM.
		expect(getByText('kept.mp4')).toBeTruthy();
		await fireEvent.click(getByTitle('Refresh'));
		await waitFor(() => expect(apiClient.browse).toHaveBeenCalledTimes(2));
		expect(getByText('kept.mp4')).toBeTruthy();
		expect((getByRole('button', { name: /1 File/ }) as HTMLButtonElement).disabled).toBe(false);
	});

	it('persists the live-browsed directory in the SSR cookie, not the stale seed', async () => {
		apiClient.browse.mockResolvedValue({
			current_path: '/library',
			parent_path: '',
			items: [],
		} as never);
		apiClient.getCurrentWorkingDirectory.mockResolvedValue({ path: '/cwd' } as never);
		const { findByRole } = renderPage({
			data: {
				browseBootstrap: {
					version: 1,
					applyPlan: null,
					initialPath: '/seed',
					destinationPath: '',
					forceRefresh: false,
					showScraperSelector: false,
					selectedScrapers: [],
					manualScrapeMode: false,
					planExpanded: true,
				},
			},
		});
		await findByRole('radio', { name: /Organize into another location/ });
		await waitFor(() => {
			const encoded = document.cookie
				.split('; ')
				.find((v) => v.startsWith('javinizer_browse_bootstrap='))
				?.split('=')[1];
			expect(encoded ? decodeBrowseBootstrap(encoded)?.initialPath : undefined).toBe('/library');
		});
	});

	it('does not prune subfolder selections when refreshing the parent directory', async () => {
		// /library contains only a.mp4; a selection from a SUBFOLDER
		// (/library/sub/deep.mp4) is NOT a direct child of /library — its
		// parent is /library/sub — so refreshing /library must preserve it.
		// This guards against a future naive startsWith(currentDir) rewrite
		// that would over-prune nested selections from recursive scans.
		apiClient.browse.mockResolvedValue({
			current_path: '/library',
			parent_path: '',
			items: [
				{
					name: 'a.mp4',
					path: '/library/a.mp4',
					is_dir: false,
					size: 0,
					mod_time: '2024-01-01T00:00:00Z',
				},
			],
		} as never);

		sessionStorage.setItem(
			STORAGE_KEY_SCRAPE_STATE,
			JSON.stringify({
				selectedFiles: ['/library/sub/deep.mp4'],
				operationMode: 'scrape',
				operationModeOverride: 'organize',
				operationModeOverrideTouched: false,
				forceRefresh: false,
				showScraperSelector: false,
				selectedScrapers: [],
				selectedPreset: undefined,
				scalarStrategy: 'prefer-nfo',
				arrayStrategy: 'merge',
				manualScrapeMode: false,
			}),
		);

		const { findByText, getByTitle, getByText, getByRole } = renderPage();
		await findByText('a.mp4');

		// The subfolder selection is restored on hydrate and survives a refresh
		// of its parent /library (it is not a direct child, so pruning does
		// not touch it). Wait for the refresh browse call to complete first.
		expect(getByText('deep.mp4')).toBeTruthy();
		await fireEvent.click(getByTitle('Refresh'));
		await waitFor(() => expect(apiClient.browse).toHaveBeenCalledTimes(2));
		expect(getByText('deep.mp4')).toBeTruthy();
		expect((getByRole('button', { name: /1 File/ }) as HTMLButtonElement).disabled).toBe(false);
	});

	it('prunes stale SSR selections after session state hydration', async () => {
		sessionStorage.setItem(
			STORAGE_KEY_SCRAPE_STATE,
			JSON.stringify({
				selectedFiles: ['/library/stale.mp4', '/library/kept.mp4'],
				operationMode: 'scrape',
				operationModeOverride: 'organize',
				operationModeOverrideTouched: false,
				forceRefresh: false,
				showScraperSelector: false,
				selectedScrapers: [],
				selectedPreset: undefined,
				scalarStrategy: 'prefer-nfo',
				arrayStrategy: 'merge',
				manualScrapeMode: false,
			}),
		);

		const { findAllByText, queryByText, getAllByText } = renderPage({
			data: {
				initialPath: '/library',
				initialBrowse: {
					current_path: '/library',
					parent_path: '',
					items: [
						{
							name: 'kept.mp4',
							path: '/library/kept.mp4',
							is_dir: false,
							size: 0,
							mod_time: '2024-01-01T00:00:00Z',
						},
					],
				},
			},
		});

		await findAllByText('kept.mp4');
		await waitFor(() => {
			expect(queryByText('stale.mp4')).toBeNull();
			expect(getAllByText('1 video').length).toBeGreaterThan(0);
		});
		expect(apiClient.browse).not.toHaveBeenCalled();
	});
});

describe('browse location restoration', () => {
	// Both return actions remount this leaf under the retained root layout.
	// Simulate that lifecycle here without scraping real files or changing routes.
	it.each(['Review Continue', 'Manual Back'])(
		'restores the last navigated path on %s with retained layout data',
		async () => {
			const data = {
				browseBootstrap: {
					version: 1,
					applyPlan: null,
					initialPath: '/old',
					destinationPath: '',
					forceRefresh: false,
					showScraperSelector: false,
					selectedScrapers: [],
					manualScrapeMode: false,
					planExpanded: true,
				},
			};
			apiClient.browse.mockImplementation(async ({ path }) => mockBrowseResponse(path) as never);
			const first = renderPage({ data });
			await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/old'));
			await waitFor(() => expectBrowserPath(first, '/old'));
			const input = await openPathInput(first);
			await fireEvent.input(input, { target: { value: '/last-scraped' } });
			await fireEvent.keyDown(input, { key: 'Enter' });
			await waitFor(() =>
				expect(localStorage.getItem('javinizer_input_path')).toBe('/last-scraped'),
			);
			await first.unmount();
			apiClient.browse.mockClear();
			const second = renderPage({ data });
			await waitFor(() =>
				expect(apiClient.browse).toHaveBeenCalledExactlyOnceWith({
					path: '/last-scraped',
					scope: 'operation',
				}),
			);
			expect(localStorage.getItem('javinizer_input_path')).toBe('/last-scraped');
			await second.unmount();
			apiClient.browse.mockClear();
			renderPage({ data });
			await waitFor(() =>
				expect(apiClient.browse).toHaveBeenCalledExactlyOnceWith({
					path: '/last-scraped',
					scope: 'operation',
				}),
			);
		},
	);

	it('restores saved path without bootstrap as control', async () => {
		localStorage.setItem('javinizer_input_path', '/last-scraped');
		apiClient.browse.mockImplementation(async ({ path }) => mockBrowseResponse(path) as never);
		renderPage();
		await waitFor(() => expect(apiClient.browse).toHaveBeenCalled());
		expect(apiClient.browse.mock.calls[0][0].path).toBe('/last-scraped');
	});
});

describe('browse restore boundaries', () => {
	const bootstrap = {
		version: 1,
		applyPlan: null,
		initialPath: '/old',
		destinationPath: '/output',
		forceRefresh: false,
		showScraperSelector: false,
		selectedScrapers: [],
		manualScrapeMode: false,
		planExpanded: true,
	} as const;

	it('keeps an actual SSR browse snapshot authoritative without a duplicate request', async () => {
		localStorage.setItem('javinizer_input_path', '/stale-local');
		const view = renderPage({
			data: {
				initialPath: '/server',
				initialBrowse: mockBrowseResponse('/server'),
				browseBootstrap: bootstrap,
			},
		});
		await view.findByText('a.mp4');
		expectBrowserPath(view, '/server');
		expect(apiClient.browse).not.toHaveBeenCalled();
		expect(localStorage.getItem('javinizer_input_path')).toBe('/server');
		await view.unmount();
		apiClient.browse.mockImplementation(async ({ path }) => mockBrowseResponse(path) as never);
		renderPage({ data: { browseBootstrap: bootstrap } });
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledExactlyOnceWith({
				path: '/server',
				scope: 'operation',
			}),
		);
	});

	it('honors an explicit server path over local storage and keeps output separate', async () => {
		localStorage.setItem('javinizer_input_path', '/saved');
		localStorage.setItem('javinizer_output_path', '/separate-output');
		apiClient.browse.mockImplementation(async ({ path }) => mockBrowseResponse(path) as never);
		renderPage({ data: { initialPath: '/explicit', browseBootstrap: bootstrap } });
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledExactlyOnceWith({
				path: '/explicit',
				scope: 'operation',
			}),
		);
		expect(localStorage.getItem('javinizer_output_path')).toBe('/separate-output');
		await waitFor(() => {
			const value = document.cookie
				.split('; ')
				.find((v) => v.startsWith('javinizer_browse_bootstrap='))
				?.split('=')[1];
			expect(value && decodeBrowseBootstrap(value)?.destinationPath).toBe('/output');
		});
	});

	it('still browses and resets when local storage reads, writes and removals are denied', async () => {
		vi.spyOn(localStorage, 'getItem').mockImplementation(() => {
			throw new Error('storage denied');
		});
		vi.spyOn(localStorage, 'setItem').mockImplementation(() => {
			throw new Error('storage denied');
		});
		vi.spyOn(localStorage, 'removeItem').mockImplementation(() => {
			throw new Error('storage denied');
		});
		apiClient.browse.mockImplementation(async ({ path }) => mockBrowseResponse(path) as never);
		const view = renderPage({ data: { browseBootstrap: bootstrap } });
		await view.findByText('a.mp4');
		expect(view.queryByText('storage denied')).toBeNull();
		await fireEvent.click(view.getByRole('button', { name: 'Reset Paths' }));
		await waitFor(() => expectBrowserPath(view, '/library'));
	});

	it('does not persist an invalid saved location as a successful cookie or browse', async () => {
		localStorage.setItem('javinizer_input_path', '/missing');
		document.cookie = `javinizer_browse_bootstrap=${encodeBrowseBootstrap({ ...bootstrap, selectedScrapers: [] })}; Path=/`;
		const save = vi.spyOn(localStorage, 'setItem');
		apiClient.browse.mockRejectedValue(new Error('Directory no longer exists'));
		const view = renderPage({ data: { browseBootstrap: bootstrap } });
		await view.findByText('Directory no longer exists');
		expect(apiClient.browse).toHaveBeenCalledExactlyOnceWith({
			path: '/missing',
			scope: 'operation',
		});
		expect(save).not.toHaveBeenCalledWith('javinizer_input_path', expect.anything());
		const value = document.cookie
			.split('; ')
			.find((v) => v.startsWith('javinizer_browse_bootstrap='))
			?.split('=')[1];
		expect(value && decodeBrowseBootstrap(value)?.initialPath).toBe('/old');
	});

	it('allows manual path recovery if the initial CWD lookup fails', async () => {
		apiClient.getCurrentWorkingDirectory.mockRejectedValue(new Error('CWD unavailable'));
		apiClient.browse.mockImplementation(async ({ path }) => mockBrowseResponse(path) as never);
		const view = renderPage();
		const input = await openPathInput(view);
		await fireEvent.input(input, { target: { value: '/recovered' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/recovered'));
	});

	it('resets to CWD even when it equals the original seed after internal navigation', async () => {
		apiClient.browse.mockImplementation(async ({ path }) => mockBrowseResponse(path) as never);
		const view = renderPage();
		await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/library'));
		const input = await openPathInput(view);
		await fireEvent.input(input, { target: { value: '/another' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/another'));
		await fireEvent.click(view.getByRole('button', { name: 'Reset Paths' }));
		await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/library'));
		expect(apiClient.browse.mock.calls.map(([request]) => request.path)).toEqual([
			'/library',
			'/another',
			'/library',
		]);
	});

	it('does not replay a previous scan when Reset Paths remounts the browser', async () => {
		apiClient.browse.mockImplementation(async ({ path }) => mockBrowseResponse(path) as never);
		apiClient.scan.mockResolvedValue({ files: [] } as never);
		const view = renderPage();
		await view.findByText('a.mp4');
		await fireEvent.click(view.getByRole('button', { name: 'Add all JAV files' }));
		await waitFor(() => expect(apiClient.scan).toHaveBeenCalledTimes(1));
		await waitFor(() =>
			expect(
				(view.getByRole('button', { name: 'Add all JAV files' }) as HTMLButtonElement).disabled,
			).toBe(false),
		);
		await fireEvent.click(view.getByRole('button', { name: 'Reset Paths' }));
		await waitFor(() => expect(apiClient.browse).toHaveBeenCalledTimes(2));
		await view.findByText('a.mp4');
		expect(apiClient.scan).toHaveBeenCalledTimes(1);
	});

	it('discards initial SSR data when resetting to CWD', async () => {
		apiClient.browse.mockImplementation(async ({ path }) => mockBrowseResponse(path) as never);
		const view = renderPage({
			data: { initialPath: '/server', initialBrowse: mockBrowseResponse('/server') },
		});
		await view.findByText('a.mp4');
		await fireEvent.click(view.getByRole('button', { name: 'Reset Paths' }));
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledExactlyOnceWith({
				path: '/library',
				scope: 'operation',
			}),
		);
	});
});

describe('reported Docker update return path investigation', () => {
	it.each(['completed', 'organized', 'failed'])(
		'keeps the nested source after a %s update, repeated remount and fresh bootstrap',
		async (status) => {
			const data = {
				browseBootstrap: {
					version: 1,
					applyPlan: null,
					initialPath: '/old',
					destinationPath: '/output',
					forceRefresh: false,
					showScraperSelector: false,
					selectedScrapers: [],
					manualScrapeMode: false,
					planExpanded: true,
				},
			};
			const source = '/old/nested';
			apiClient.browse.mockImplementation(
				async ({ path }) =>
					({
						...mockBrowseResponse(path),
						items:
							path === '/old'
								? [
										{
											name: 'nested',
											path: source,
											is_dir: true,
											size: 0,
											mod_time: '2026-01-01T00:00:00Z',
										},
									]
								: mockBrowseResponse(path).items,
					}) as never,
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
						files: [source + '/a.mp4'],
						apply_plan: expect.objectContaining({ video_operation: 'leave-in-place' }),
					}),
				),
			);
			await waitFor(() => expect(apiClient.getBatchJob).toHaveBeenCalledWith('job-1'));
			expectBrowserPath(first, source);
			await first.unmount();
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
				await next.unmount();
			}
			const cookie = document.cookie
				.split('; ')
				.find((v) => v.startsWith('javinizer_browse_bootstrap='))
				?.split('=')[1];
			expect(cookie && decodeBrowseBootstrap(cookie)?.initialPath).toBe(source);
			apiClient.browse.mockClear();
			const refreshed = renderPage({ data: { browseBootstrap: decodeBrowseBootstrap(cookie!) } });
			await waitFor(() =>
				expect(apiClient.browse).toHaveBeenCalledExactlyOnceWith({
					path: source,
					scope: 'operation',
				}),
			);
			expectBrowserPath(refreshed, source);
		},
	);
});

it('restores the last source when the real organize controller fires its automatic redirect', async () => {
	const data = {
		browseBootstrap: {
			version: 1,
			applyPlan: null,
			initialPath: '/old',
			destinationPath: '/output',
			forceRefresh: false,
			showScraperSelector: false,
			selectedScrapers: [],
			manualScrapeMode: false,
			planExpanded: true,
		},
	};
	apiClient.browse.mockImplementation(async ({ path }) => mockBrowseResponse(path) as never);
	const before = renderPage({ data });
	await waitFor(() => expectBrowserPath(before, '/old'));
	const input = await openPathInput(before);
	await fireEvent.input(input, { target: { value: '/last-updated' } });
	await fireEvent.keyDown(input, { key: 'Enter' });
	await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/last-updated'));
	await before.unmount();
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
		// Same navigation callback as review-state; the test's navigation stub
		// mounts the leaf with retained layout data, not a real browser router.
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
});

// Diagnostic hypothesis only: no evidence the reporting user's storage failed.
// Characterizes a reproducible fallback weakness without calling it their cause.
it('diagnostic: failed input-path writes leave stale local storage authoritative over a fresh cookie', async () => {
	const data = {
		browseBootstrap: {
			version: 1,
			applyPlan: null,
			initialPath: '/old',
			destinationPath: '/output',
			forceRefresh: false,
			showScraperSelector: false,
			selectedScrapers: [],
			manualScrapeMode: false,
			planExpanded: true,
		},
	};
	localStorage.setItem('javinizer_input_path', '/old');
	const originalSetItem = localStorage.setItem.bind(localStorage);
	vi.spyOn(localStorage, 'setItem').mockImplementation((key, value) => {
		if (key === 'javinizer_input_path')
			throw new DOMException('Synthetic write failure', 'QuotaExceededError');
		originalSetItem(key, value);
	});
	apiClient.browse.mockImplementation(async ({ path }) => mockBrowseResponse(path) as never);
	const before = renderPage({ data });
	await waitFor(() => expectBrowserPath(before, '/old'));
	const input = await openPathInput(before);
	await fireEvent.input(input, { target: { value: '/new' } });
	await fireEvent.keyDown(input, { key: 'Enter' });
	await waitFor(() => expectBrowserPath(before, '/new'));
	const cookiePath = () => {
		const raw = document.cookie
			.split('; ')
			.find((value) => value.startsWith('javinizer_browse_bootstrap='))
			?.split('=')[1];
		return raw ? decodeBrowseBootstrap(raw)?.initialPath : undefined;
	};
	await waitFor(() => expect(cookiePath()).toBe('/new'));
	expect(localStorage.getItem('javinizer_input_path')).toBe('/old');
	await before.unmount();
	apiClient.browse.mockClear();
	const after = renderPage({ data });
	// This is the currently observed defect, NOT the desired behavior.
	await waitFor(() =>
		expect(apiClient.browse).toHaveBeenCalledExactlyOnceWith({ path: '/old', scope: 'operation' }),
	);
	expectBrowserPath(after, '/old');
});

it.each(['before leaving Browse', 'after returning from Review'])(
	'does not let a held old listing overwrite source storage %s',
	async (releasePoint) => {
		let releaseOld!: (value: ReturnType<typeof mockBrowseResponse>) => void;
		const oldListing = new Promise<ReturnType<typeof mockBrowseResponse>>((resolve) => {
			releaseOld = resolve;
		});
		try {
			const data = {
				browseBootstrap: {
					version: 1,
					applyPlan: null,
					initialPath: '/old',
					destinationPath: '/output',
					forceRefresh: false,
					showScraperSelector: false,
					selectedScrapers: [],
					manualScrapeMode: false,
					planExpanded: true,
				},
			};
			apiClient.browse.mockImplementation(({ path }) =>
				path === '/old'
					? (oldListing as never)
					: (Promise.resolve(mockBrowseResponse(path)) as never),
			);
			const first = renderPage({ data });
			await waitFor(() =>
				expect(apiClient.browse).toHaveBeenCalledWith({ path: '/old', scope: 'operation' }),
			);
			const input = await openPathInput(first);
			await fireEvent.input(input, { target: { value: '/new' } });
			await fireEvent.keyDown(input, { key: 'Enter' });
			await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/new'));
			if (releasePoint === 'before leaving Browse') {
				releaseOld(mockBrowseResponse('/old'));
				await oldListing;
				await tick();
				expectBrowserPath(first, '/new');
			}
			// This explicit unmount models leaving Browse; the static test owns
			// real SvelteKit navigation proof. Retain the query client/layout seed.
			await first.unmount();
			const returned = renderPage({ data });
			await returned.findByRole('button', { name: /a.mp4/ });
			expect(
				apiClient.browse.mock.calls.filter(([request]) => request.path === '/new'),
			).toHaveLength(2);
			await waitFor(() => expectBrowserPath(returned, '/new'));
			if (releasePoint === 'after returning from Review') {
				releaseOld(mockBrowseResponse('/old'));
				await oldListing;
				await tick();
			}
			expect(localStorage.getItem('javinizer_input_path')).toBe('/new');
			expectBrowserPath(returned, '/new');
			const raw = document.cookie
				.split('; ')
				.find((value) => value.startsWith('javinizer_browse_bootstrap='))
				?.split('=')[1];
			expect(raw && decodeBrowseBootstrap(raw)?.initialPath).toBe('/new');
		} finally {
			releaseOld(mockBrowseResponse('/old'));
			await oldListing;
			await tick();
		}
	},
);

it('does not let an older shared CWD query replace the latest source on return', async () => {
	let releaseCwd!: (value: { path: string }) => void;
	const oldCwd = new Promise<{ path: string }>((resolve) => {
		releaseCwd = resolve;
	});
	// The root QueryClient can retain a dashboard/CWD request while leaves change.
	const request = client.fetchQuery({ queryKey: ['cwd'], queryFn: () => oldCwd });
	try {
		localStorage.setItem('javinizer_input_path', '/new');
		apiClient.browse.mockImplementation(async ({ path }) => mockBrowseResponse(path) as never);
		const first = renderPage();
		await waitFor(() => expectBrowserPath(first, '/new'));
		await first.unmount();
		const returned = renderPage();
		await returned.findByRole('button', { name: /a.mp4/ });
		await waitFor(() => expectBrowserPath(returned, '/new'));
		releaseCwd({ path: '/old' });
		await request;
		// Queue a barrier behind TanStack's scheduled observer notifications.
		await new Promise<void>((resolve) => notifyManager.schedule(resolve));
		await tick();
		expect(client.getQueryData(['cwd'])).toEqual({ path: '/old' });
		expect(localStorage.getItem('javinizer_input_path')).toBe('/new');
		expectBrowserPath(returned, '/new');
		expect(apiClient.browse.mock.calls.map(([request]) => request.path)).toEqual(['/new', '/new']);
	} finally {
		releaseCwd({ path: '/old' });
		await request.catch(() => {});
	}
});

it('does not let an unsuperseded refresh from an unmounted browser overwrite the returned source', async () => {
	let releaseRefresh!: (value: ReturnType<typeof mockBrowseResponse>) => void;
	const heldRefresh = new Promise<ReturnType<typeof mockBrowseResponse>>((resolve) => {
		releaseRefresh = resolve;
	});
	let oldRequests = 0;
	localStorage.setItem('javinizer_input_path', '/old');
	localStorage.setItem('javinizer_output_path', '/output');
	apiClient.browse.mockImplementation(({ path }) => {
		if (path === '/old' && ++oldRequests === 2) return heldRefresh as never;
		return Promise.resolve(mockBrowseResponse(path)) as never;
	});
	try {
		const first = renderPage();
		await first.findByRole('button', { name: /a.mp4/ });
		await fireEvent.click(first.getByTitle('Refresh'));
		await waitFor(() => expect(oldRequests).toBe(2));
		// No newer request exists on this instance: only destruction fences it.
		await first.unmount();
		const returned = renderPage();
		await returned.findByRole('button', { name: /a.mp4/ });
		const input = await openPathInput(returned);
		await fireEvent.input(input, { target: { value: '/new' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/new'));
		releaseRefresh(mockBrowseResponse('/old'));
		await heldRefresh;
		await tick();
		expect(localStorage.getItem('javinizer_input_path')).toBe('/new');
		expect((input as HTMLInputElement).value).toBe('/new');
	} finally {
		releaseRefresh(mockBrowseResponse('/old'));
		await heldRefresh;
		await tick();
	}
});

describe('Jobs completion source handoff', () => {
	it('uses the one-shot authoritative job source instead of stale global Browse and consumes it', async () => {
		localStorage.setItem('javinizer_input_path', '/old');
		navigationPage.state = { browseReturnPath: '/job-source' };
		apiClient.browse.mockImplementation(async ({ path }) => mockBrowseResponse(path) as never);
		const first = renderPage();
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledWith(
				expect.objectContaining({ path: '/job-source' }),
			),
		);
		await waitFor(() => expect(localStorage.getItem('javinizer_input_path')).toBe('/job-source'));
		expect(navigationPage.state.browseReturnPath).toBeUndefined();
		first.unmount();
		localStorage.setItem('javinizer_input_path', '/later');
		apiClient.browse.mockClear();
		renderPage();
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledWith(expect.objectContaining({ path: '/later' })),
		);
	});
	it('honors the one-shot source even when persistent input writes fail', async () => {
		localStorage.setItem('javinizer_input_path', '/old');
		navigationPage.state = { browseReturnPath: '/job-source' };
		const save = localStorage.setItem.bind(localStorage);
		vi.spyOn(localStorage, 'setItem').mockImplementation((key, value) => {
			if (key === 'javinizer_input_path') throw new DOMException('blocked', 'QuotaExceededError');
			save(key, value);
		});
		apiClient.browse.mockImplementation(async ({ path }) => mockBrowseResponse(path) as never);
		const view = renderPage();
		await waitFor(() => expectBrowserPath(view, '/job-source'));
		await view.findByText('a.mp4', { exact: true });
		expect(localStorage.getItem('javinizer_input_path')).toBe('/old');
		expect(navigationPage.state.browseReturnPath).toBeUndefined();
	});

	it('does not persist a source that disappears after preflight; next visit uses saved fallback', async () => {
		localStorage.setItem('javinizer_input_path', '/old');
		navigationPage.state = { browseReturnPath: '/vanished' };
		apiClient.browse.mockRejectedValueOnce(new Error('synthetic missing source'));
		const view = renderPage();
		await view.findByText('synthetic missing source');
		expect(localStorage.getItem('javinizer_input_path')).toBe('/old');
		expect(navigationPage.state.browseReturnPath).toBeUndefined();
		view.unmount();
		apiClient.browse.mockClear();
		apiClient.browse.mockImplementation(async ({ path }) => mockBrowseResponse(path) as never);
		renderPage();
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledWith({ path: '/old', scope: 'operation' }),
		);
	});
});

it.each([false, true])(
	'offline evidence never restores from persisted browse state and request requires explicit choice (%s)',
	async (enabled) => {
		localStorage.setItem('javinizer_input_path', '/library');
		localStorage.setItem('javinizer_output_path', '/out');
		sessionStorage.setItem(
			STORAGE_KEY_SCRAPE_STATE,
			JSON.stringify({
				selectedFiles: ['/library/a.mp4'],
				operationMode: 'scrape',
				selectedScrapers: ['javbus'],
				showScraperSelector: true,
				showOfflineEvidence: true,
			}),
		);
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
		expect(JSON.parse(sessionStorage.getItem(STORAGE_KEY_SCRAPE_STATE) ?? '{}')).not.toHaveProperty(
			'showOfflineEvidence',
		);
	},
);

describe('/browse folder selection and Selection panel', () => {
	const folderListing = {
		current_path: '/library',
		parent_path: '',
		items: [
			{
				name: 'Season',
				path: '/library/Season',
				is_dir: true,
				size: 0,
				mod_time: '2024-01-01T00:00:00Z',
			},
			{
				name: 'a.mp4',
				path: '/library/a.mp4',
				is_dir: false,
				size: 0,
				mod_time: '2024-01-01T00:00:00Z',
				movie_id: 'AAA-001',
			},
		],
	};
	const seasonScan = {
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
	};
	const panel = () => within(document.querySelector<HTMLElement>('#browse-selection')!);

	it('adds every JAV file in a ticked folder, groups them in the panel, and removes them on untick', async () => {
		apiClient.browse.mockResolvedValue(folderListing as never);
		apiClient.scan.mockResolvedValue(seasonScan as never);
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
	});

	it('shows movie IDs for videos ticked straight from the listing', async () => {
		apiClient.browse.mockResolvedValue(folderListing as never);
		const view = renderPage();
		await fireEvent.click(await view.findByRole('checkbox', { name: 'Select a.mp4' }));
		expect(panel().getByText('AAA-001')).toBeTruthy();
		await fireEvent.click(panel().getByText('Clear All'));
		expect(panel().getByText('No videos selected yet')).toBeTruthy();
	});
});

describe('/browse apply plan loading', () => {
	it('does not flash the "select an operation" error while the plan is still loading', async () => {
		let resolveConfig!: (value: unknown) => void;
		apiClient.getConfig.mockReturnValue(
			new Promise((resolve) => (resolveConfig = resolve)) as never,
		);
		const view = renderPage();
		await view.findByText('a.mp4');
		expect(view.queryByText('Select a video file operation.')).toBeNull();
		expect(view.queryByRole('alert')).toBeNull();

		resolveConfig(mockConfig());
		await waitFor(() =>
			expect(view.getAllByText(/Organize videos into another location/).length).toBeGreaterThan(0),
		);
		expect(view.queryByText('Select a video file operation.')).toBeNull();
	});

	it('still reports a missing operation once a restored plan has none', async () => {
		sessionStorage.setItem(
			STORAGE_KEY_SCRAPE_STATE,
			JSON.stringify({ version: 2, applyPlan: null, selectedFiles: [] }),
		);
		const view = renderPage();
		expect(await view.findByText('Select a video file operation.')).toBeTruthy();
	});
});
