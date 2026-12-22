import { describe, it, expect, vi, beforeEach, afterEach, afterAll, beforeAll } from 'vitest';
import { cleanup, render, fireEvent, waitFor } from '@testing-library/svelte';
import { readFileSync } from 'node:fs';
import { createMemoryStorage, createTestQueryClient } from '$lib/test-setup';
import {
	deferred,
	expectBrowserPath,
	makeBrowseEntry,
	makeBrowseResponse,
	makeProfile as baseProfile,
} from '$lib/test-fixtures';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import BrowsePage from './+page.svelte';
import pageSource from './+page.svelte?raw';
import planSource from './OperationPlan.svelte?raw';
import { goto as mockGoto, replaceState as mockReplaceState } from '$app/navigation';
import {
	BrowseBootstrapCookie,
	decodeBrowseBootstrap,
	type BrowseBootstrap,
} from '$lib/browse-bootstrap';
import type { ProfileResponse } from '$lib/api/types';

const appStyles = readFileSync('src/app.css', 'utf8');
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

const STORAGE_KEY_SCRAPE_STATE = 'javinizer_browse_scrape_state';
const STORAGE_KEY_PROFILE = 'javinizer_selected_profile';
const STORAGE_KEY_INPUT = 'javinizer_input_path';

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
const toastStore = vi.mocked((await import('$lib/stores/toast')).toastStore);

const makeProfile = (overrides: Partial<ProfileResponse> = {}) =>
	baseProfile({ id: 'prof-anime', ...overrides });

const mockBrowse = (path: string) =>
	makeBrowseResponse(path, [
		makeBrowseEntry(`${path}/a.mp4`, false, { size: 0 }),
		makeBrowseEntry(`${path}/sub`, true),
	]);

const renderPage = (props: Record<string, unknown> = {}) =>
	render(BrowsePage, props, { wrapper: QueryClientWrapper, wrapperProps: { client } });

const radio = (view: ReturnType<typeof renderPage>, name: string) =>
	view.getByRole('radio', { name }) as HTMLInputElement;

const endSession = () => {
	cleanup();
	client.clear();
	sessionStorage.clear();
	document.cookie = `${BrowseBootstrapCookie}=; Max-Age=0; Path=/`;
};

const configureNFO = async (enabled: boolean) => {
	const config = await apiClient.getConfig();
	apiClient.getConfig.mockResolvedValue({ ...config, metadata: { nfo: { enabled } } } as never);
};

afterEach(cleanup);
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
	apiClient.browse.mockImplementation(async ({ path }) => mockBrowse(path) as never);
	apiClient.scan.mockResolvedValue({ files: [], count: 0 } as never);
	apiClient.batchScrape.mockResolvedValue({ job_id: 'job-1' } as never);
	apiClient.getBatchJob.mockResolvedValue({ status: 'running', results: {} } as never);
});

describe('/browse profile switcher & forwarding', () => {
	it('switches profiles, displays chips/links, applies dirs/plan/scrapers, and resets on Default', async () => {
		const anime = makeProfile({
			overridden_sections: ['metadata', 'output', 'scrapers'],
			overrides: { metadata: { nfo: { display_title: '[{id}] {title} (Anime)' } } },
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
		apiClient.getScrapers.mockImplementation(
			async (profileId?: string | null) =>
				(profileId === 'prof-anime'
					? [
							{ name: 'javbus', display_title: 'JavBus', enabled: false, options: {} },
							{ name: 'r18dev', display_title: 'R18.dev', enabled: true, options: {} },
						]
					: [
							{ name: 'javbus', display_title: 'JavBus', enabled: true, options: {} },
							{ name: 'r18dev', display_title: 'R18.dev', enabled: false, options: {} },
						]) as never,
		);

		const view = renderPage();
		const select = (await view.findByLabelText('Profile')) as HTMLSelectElement;
		expect(select.value).toBe('');
		expect(view.getByRole('link', { name: 'Manage profiles' }).getAttribute('href')).toBe(
			'/settings',
		);
		await view.findByRole('option', { name: 'Anime 4K' });
		await view.findByText('a.mp4');

		await fireEvent.change(select, { target: { value: 'prof-anime' } });
		await waitFor(() => expectBrowserPath(view, '/incoming/anime'));
		expect(localStorage.getItem(STORAGE_KEY_PROFILE)).toBe('prof-anime');
		expect(view.getByRole('link', { name: 'Edit profile' }).getAttribute('href')).toBe(
			'/settings?profile=prof-anime',
		);
		for (const text of [
			'Metadata',
			'Output',
			'Scrapers',
			'Display title: [{id}] {title} (Anime)',
		]) {
			expect(view.getByText(text)).toBeTruthy();
		}
		expect((view.getByLabelText('Output Destination') as HTMLInputElement).value).toBe(
			'/library/anime',
		);
		expect(radio(view, 'Skip NFO').checked).toBe(true);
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
		await waitFor(() =>
			expect(
				JSON.parse(sessionStorage.getItem(STORAGE_KEY_SCRAPE_STATE) ?? '{}'),
			).not.toHaveProperty('selectedProfileId'),
		);

		await fireEvent.click(view.getByRole('button', { name: /Scrape 1 File/ }));
		await waitFor(() => expect(apiClient.batchScrape).toHaveBeenCalledTimes(2));
		expect(apiClient.batchScrape.mock.calls[1][0]).not.toHaveProperty('profile_id');
		expect(apiClient.batchScrape.mock.calls[1][0].selected_scrapers).toBeUndefined();
	});

	it.each([
		{ switchTo: 'a profile with another source', from: '', to: 'prof-anime' },
		{ switchTo: 'a profile without a source', from: '', to: 'prof-plain' },
		{ switchTo: 'Default', from: 'prof-plain', to: '' },
	])('drops in-flight folder scan when switching to $switchTo', async ({ from, to }) => {
		const plain = makeProfile({ id: 'prof-plain', slug: 'plain', name: 'Plain', source_dir: '' });
		apiClient.listProfiles.mockResolvedValue({
			profiles: [makeProfile(), plain],
			total: 2,
		} as never);
		if (from) localStorage.setItem(STORAGE_KEY_PROFILE, from);
		const scanReq = deferred<unknown>();
		apiClient.scan.mockReturnValue(scanReq.promise as never);

		const view = renderPage();
		await view.findByRole('option', { name: 'Anime 4K' });
		await fireEvent.click(
			await view.findByRole('checkbox', { name: 'Select all JAV files in sub' }),
		);
		await fireEvent.change(view.getByLabelText('Profile'), { target: { value: to } });
		await waitFor(() =>
			expect((view.getByLabelText('Profile') as HTMLSelectElement).value).toBe(to),
		);
		scanReq.resolve({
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
		await new Promise((r) => setTimeout(r, 0));
		expect(view.queryByText('late.mp4')).toBeNull();
		expect(view.getByText('No videos selected yet')).toBeTruthy();
	});

	it('forwards profile_id on scan/manual-review, preserves input path on browse error, and handles None/inherited scrapers', async () => {
		const broken = makeProfile({
			id: 'prof-broken',
			name: 'Broken Dir',
			source_dir: '/missing/dir',
		});
		const anime = makeProfile({
			source_dir: '',
			destination_dir: '',
			selected_scrapers: ['javbus'],
		});
		apiClient.listProfiles.mockResolvedValue({ profiles: [broken, anime], total: 2 } as never);
		apiClient.browse.mockImplementation(async ({ path }) => {
			if (path === '/missing/dir') throw new Error('Directory missing');
			return mockBrowse(path) as never;
		});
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
		expect(localStorage.getItem(STORAGE_KEY_INPUT)).toBe('/library');

		await fireEvent.click(view.getByRole('button', { name: 'Add all JAV files' }));
		await waitFor(() => expect(apiClient.scan).toHaveBeenCalledTimes(1));
		expect(apiClient.scan.mock.calls[0][0]).not.toHaveProperty('profile_id');

		await view.findByRole('option', { name: 'Anime 4K' });
		await fireEvent.change(view.getByLabelText('Profile'), { target: { value: 'prof-anime' } });
		await fireEvent.click(view.getByRole('button', { name: 'Add all JAV files' }));
		await waitFor(() => expect(apiClient.scan).toHaveBeenCalledTimes(2));
		expect(apiClient.scan.mock.calls[1][0]).toMatchObject({
			path: '/library',
			profile_id: 'prof-anime',
		});

		await fireEvent.click(view.getByRole('button', { name: /Options/ }));
		await fireEvent.click(view.getByLabelText(/Manual Scraper Selection/));
		await fireEvent.click(view.getByLabelText(/Review & override IDs/));
		await fireEvent.click(view.getByText('Continue to manual review'));
		await waitFor(() => expect(pendingSet).toHaveBeenCalledTimes(1));
		expect(pendingSet.mock.calls[0][0]).toMatchObject({
			profileId: 'prof-anime',
			showScraperSelector: false,
			selectedScrapers: [],
		});
		expect(mockGoto).toHaveBeenCalledWith('/manual');

		await fireEvent.change(view.getByLabelText('Profile'), { target: { value: 'prof-broken' } });
		await view.findByText('Directory missing');
		expect(localStorage.getItem(STORAGE_KEY_INPUT)).toBe('/library');
		view.unmount();

		endSession();
		apiClient.listProfiles.mockResolvedValue({ profiles: [], total: 0 } as never);
		const vNone = renderPage();
		await fireEvent.click(await vNone.findByRole('button', { name: /a\.mp4/ }));
		await fireEvent.click(vNone.getByRole('button', { name: /Options/ }));
		await fireEvent.click(vNone.getByLabelText(/Manual Scraper Selection/));
		await fireEvent.click(vNone.getByRole('button', { name: 'None' }));
		await fireEvent.click(vNone.getByRole('button', { name: /Scrape 1 File/ }));
		await waitFor(() => expect(apiClient.batchScrape).toHaveBeenCalledTimes(1));
		expect(apiClient.batchScrape.mock.calls[0][0].selected_scrapers).toEqual([]);
		vNone.unmount();

		endSession();
		localStorage.setItem(STORAGE_KEY_PROFILE, 'prof-anime');
		apiClient.listProfiles.mockResolvedValue({ profiles: [anime], total: 1 } as never);
		const vInherit = renderPage();
		await vInherit.findByRole('option', { name: 'Anime 4K' });
		await fireEvent.click(await vInherit.findByRole('button', { name: /a\.mp4/ }));
		await fireEvent.click(vInherit.getByRole('button', { name: /Scrape 1 File/ }));
		await waitFor(() => expect(apiClient.batchScrape).toHaveBeenCalledTimes(2));
		expect(apiClient.batchScrape.mock.calls[1][0]).toMatchObject({ profile_id: 'prof-anime' });
		expect(apiClient.batchScrape.mock.calls[1][0]).not.toHaveProperty('selected_scrapers');
		expect(apiClient.batchScrape.mock.calls[1][0]).not.toHaveProperty('operation_mode');
	});

	it('prioritizes session -> bootstrap -> localStorage, warns on deleted profile, and ignores query errors', async () => {
		const profiles = [
			makeProfile({ id: 'prof-ss', slug: 'ss', name: 'Session Profile', source_dir: '' }),
			makeProfile({ id: 'prof-bb', slug: 'bb', name: 'Bootstrap Profile', source_dir: '' }),
			makeProfile({ id: 'prof-ls', slug: 'ls', name: 'Local Profile', source_dir: '' }),
		];
		apiClient.listProfiles.mockResolvedValue({ profiles, total: 3 } as never);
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
		v1.unmount();

		sessionStorage.clear();
		client.clear();
		const v2 = renderPage({ data: { browseBootstrap: bb } });
		await waitFor(() =>
			expect((v2.getByLabelText('Profile') as HTMLSelectElement).value).toBe('prof-bb'),
		);
		v2.unmount();

		endSession();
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
		v3.unmount();

		endSession();
		localStorage.setItem(STORAGE_KEY_PROFILE, 'deleted-profile');
		const vMissing = renderPage();
		await waitFor(() =>
			expect(toastStore.warning).toHaveBeenCalledWith(
				'Selected profile is no longer available; using default config.',
				5000,
			),
		);
		expect((vMissing.getByLabelText('Profile') as HTMLSelectElement).value).toBe('');
		expect(localStorage.getItem(STORAGE_KEY_PROFILE)).toBeNull();
		vMissing.unmount();

		endSession();
		toastStore.warning.mockClear();
		localStorage.setItem(STORAGE_KEY_PROFILE, 'prof-offline');
		apiClient.listProfiles.mockRejectedValue(new Error('Network error'));
		renderPage();
		await waitFor(() => expect(apiClient.listProfiles).toHaveBeenCalled());
		await new Promise((r) => setTimeout(r, 20));
		expect(toastStore.warning).not.toHaveBeenCalled();
		expect(localStorage.getItem(STORAGE_KEY_PROFILE)).toBe('prof-offline');
	});
});

describe('/browse plan persistence, profile defaults, and action-plan workflow', () => {
	it.each(['session', 'local'])(
		'refreshes untouched NFO after settings change (%s)',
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

	it('preserves explicit NFO/media choices, empty-output validation, legacy/bootstrap migration, and Show filter', async () => {
		await configureNFO(false);
		let view = renderPage();
		await waitFor(() => expect(radio(view, 'Skip NFO').checked).toBe(true));
		await fireEvent.click(radio(view, 'Rename in place'));
		expect(radio(view, 'Skip NFO').checked).toBe(true);
		await fireEvent.click(radio(view, 'Write NFO'));
		await fireEvent.click(radio(view, 'Metadata and artwork only'));
		expect(radio(view, 'Write NFO').checked).toBe(true);
		await fireEvent.click(radio(view, 'Skip media'));
		await fireEvent.click(radio(view, 'Skip NFO'));
		expect(view.getByText('Choose at least one metadata or media output.')).toBeTruthy();
		await fireEvent.change(view.getByLabelText('Show'), { target: { value: 'files' } });
		endSession();

		view = renderPage();
		await waitFor(() => expect(radio(view, 'Skip NFO').checked).toBe(true));
		expect(radio(view, 'Skip media').checked).toBe(true);
		expect((view.getByLabelText('Show') as HTMLSelectElement).value).toBe('files');
		expect(view.queryByText('sub')).toBeNull();
		endSession();

		localStorage.clear();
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
		view = renderPage();
		await waitFor(() => expect(radio(view, 'Skip NFO').checked).toBe(true));
		expect(view.getByText('Choose at least one metadata or media output.')).toBeTruthy();
		endSession();

		localStorage.clear();
		view = renderPage({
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
		endSession();

		localStorage.clear();
		sessionStorage.setItem(STORAGE_KEY_SCRAPE_STATE, JSON.stringify({ operationMode: 'update' }));
		view = renderPage();
		await waitFor(() => expect(radio(view, 'Skip NFO').checked).toBe(true));
		expect(radio(view, 'Leave video files in place').checked).toBe(true);
	});

	it('applies restored profile operation/destination defaults and remembers per-profile plans across sessions', async () => {
		const styled = makeProfile({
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
		apiClient.listProfiles.mockResolvedValue({ profiles: [styled], total: 1 } as never);
		const v1 = renderPage();
		await waitFor(() => expect(radio(v1, 'Rename in place').checked).toBe(true));
		expect(radio(v1, 'Skip NFO').checked).toBe(true);
		expect(radio(v1, 'Skip media').checked).toBe(true);
		endSession();

		localStorage.clear();
		localStorage.setItem(STORAGE_KEY_PROFILE, 'prof-anime');
		localStorage.setItem('javinizer_output_path', '/library/elsewhere');
		apiClient.listProfiles.mockResolvedValue({
			profiles: [makeProfile({ source_dir: '', destination_dir: '/library/anime' })],
			total: 1,
		} as never);
		const v2 = renderPage();
		await waitFor(() =>
			expect((v2.getByLabelText('Output Destination') as HTMLInputElement).value).toBe(
				'/library/anime',
			),
		);
		await waitFor(() =>
			expect(
				JSON.parse(localStorage.getItem('javinizer_browse_plans') ?? '{}')['prof-anime']
					?.destination,
			).toBe('/library/anime'),
		);
		endSession();

		localStorage.clear();
		apiClient.listProfiles.mockResolvedValue({
			profiles: [makeProfile({ source_dir: '', destination_dir: '' })],
			total: 1,
		} as never);
		let v3 = renderPage();
		await v3.findByRole('option', { name: 'Anime 4K' });
		await waitFor(() => expect(radio(v3, 'Write NFO').checked).toBe(true));
		await fireEvent.click(radio(v3, 'Skip NFO'));
		await fireEvent.change(v3.getByLabelText('Profile'), { target: { value: 'prof-anime' } });
		await waitFor(() => expect(radio(v3, 'Write NFO').checked).toBe(true));
		await fireEvent.click(radio(v3, 'Skip media'));
		await fireEvent.change(v3.getByLabelText('Profile'), { target: { value: '' } });
		await waitFor(() => expect(radio(v3, 'Skip NFO').checked).toBe(true));
		expect(radio(v3, 'Download missing').checked).toBe(true);
		endSession();

		v3 = renderPage();
		await waitFor(() => expect(radio(v3, 'Skip NFO').checked).toBe(true));
		await fireEvent.change(v3.getByLabelText('Profile'), { target: { value: 'prof-anime' } });
		await waitFor(() => expect(radio(v3, 'Skip media').checked).toBe(true));
		expect(radio(v3, 'Write NFO').checked).toBe(true);
	});

	it('renders compact action plan, skeleton, operation modes, presets, options popover, collapse persistence, and source contracts', async () => {
		const configReq = deferred<unknown>();
		const defaultCfg = await apiClient.getConfig();
		apiClient.getConfig.mockReturnValueOnce(configReq.promise as never);
		const skel = renderPage();
		const region = skel.getByRole('region', { name: 'Operation plan' });
		expect(region.querySelector('[aria-busy="true"]')).toBeTruthy();
		expect(skel.queryByRole('radio', { name: /Organize into another location/ })).toBeNull();
		configReq.resolve(defaultCfg);
		await skel.findByRole('radio', { name: /Organize into another location/ });
		expect(region.querySelector('[aria-busy="true"]')).toBeNull();

		expect(
			skel.getByText(/Place files in a destination using configured naming templates/).id,
		).toBe('video-operation-help');
		const row = skel.getByLabelText('Output Destination').closest('.flex-wrap')!;
		expect(row.textContent).toContain('NFO output');
		expect(row.textContent).toContain('Media downloads');
		const brief = skel.container.querySelector('[aria-live="polite"]');
		expect(brief?.querySelector('ul')?.className).toContain('font-mono');
		expect(brief?.textContent).toContain('Organize videos into another location');
		expect(skel.queryByText('Existing metadata merge')).toBeNull();
		expect(skel.queryByRole('radio', { name: 'Replace existing' })).toBeNull();

		const skipNfo = radio(skel, 'Skip NFO');
		expect(skipNfo.name).toBe('nfo-output');
		await fireEvent.click(skipNfo);
		await waitFor(() => expect(skel.getByText('Skip NFO output')).toBeTruthy());

		await fireEvent.click(skel.getByRole('radio', { name: /Metadata and artwork only/ }));
		await waitFor(() => expect(skel.getByText('Update metadata and artwork only')).toBeTruthy());
		expect(skel.queryByText('Existing metadata merge')).toBeNull();

		await fireEvent.click(skel.getByRole('radio', { name: /Leave video files in place/ }));
		await waitFor(() => expect(skel.getByText('Existing metadata merge')).toBeTruthy());
		expect(skel.queryByLabelText('Output Destination')).toBeNull();
		const replace = radio(skel, 'Replace existing');
		expect(replace.name).toBe('media-policy');
		await fireEvent.click(replace);
		await waitFor(() =>
			expect(
				skel.getByText('Replace existing enabled media (destructive)', { exact: true }),
			).toBeTruthy(),
		);

		const aggressive = await skel.findByRole('button', { name: /Aggressive/ });
		expect(aggressive.getAttribute('aria-pressed')).toBe('false');
		await fireEvent.click(aggressive);
		expect(aggressive.getAttribute('aria-pressed')).toBe('true');
		expect((skel.getByLabelText(/Scalar Fields/) as HTMLSelectElement).value).toBe(
			'prefer-scraper',
		);
		expect((skel.getByLabelText(/Array Fields/) as HTMLSelectElement).value).toBe('replace');

		const trigger = skel.getByRole('button', { name: /^Options$/ });
		await fireEvent.click(trigger);
		const panel = skel.getByRole('region', { name: 'Options' });
		expect(panel.className).toContain('absolute');
		expect(panel.className).toContain('bottom-full');
		await fireEvent.keyDown(window, { key: 'Escape' });
		await waitFor(() => expect(trigger.getAttribute('aria-expanded')).toBe('false'));
		expect(document.activeElement).toBe(trigger);

		await fireEvent.click(skel.getByRole('button', { name: 'Collapse plan' }));
		expect(skel.getByRole('button', { name: 'Expand plan' }).getAttribute('aria-expanded')).toBe(
			'false',
		);
		await waitFor(() => {
			expect(
				JSON.parse(sessionStorage.getItem(STORAGE_KEY_SCRAPE_STATE) ?? '{}').planExpanded,
			).toBe(false);
			const encoded = document.cookie
				.split('; ')
				.find((v) => v.startsWith(`${BrowseBootstrapCookie}=`))
				?.split('=')[1];
			expect(encoded ? decodeBrowseBootstrap(encoded)?.planExpanded : undefined).toBe(false);
		});
		await fireEvent.click(skel.getByRole('button', { name: 'Expand plan' }));
		expect(skel.getByRole('button', { name: 'Collapse plan' }).getAttribute('aria-expanded')).toBe(
			'true',
		);
		endSession();

		const collapsed = renderPage({
			data: {
				browseBootstrap: {
					version: 1,
					applyPlan: null,
					initialPath: '',
					destinationPath: '',
					forceRefresh: false,
					showScraperSelector: false,
					selectedScrapers: [],
					manualScrapeMode: false,
					planExpanded: false,
				},
			},
		});
		expect(
			collapsed.getByRole('button', { name: 'Expand plan' }).getAttribute('aria-expanded'),
		).toBe('false');
		expect(collapsed.queryByRole('region', { name: 'Operation plan' })).toBeNull();

		expect(planSource).toContain('aria-controls="apply-plan-body"');
		expect(planSource).toContain('role="region"');
		expect(planSource).toContain('transition:slide');
		expect(planSource).toContain('@media (prefers-reduced-motion: reduce)');
		expect(planSource).toContain('flex flex-wrap items-end gap-x-5 gap-y-3');
		expect(planSource).toContain('grid gap-3 sm:grid-cols-2');
		expect(pageSource).toContain('<OperationPlan {store} ready={mounted} />');
		expect(pageSource).toContain('@media (prefers-reduced-motion: reduce)');
		expect(appStyles).toContain('scrollbar-gutter: stable');
	}, 15_000);
});
