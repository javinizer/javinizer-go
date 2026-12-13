import { describe, it, expect, vi, beforeEach, afterEach, afterAll, beforeAll } from 'vitest';
import { cleanup, render, fireEvent, waitFor } from '@testing-library/svelte';
import { QueryClient } from '@tanstack/svelte-query';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import BrowsePage from './+page.svelte';
import { goto as mockGoto, replaceState as mockReplaceState } from '$app/navigation';
import {
	BrowseBootstrapCookie,
	decodeBrowseBootstrap,
	type BrowseBootstrap,
} from '$lib/browse-bootstrap';
import type { ProfileResponse } from '$lib/api/types';

function expectBrowserPath(view: { container: HTMLElement }, path: string) {
	expect(
		view.container.querySelector('[data-current-path]')?.getAttribute('data-current-path'),
	).toBe(path);
}

const navigationPage = vi.hoisted(() => ({
	state: {} as App.PageState,
	url: new URL('http://localhost/browse'),
}));
vi.mock('$app/stores', async () => {
	const { readable } = await import('svelte/store');
	return { page: readable(navigationPage) };
});

const STORAGE_KEY_SCRAPE_STATE = 'javinizer_browse_scrape_state';
const STORAGE_KEY_PROFILE = 'javinizer_selected_profile';
const STORAGE_KEY_INPUT = 'javinizer_input_path';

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

vi.mock('$lib/stores/pending-scrape.svelte', () => ({
	setPendingScrape: vi.fn(),
	clearPendingScrape: vi.fn(),
	buildPendingScrapeSnapshot: vi.fn((input: Record<string, unknown>) => ({
		...input,
		update: false,
	})),
}));

vi.mock('$lib/stores/toast', () => ({
	toastStore: {
		success: vi.fn(),
		error: vi.fn(),
		info: vi.fn(),
		warning: vi.fn(),
		dismiss: vi.fn(),
		clear: vi.fn(),
	},
}));

const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
const mod = await import('$lib/api/client');
const apiClient = vi.mocked(mod.apiClient);
const pending = await import('$lib/stores/pending-scrape.svelte');
const pendingSet = vi.mocked(pending.setPendingScrape);
const toastMod = await import('$lib/stores/toast');
const toastStore = vi.mocked(toastMod.toastStore);

function makeProfile(overrides: Partial<ProfileResponse> = {}): ProfileResponse {
	return {
		id: 'prof-anime',
		slug: 'anime',
		name: 'Anime 4K',
		description: '',
		source_dir: '/incoming/anime',
		destination_dir: '/library/anime',
		default_apply_plan: null,
		selected_scrapers: [],
		overrides: {},
		overridden_sections: [],
		version: 1,
		created_at: '2026-01-01T00:00:00Z',
		updated_at: '2026-01-01T00:00:00Z',
		...overrides,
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
				mod_time: '2026-01-01T00:00:00Z',
			},
			{ name: 'sub', path: `${path}/sub`, is_dir: true, size: 0, mod_time: '2026-01-01T00:00:00Z' },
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
});

beforeEach(() => {
	vi.clearAllMocks();
	navigationPage.state = {};
	vi.mocked(mockReplaceState).mockImplementation((_url, state) => {
		navigationPage.state = state;
	});
	client.clear();
	document.cookie = `${BrowseBootstrapCookie}=; Max-Age=0; Path=/`;
	sessionStorage.clear();
	localStorage.clear();
	apiClient.getConfig.mockResolvedValue({
		output: {
			folder_format: '',
			file_format: '',
			subfolder_format: [],
			operation_mode: 'organize',
		},
		api: { security: { allowed_directories: [] } },
	} as never);
	apiClient.getScrapers.mockResolvedValue([
		{ name: 'javbus', display_title: 'JavBus', enabled: true, options: {} },
		{ name: 'r18dev', display_title: 'R18.dev', enabled: false, options: {} },
	] as never);
	apiClient.listProfiles.mockResolvedValue({ profiles: [], total: 0 } as never);
	apiClient.getCurrentWorkingDirectory.mockResolvedValue({ path: '/library' } as never);
	apiClient.browse.mockImplementation(async ({ path }) => mockBrowseResponse(path) as never);
	apiClient.scan.mockResolvedValue({ files: [], count: 0 } as never);
	apiClient.batchScrape.mockResolvedValue({ job_id: 'job-1' } as never);
	apiClient.getBatchJob.mockResolvedValue({ status: 'running', results: {} } as never);
});

describe('/browse profile switcher & forwarding', () => {
	it('loads profiles, renders default manage link, and shows section & display_title chips when switched', async () => {
		const anime = makeProfile({
			overridden_sections: ['metadata', 'output', 'scrapers'],
			overrides: {
				metadata: { nfo: { display_title: '[{id}] {title} (Anime)' } },
			},
		});
		apiClient.listProfiles.mockResolvedValue({ profiles: [anime], total: 1 } as never);

		const view = renderPage();
		const select = (await view.findByLabelText('Profile')) as HTMLSelectElement;
		expect(select.value).toBe('');
		const manageLink = view.getByRole('link', { name: 'Manage profiles' });
		expect(manageLink.getAttribute('href')).toBe('/settings');

		await view.findByRole('option', { name: 'Anime 4K' });
		await fireEvent.change(select, { target: { value: 'prof-anime' } });

		await waitFor(() => expect(select.value).toBe('prof-anime'));
		expect(localStorage.getItem(STORAGE_KEY_PROFILE)).toBe('prof-anime');

		const editLink = view.getByRole('link', { name: 'Edit profile' });
		expect(editLink.getAttribute('href')).toBe('/settings?profile=prof-anime');
		expect(view.getByText('Metadata')).toBeTruthy();
		expect(view.getByText('Output')).toBeTruthy();
		expect(view.getByText('Scrapers')).toBeTruthy();
		expect(view.getByText('Display title: [{id}] {title} (Anime)')).toBeTruthy();
	});

	it('applies source_dir, destination_dir, default_apply_plan, and selected_scrapers on switch and resets on Default', async () => {
		const anime = makeProfile({
			source_dir: '/incoming/anime',
			destination_dir: '/library/anime',
			default_apply_plan: {
				version: 1,
				video_operation: 'organize',
				destination: '',
				nfo_output: 'skip',
				media_policy: 'missing',
			},
			selected_scrapers: ['r18dev'],
		});
		apiClient.listProfiles.mockResolvedValue({ profiles: [anime], total: 1 } as never);
		apiClient.getScrapers.mockImplementation(async (profileId?: string | null) => {
			if (profileId === 'prof-anime') {
				return [
					{ name: 'javbus', display_title: 'JavBus', enabled: false, options: {} },
					{ name: 'r18dev', display_title: 'R18.dev', enabled: true, options: {} },
				] as never;
			}
			return [
				{ name: 'javbus', display_title: 'JavBus', enabled: true, options: {} },
				{ name: 'r18dev', display_title: 'R18.dev', enabled: false, options: {} },
			] as never;
		});

		const view = renderPage();
		await view.findByRole('option', { name: 'Anime 4K' });
		await view.findByText('a.mp4');

		const select = view.getByLabelText('Profile') as HTMLSelectElement;
		await fireEvent.change(select, { target: { value: 'prof-anime' } });

		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledWith({
				path: '/incoming/anime',
				scope: 'operation',
			}),
		);
		await waitFor(() => expectBrowserPath(view, '/incoming/anime'));
		expect((view.getByLabelText('Output Destination') as HTMLInputElement).value).toBe(
			'/library/anime',
		);
		expect((view.getByRole('radio', { name: 'Skip NFO' }) as HTMLInputElement).checked).toBe(true);
		expect(apiClient.getScrapers).toHaveBeenCalledWith('prof-anime');

		await fireEvent.click(await view.findByRole('button', { name: /a\.mp4/ }));
		await fireEvent.click(view.getByRole('button', { name: /Scrape 1 File/ }));

		await waitFor(() => expect(apiClient.batchScrape).toHaveBeenCalledTimes(1));
		expect(apiClient.batchScrape.mock.calls[0][0]).toMatchObject({
			profile_id: 'prof-anime',
			selected_scrapers: ['r18dev'],
			apply_plan: expect.objectContaining({
				video_operation: 'organize',
				destination: '/library/anime',
				nfo_output: 'skip',
			}),
		});

		apiClient.getScrapers.mockClear();
		await fireEvent.change(select, { target: { value: '' } });

		await waitFor(() => expect(apiClient.getScrapers).toHaveBeenCalledWith());
		expect(localStorage.getItem(STORAGE_KEY_PROFILE)).toBeNull();
		await waitFor(() => {
			const stored = JSON.parse(sessionStorage.getItem(STORAGE_KEY_SCRAPE_STATE) ?? '{}');
			expect(stored).not.toHaveProperty('selectedProfileId');
		});

		await fireEvent.click(view.getByRole('button', { name: /Scrape 1 File/ }));
		await waitFor(() => expect(apiClient.batchScrape).toHaveBeenCalledTimes(2));
		expect(apiClient.batchScrape.mock.calls[1][0]).not.toHaveProperty('profile_id');
		expect(apiClient.batchScrape.mock.calls[1][0].selected_scrapers).toBeUndefined();
	});

	it.each([
		{ switchTo: 'a profile with another source', from: '', to: 'prof-anime' },
		{ switchTo: 'a profile without a source', from: '', to: 'prof-plain' },
		{ switchTo: 'Default', from: 'prof-plain', to: '' },
	])(
		'drops a folder search still running when the profile switches to $switchTo',
		async ({ from, to }) => {
			const plain = makeProfile({ id: 'prof-plain', slug: 'plain', name: 'Plain', source_dir: '' });
			apiClient.listProfiles.mockResolvedValue({
				profiles: [makeProfile(), plain],
				total: 2,
			} as never);
			if (from) localStorage.setItem(STORAGE_KEY_PROFILE, from);
			let finishScan!: (value: unknown) => void;
			apiClient.scan.mockReturnValue(new Promise((resolve) => (finishScan = resolve)) as never);

			const view = renderPage();
			await view.findByRole('option', { name: 'Anime 4K' });
			await fireEvent.click(
				await view.findByRole('checkbox', { name: 'Select all JAV files in sub' }),
			);
			expect(apiClient.scan).toHaveBeenCalledWith(
				expect.objectContaining({ path: '/library/sub' }),
			);

			await fireEvent.change(view.getByLabelText('Profile'), { target: { value: to } });
			await waitFor(() =>
				expect((view.getByLabelText('Profile') as HTMLSelectElement).value).toBe(to),
			);

			finishScan({
				files: [
					{
						name: 'late.mp4',
						path: '/library/sub/late.mp4',
						is_dir: false,
						size: 1,
						mod_time: '',
						matched: true,
					},
				],
				count: 1,
			});
			await new Promise((resolve) => setTimeout(resolve, 0));
			expect(view.queryByText('late.mp4')).toBeNull();
			expect(view.getByText('No videos selected yet')).toBeTruthy();
		},
	);

	it('does not pre-write javinizer_input_path if source_dir browse fails on profile switch', async () => {
		const broken = makeProfile({
			id: 'prof-broken',
			name: 'Broken Dir',
			source_dir: '/missing/dir',
		});
		apiClient.listProfiles.mockResolvedValue({ profiles: [broken], total: 1 } as never);
		apiClient.browse.mockImplementation(async ({ path }) => {
			if (path === '/missing/dir') throw new Error('Directory missing');
			return mockBrowseResponse(path) as never;
		});

		const view = renderPage();
		await view.findByText('a.mp4');
		expect(localStorage.getItem(STORAGE_KEY_INPUT)).toBe('/library');

		const select = await view.findByLabelText('Profile');
		await view.findByRole('option', { name: 'Broken Dir' });
		await fireEvent.change(select, { target: { value: 'prof-broken' } });

		await view.findByText('Directory missing');
		expect(localStorage.getItem(STORAGE_KEY_INPUT)).toBe('/library');
	});

	it('forwards profile_id in scan requests and manual pending-scrape only when custom profile selected', async () => {
		const anime = makeProfile({
			source_dir: '',
			destination_dir: '',
			selected_scrapers: ['javbus'],
		});
		apiClient.listProfiles.mockResolvedValue({ profiles: [anime], total: 1 } as never);
		apiClient.scan.mockResolvedValue({
			files: [
				{
					name: 'a.mp4',
					path: '/library/a.mp4',
					is_dir: false,
					size: 1,
					mod_time: '2026-01-01T00:00:00Z',
					matched: true,
					movie_id: 'ABC-001',
				},
			],
			count: 1,
		} as never);

		const view = renderPage();
		await view.findByText('a.mp4');

		await fireEvent.click(view.getByRole('button', { name: 'Add all JAV files' }));
		await waitFor(() => expect(apiClient.scan).toHaveBeenCalledTimes(1));
		expect(apiClient.scan.mock.calls[0][0]).not.toHaveProperty('profile_id');

		const select = view.getByLabelText('Profile');
		await view.findByRole('option', { name: 'Anime 4K' });
		await fireEvent.change(select, { target: { value: 'prof-anime' } });

		await fireEvent.click(view.getByRole('button', { name: 'Add all JAV files' }));
		await waitFor(() => expect(apiClient.scan).toHaveBeenCalledTimes(2));
		expect(apiClient.scan.mock.calls[1][0]).toMatchObject({
			path: '/library',
			profile_id: 'prof-anime',
		});

		await fireEvent.click(view.getByRole('button', { name: /Options/ }));
		await fireEvent.click(view.getByLabelText(/Manual Scraper Selection/));
		const manualCheckbox = view.getByLabelText(/Review & override IDs/) as HTMLInputElement;
		await fireEvent.click(manualCheckbox);
		await fireEvent.click(view.getByText('Continue to manual review'));

		await waitFor(() => expect(pendingSet).toHaveBeenCalledTimes(1));
		expect(pendingSet.mock.calls[0][0]).toMatchObject({
			profileId: 'prof-anime',
			showScraperSelector: false,
			selectedScrapers: [],
		});
		expect(mockGoto).toHaveBeenCalledWith('/manual');
	});

	it('prioritizes sessionStorage -> browseBootstrap -> localStorage for initial selectedProfileId', async () => {
		const p1 = makeProfile({ id: 'prof-ss', slug: 'ss', name: 'Session Profile', source_dir: '' });
		const p2 = makeProfile({
			id: 'prof-bb',
			slug: 'bb',
			name: 'Bootstrap Profile',
			source_dir: '',
		});
		const p3 = makeProfile({ id: 'prof-ls', slug: 'ls', name: 'Local Profile', source_dir: '' });
		apiClient.listProfiles.mockResolvedValue({ profiles: [p1, p2, p3], total: 3 } as never);

		localStorage.setItem(STORAGE_KEY_PROFILE, 'prof-ls');
		sessionStorage.setItem(
			STORAGE_KEY_SCRAPE_STATE,
			JSON.stringify({
				version: 2,
				applyPlan: null,
				selectedFiles: [],
				forceRefresh: false,
				showScraperSelector: false,
				selectedScrapers: [],
				manualScrapeMode: false,
				selectedProfileId: 'prof-ss',
			}),
		);
		const bb: BrowseBootstrap = {
			version: 1,
			applyPlan: null,
			initialPath: '/library',
			destinationPath: '',
			forceRefresh: false,
			showScraperSelector: false,
			selectedScrapers: [],
			manualScrapeMode: false,
			planExpanded: true,
			selectedProfileId: 'prof-bb',
		};

		const v1 = renderPage({ data: { browseBootstrap: bb } });
		await waitFor(() =>
			expect((v1.getByLabelText('Profile') as HTMLSelectElement).value).toBe('prof-ss'),
		);
		await v1.unmount();

		sessionStorage.clear();
		client.clear();
		const v2 = renderPage({ data: { browseBootstrap: bb } });
		await waitFor(() =>
			expect((v2.getByLabelText('Profile') as HTMLSelectElement).value).toBe('prof-bb'),
		);
		await v2.unmount();

		sessionStorage.clear();
		document.cookie = `${BrowseBootstrapCookie}=; Max-Age=0; Path=/`;
		client.clear();
		const v3 = renderPage();
		await waitFor(() =>
			expect((v3.getByLabelText('Profile') as HTMLSelectElement).value).toBe('prof-ls'),
		);
		await waitFor(() => {
			const encoded = document.cookie
				.split('; ')
				.find((v) => v.startsWith(`${BrowseBootstrapCookie}=`))
				?.split('=')[1];
			expect(encoded ? decodeBrowseBootstrap(encoded)?.selectedProfileId : undefined).toBe(
				'prof-ls',
			);
		});
	});

	it('falls back to Default with warning toast when persisted profile is missing after profiles load', async () => {
		localStorage.setItem(STORAGE_KEY_PROFILE, 'deleted-profile');
		apiClient.listProfiles.mockResolvedValue({
			profiles: [makeProfile({ id: 'other', slug: 'other', name: 'Other' })],
			total: 1,
		} as never);

		const view = renderPage();
		await waitFor(() =>
			expect(toastStore.warning).toHaveBeenCalledWith(
				'Selected profile is no longer available; using default config.',
				5000,
			),
		);
		expect((view.getByLabelText('Profile') as HTMLSelectElement).value).toBe('');
		expect(localStorage.getItem(STORAGE_KEY_PROFILE)).toBeNull();
	});

	it('does not reset persisted profile when profiles query errors', async () => {
		localStorage.setItem(STORAGE_KEY_PROFILE, 'prof-offline');
		apiClient.listProfiles.mockRejectedValue(new Error('Network error'));

		renderPage();
		await waitFor(() => expect(apiClient.listProfiles).toHaveBeenCalledTimes(1));
		await new Promise((resolve) => setTimeout(resolve, 20));
		expect(toastStore.warning).not.toHaveBeenCalled();
		expect(localStorage.getItem(STORAGE_KEY_PROFILE)).toBe('prof-offline');
	});

	it('sends an empty override when the user chooses None', async () => {
		const view = renderPage();
		await fireEvent.click(await view.findByRole('button', { name: /a\.mp4/ }));
		await fireEvent.click(view.getByRole('button', { name: /Options/ }));
		await fireEvent.click(view.getByLabelText(/Manual Scraper Selection/));
		await fireEvent.click(view.getByRole('button', { name: 'None' }));
		await fireEvent.click(view.getByRole('button', { name: /Scrape 1 File/ }));
		await waitFor(() => expect(apiClient.batchScrape).toHaveBeenCalledTimes(1));
		expect(apiClient.batchScrape.mock.calls[0][0].selected_scrapers).toEqual([]);
	});

	it('inherits scrapers when the profile is restored without a manual selection', async () => {
		const anime = makeProfile({
			id: 'prof-anime',
			source_dir: '',
			selected_scrapers: ['r18dev', 'dmm'],
		});
		localStorage.setItem(STORAGE_KEY_PROFILE, 'prof-anime');
		apiClient.listProfiles.mockResolvedValue({ profiles: [anime], total: 1 } as never);

		const view = renderPage();
		await view.findByRole('option', { name: 'Anime 4K' });
		await fireEvent.click(await view.findByRole('button', { name: /a\.mp4/ }));
		await fireEvent.click(view.getByRole('button', { name: /Scrape 1 File/ }));

		await waitFor(() => expect(apiClient.batchScrape).toHaveBeenCalledTimes(1));
		expect(apiClient.batchScrape.mock.calls[0][0]).toMatchObject({
			profile_id: 'prof-anime',
		});
		expect(apiClient.batchScrape.mock.calls[0][0]).not.toHaveProperty('selected_scrapers');
		expect(apiClient.batchScrape.mock.calls[0][0]).not.toHaveProperty('operation_mode');
	});
});

describe('/browse plan follows the profile and survives sessions', () => {
	function radio(view: ReturnType<typeof renderPage>, name: string) {
		return view.getByRole('radio', { name }) as HTMLInputElement;
	}

	function endSession() {
		cleanup();
		client.clear();
		sessionStorage.clear();
		document.cookie = `${BrowseBootstrapCookie}=; Max-Age=0; Path=/`;
	}

	async function configureNFO(enabled: boolean) {
		const config = await apiClient.getConfig();
		apiClient.getConfig.mockResolvedValue({ ...config, metadata: { nfo: { enabled } } } as never);
	}

	it.each(['session', 'local'])(
		'refreshes untouched NFO after settings change with a %s plan',
		async (source) => {
			await configureNFO(true);
			let view = renderPage();
			await waitFor(() => expect(radio(view, 'Write NFO').checked).toBe(true));
			await fireEvent.click(radio(view, 'Rename video file only'));
			await fireEvent.click(radio(view, 'Skip media'));
			if (source === 'local') endSession();
			else {
				cleanup();
				client.clear();
			}
			await configureNFO(false);
			view = renderPage();
			await waitFor(() => expect(radio(view, 'Skip NFO').checked).toBe(true));
			expect(radio(view, 'Rename video file only').checked).toBe(true);
			expect(radio(view, 'Skip media').checked).toBe(true);
		},
	);

	it('keeps the NFO setting and then an explicit override across operation changes and sessions', async () => {
		await configureNFO(false);
		let view = renderPage();
		await waitFor(() => expect(radio(view, 'Skip NFO').checked).toBe(true));
		await fireEvent.click(radio(view, 'Rename in place'));
		expect(radio(view, 'Skip NFO').checked).toBe(true);
		await fireEvent.click(radio(view, 'Write NFO'));
		await fireEvent.click(radio(view, 'Metadata and artwork only'));
		expect(radio(view, 'Write NFO').checked).toBe(true);
		endSession();
		view = renderPage();
		await waitFor(() => expect(radio(view, 'Metadata and artwork only').checked).toBe(true));
		expect(radio(view, 'Write NFO').checked).toBe(true);
	});

	it('requires an output instead of enabling media when refreshing an old plan', async () => {
		await configureNFO(false);
		localStorage.setItem(
			'javinizer_browse_plans',
			JSON.stringify({
				'': {
					version: 1,
					video_operation: 'metadata-artwork',
					nfo_output: 'write',
					media_policy: 'skip',
				},
			}),
		);
		const view = renderPage();
		await waitFor(() => expect(radio(view, 'Skip NFO').checked).toBe(true));
		expect(radio(view, 'Metadata and artwork only').checked).toBe(true);
		expect(radio(view, 'Skip media').checked).toBe(true);
		expect(view.getByText('Choose at least one metadata or media output.')).toBeTruthy();
	});

	it('preserves Skip media when the user also selects Skip NFO', async () => {
		let view = renderPage();
		await waitFor(() => expect(radio(view, 'Write NFO').checked).toBe(true));
		await fireEvent.click(radio(view, 'Metadata and artwork only'));
		await fireEvent.click(radio(view, 'Skip media'));
		await fireEvent.click(radio(view, 'Skip NFO'));
		expect(radio(view, 'Skip media').checked).toBe(true);
		expect(view.getByText('Choose at least one metadata or media output.')).toBeTruthy();
		endSession();
		view = renderPage();
		await waitFor(() => expect(radio(view, 'Skip NFO').checked).toBe(true));
		expect(radio(view, 'Skip media').checked).toBe(true);
		expect(view.getByText('Choose at least one metadata or media output.')).toBeTruthy();
	});

	it('uses current NFO settings for a bootstrapped plan without provenance', async () => {
		await configureNFO(false);
		const view = renderPage({
			data: {
				browseBootstrap: {
					selectedScrapers: [],
					applyPlan: {
						version: 1,
						video_operation: 'rename-file',
						nfo_output: 'write',
						media_policy: 'missing',
					},
				},
			},
		});
		await waitFor(() => expect(radio(view, 'Skip NFO').checked).toBe(true));
		expect(radio(view, 'Rename video file only').checked).toBe(true);
	});

	it('uses current NFO settings when migrating a legacy update', async () => {
		await configureNFO(false);
		sessionStorage.setItem(STORAGE_KEY_SCRAPE_STATE, JSON.stringify({ operationMode: 'update' }));
		const view = renderPage();
		await waitFor(() => expect(radio(view, 'Skip NFO').checked).toBe(true));
		expect(radio(view, 'Leave video files in place').checked).toBe(true);
	});

	it('starts from the restored profile operation mode, NFO and media settings', async () => {
		const anime = makeProfile({
			source_dir: '',
			destination_dir: '',
			overrides: {
				output: {
					operation_mode: 'in-place',
					download_cover: false,
					download_poster: false,
					download_extrafanart: false,
					download_trailer: false,
					download_actress: false,
				},
				metadata: { nfo: { enabled: false } },
			} as never,
		});
		localStorage.setItem(STORAGE_KEY_PROFILE, 'prof-anime');
		apiClient.listProfiles.mockResolvedValue({ profiles: [anime], total: 1 } as never);

		const view = renderPage();
		await waitFor(() => expect(radio(view, 'Rename in place').checked).toBe(true));
		expect(radio(view, 'Skip NFO').checked).toBe(true);
		expect(radio(view, 'Skip media').checked).toBe(true);
	});

	it('starts a restored organize profile at its own destination', async () => {
		const anime = makeProfile({ source_dir: '', destination_dir: '/library/anime' });
		localStorage.setItem(STORAGE_KEY_PROFILE, 'prof-anime');
		localStorage.setItem('javinizer_output_path', '/library/elsewhere');
		apiClient.listProfiles.mockResolvedValue({ profiles: [anime], total: 1 } as never);

		const view = renderPage();
		await waitFor(() => expect(radio(view, 'Organize into another location').checked).toBe(true));
		expect((view.getByLabelText('Output Destination') as HTMLInputElement).value).toBe(
			'/library/anime',
		);
		await waitFor(() =>
			expect(
				JSON.parse(localStorage.getItem('javinizer_browse_plans') ?? '{}')['prof-anime']
					?.destination,
			).toBe('/library/anime'),
		);
	});

	it('remembers plan choices per profile, across a new browser session', async () => {
		const anime = makeProfile({ source_dir: '', destination_dir: '' });
		apiClient.listProfiles.mockResolvedValue({ profiles: [anime], total: 1 } as never);

		let view = renderPage();
		await view.findByRole('option', { name: 'Anime 4K' });
		await waitFor(() => expect(radio(view, 'Write NFO').checked).toBe(true));
		await fireEvent.click(radio(view, 'Skip NFO'));

		const select = view.getByLabelText('Profile') as HTMLSelectElement;
		await fireEvent.change(select, { target: { value: 'prof-anime' } });
		await waitFor(() => expect(radio(view, 'Write NFO').checked).toBe(true));
		await fireEvent.click(radio(view, 'Skip media'));

		await fireEvent.change(select, { target: { value: '' } });
		await waitFor(() => expect(radio(view, 'Skip NFO').checked).toBe(true));
		expect(radio(view, 'Download missing').checked).toBe(true);

		endSession();
		view = renderPage();
		await waitFor(() => expect(radio(view, 'Skip NFO').checked).toBe(true));

		await fireEvent.change(view.getByLabelText('Profile'), { target: { value: 'prof-anime' } });
		await waitFor(() => expect(radio(view, 'Skip media').checked).toBe(true));
		expect(radio(view, 'Write NFO').checked).toBe(true);
	});

	it('keeps the Show filter across a new browser session', async () => {
		let view = renderPage();
		await view.findByText('a.mp4');
		await fireEvent.change(view.getByLabelText('Show'), { target: { value: 'files' } });

		endSession();
		view = renderPage();
		await view.findByText('a.mp4');
		expect((view.getByLabelText('Show') as HTMLSelectElement).value).toBe('files');
		expect(view.queryByText('sub')).toBeNull();
	});
});
