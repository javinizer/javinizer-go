import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import { createTestQueryClient } from '$lib/test-setup';
import { makeBatchJob, makeFileResult, makeMovie, makeProfile } from '$lib/test-fixtures';
import type { QueryClient } from '@tanstack/svelte-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import { apiClient } from '$lib/api/client';
import { toastStore } from '$lib/stores/toast';
import * as m from '$lib/paraglide/messages';
import type {
	BatchJobResponse,
	Config,
	FileResult,
	ProfileResponse,
	Scraper,
} from '$lib/api/types';
import type { createReviewState } from './stores/review-state.svelte';
import Harness from '../../../../test/harness/ReviewStateHarness.svelte';
import Page from './+page.svelte';

const mocks = vi.hoisted(() => ({
	globalConfig: {
		output: {
			operation_mode: 'organize',
			folder_format: '<ID>',
			subfolder_format: [],
			download_cover: true,
			download_poster: true,
			download_extrafanart: true,
			download_trailer: true,
		},
		metadata: {
			completeness: {
				enabled: true,
				tiers: {
					essential: { weight: 50, fields: ['id', 'title'] },
					important: { weight: 30, fields: ['genres'] },
					nice_to_have: { weight: 20, fields: ['series'] },
				},
			},
		},
		webui: { default_review_view: 'detail' },
	} as unknown as Config,
}));

vi.mock('$app/environment', () => ({ browser: true }));
vi.mock('svelte/transition', async (importOriginal) => ({
	...(await importOriginal<typeof import('svelte/transition')>()),
	fade: () => ({ duration: 0 }),
}));
vi.mock('$app/stores', async () => {
	const { writable } = await import('svelte/store');
	return {
		page: writable({
			params: { jobId: 'job-profile-1' },
			url: new URL('http://localhost/review/job-profile-1?view=detail'),
		}),
	};
});
vi.mock('$lib/query/queries', () => ({
	createConfigQuery: () => ({ data: mocks.globalConfig }),
	createFavoriteGenresQuery: () => ({ data: { favorites: [] }, isError: false }),
}));
vi.mock('$lib/stores/websocket', () => ({
	websocketStore: { subscribe: () => () => {}, clearMessages: vi.fn() },
}));

const animeConfig: Config = {
	...mocks.globalConfig,
	output: {
		...mocks.globalConfig.output!,
		folder_format: '[<MAKER>] <ID>',
		download_trailer: false,
	},
	metadata: {
		completeness: {
			enabled: true,
			tiers: {
				essential: { weight: 60, fields: ['id', 'title', 'maker'] },
				important: { weight: 25, fields: ['genres'] },
				nice_to_have: { weight: 15, fields: ['series'] },
			},
		},
	},
};
const dramaConfig: Config = {
	...mocks.globalConfig,
	output: {
		...mocks.globalConfig.output!,
		folder_format: '<YEAR>/<ID>',
		operation_mode: 'in-place',
	},
};
const profileList: ProfileResponse[] = [
	makeProfile({
		id: 'prof-anime',
		slug: 'anime',
		name: 'Anime 4K',
		source_dir: '/src/anime',
		destination_dir: '/dest/anime',
		selected_scrapers: ['dmm'],
	}),
	makeProfile({
		id: 'prof-drama',
		slug: 'drama',
		name: 'Drama',
		source_dir: '/src/drama',
		destination_dir: '/dest/drama',
		selected_scrapers: ['r18dev'],
	}),
];

const completedPath = '/incoming/IPX-001.mp4';
const failedPath = '/incoming/FAIL-002.mp4';

const makeJob = (overrides: Partial<BatchJobResponse> = {}): BatchJobResponse =>
	makeBatchJob({
		id: 'job-profile-1',
		total_files: 2,
		completed: 1,
		failed: 1,
		destination: '/dest/initial',
		results: {
			[completedPath]: makeFileResult({
				result_id: 'res-1',
				file_path: completedPath,
				movie_id: 'IPX-001',
				revision: 1,
				movie: makeMovie({
					id: 'IPX-001',
					title: 'Sample Movie',
					actresses: [],
					credits: [],
					genres: [],
				}),
			}),
			[failedPath]: makeFileResult({
				result_id: 'res-failed',
				file_path: failedPath,
				movie_id: 'FAIL-002',
				status: 'failed',
				error: 'not found',
				movie: undefined,
			}),
		},
		...overrides,
	});

const clients: QueryClient[] = [];

function setupProfileAPIs(initialJob: BatchJobResponse) {
	let liveJob = structuredClone(initialJob);
	vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(liveJob));
	vi.spyOn(apiClient, 'listProfiles').mockResolvedValue({
		profiles: profileList,
		total: profileList.length,
	});
	vi.spyOn(apiClient, 'getProfile').mockImplementation(async (id) => ({
		...(profileList.find((p) => p.id === id) ?? profileList[0]),
		effective_config: id === 'prof-anime' ? animeConfig : dramaConfig,
	}));
	const updateSpy = vi
		.spyOn(apiClient, 'updateBatchJobProfile')
		.mockImplementation(async (_jobId, profileId) => {
			const match = profileList.find((p) => p.id === profileId);
			liveJob = {
				...liveJob,
				profile_id: match?.id,
				profile_name: match?.name,
				profile_missing: false,
			};
			return {
				job_id: liveJob.id,
				profile_id: match?.id ?? '',
				profile_name: match?.name ?? '',
				destination_dir: match?.destination_dir ?? '',
			};
		});
	const client = createTestQueryClient({
		defaultOptions: {
			queries: { retry: false, gcTime: 0 },
			mutations: { retry: false, gcTime: 0 },
		},
	});
	clients.push(client);
	return { client, updateSpy };
}

async function mountState(initialJob: BatchJobResponse) {
	const { client, updateSpy } = setupProfileAPIs(initialJob);
	let state!: ReturnType<typeof createReviewState>;
	const view = render(
		Harness,
		{
			jobId: initialJob.id,
			capture: (captured: ReturnType<typeof createReviewState>) => {
				state = captured;
			},
		},
		{ wrapper: QueryClientWrapper, wrapperProps: { client } },
	);
	await waitFor(() => expect(state.job?.id).toBe(initialJob.id));
	return { state, view, client, updateSpy };
}

beforeEach(() => {
	localStorage.clear();
	sessionStorage.clear();
	toastStore.clear();
	Object.defineProperty(Element.prototype, 'animate', {
		configurable: true,
		value: () => ({ cancel: vi.fn(), finished: Promise.resolve(), onfinish: null }),
	});
	Object.defineProperty(Element.prototype, 'getAnimations', {
		configurable: true,
		value: () => [],
	});
	vi.spyOn(apiClient, 'previewOrganize').mockResolvedValue({
		folder_name: 'IPX-001',
		file_name: 'IPX-001.mp4',
		full_path: '/dest/initial/IPX-001/IPX-001.mp4',
	});
	vi.spyOn(apiClient, 'getExistingNFO').mockResolvedValue({});
	vi.spyOn(apiClient, 'previewDisplayTitle').mockResolvedValue({ display_title: 'IPX-001 Sample' });
	vi.spyOn(apiClient, 'listCollisions').mockResolvedValue({ collisions: [] });
	vi.spyOn(apiClient, 'reviewVideoCollisions').mockResolvedValue({
		items: [],
		new: 1,
		replaced: 0,
		skipped: 0,
		unresolved: 0,
		same_file: 0,
	});
});

afterEach(() => {
	cleanup();
	clients.splice(0).forEach((c) => c.clear());
	vi.restoreAllMocks();
	localStorage.clear();
	sessionStorage.clear();
	toastStore.clear();
});

describe('review profile switching and hydration', () => {
	it('hydrates active effective_config and falls back to global config when profile_missing', async () => {
		const { state, view } = await mountState(
			makeJob({ profile_id: 'prof-anime', profile_name: 'Anime 4K', profile_missing: false }),
		);
		await waitFor(() => {
			expect(state.profiles).toHaveLength(2);
			expect(state.config?.output?.folder_format).toBe('[<MAKER>] <ID>');
		});
		expect(apiClient.getProfile).toHaveBeenCalledWith('prof-anime', true);
		expect(state.showTrailerPanel).toBe(false);
		expect(state.completenessConfig?.tiers.essential.weight).toBe(60);
		view.unmount();

		vi.mocked(apiClient.getProfile).mockClear();
		const getScrapersSpy = vi
			.spyOn(apiClient, 'getScrapers')
			.mockResolvedValue([{ name: 'dmm', display_title: 'DMM', enabled: true } as Scraper]);
		const { state: missing } = await mountState(
			makeJob({ profile_id: 'prof-deleted', profile_missing: true }),
		);
		await waitFor(() => expect(missing.profiles).toHaveLength(2));
		expect(apiClient.getProfile).not.toHaveBeenCalled();
		expect(missing.config?.output?.folder_format).toBe('<ID>');
		await missing.openRescrapeModal('IPX-001');
		expect(getScrapersSpy).toHaveBeenCalledWith();
	});

	it('swaps profile, invalidates queries, handles suggested destination and swap failures', async () => {
		const initial = makeJob();
		const { state, client, updateSpy } = await mountState(initial);
		const invalidateSpy = vi.spyOn(client, 'invalidateQueries');
		const toastSuccessSpy = vi.spyOn(toastStore, 'success');
		const toastErrorSpy = vi.spyOn(toastStore, 'error');
		await waitFor(() => expect(apiClient.previewOrganize).toHaveBeenCalledTimes(1));

		await state.swapProfile('prof-anime');
		expect(updateSpy).toHaveBeenCalledWith(initial.id, 'prof-anime');
		expect(state.job?.profile_id).toBe('prof-anime');
		expect(state.job?.profile_name).toBe('Anime 4K');
		expect(state.suggestedProfileDestination).toBe('/dest/anime');
		expect(toastSuccessSpy).toHaveBeenCalledWith(
			m.review_profile_swapped_toast({ name: 'Anime 4K' }),
		);
		for (const queryKey of [
			['batch-job', initial.id],
			['batch-jobs'],
			['organize-preview', initial.id],
			['profile-effective'],
		]) {
			expect(invalidateSpy).toHaveBeenCalledWith({ queryKey });
		}
		await waitFor(() => {
			expect(state.config?.output?.folder_format).toBe('[<MAKER>] <ID>');
			expect(vi.mocked(apiClient.previewOrganize).mock.calls.length).toBeGreaterThanOrEqual(2);
		});

		state.dismissSuggestedProfileDestination();
		expect(state.suggestedProfileDestination).toBeNull();
		expect(state.destinationPath).toBe('/dest/initial');

		await state.swapProfile('prof-anime');
		state.useSuggestedProfileDestination();
		expect(state.destinationPath).toBe('/dest/anime');
		expect(state.suggestedProfileDestination).toBeNull();

		await state.swapProfile('prof-anime');
		expect(state.suggestedProfileDestination).toBeNull();

		updateSpy.mockRejectedValueOnce(new Error('profile not found'));
		await state.swapProfile('prof-drama');
		expect(state.job?.profile_id).toBe('prof-anime');
		expect(state.swappingProfile).toBe(false);
		expect(toastErrorSpy).toHaveBeenCalledWith(
			m.review_profile_swap_failed({ error: 'profile not found' }),
		);

		await state.swapProfile('');
		expect(state.job?.profile_id).toBeUndefined();
		expect(state.config?.output?.folder_format).toBe('<ID>');
		expect(toastSuccessSpy).toHaveBeenCalledWith(
			m.review_profile_swapped_toast({ name: m.profile_default_option() }),
		);
	});

	it('refreshes scrapers across single, bulk, and failed rescrape paths on profile swap', async () => {
		const { state } = await mountState(
			makeJob({ profile_id: 'prof-anime', profile_name: 'Anime 4K', profile_missing: false }),
		);
		const getScrapersSpy = vi
			.spyOn(apiClient, 'getScrapers')
			.mockResolvedValue([{ name: 'dmm', display_title: 'DMM', enabled: true } as Scraper]);

		await state.openRescrapeModal('IPX-001');
		expect(getScrapersSpy).toHaveBeenLastCalledWith('prof-anime');

		state.showRescrapeModal = false;
		await state.swapProfile('prof-drama');
		expect(state.availableScrapers).toEqual([]);
		state.toggleSelectionMode();
		state.toggleMovieSelection('IPX-001', false);
		await state.openBulkRescrapeModal();
		expect(getScrapersSpy).toHaveBeenLastCalledWith('prof-drama');

		state.showRescrapeModal = false;
		await state.swapProfile('');
		expect(state.availableScrapers).toEqual([]);
		await state.openRescrapeModalForFailed(state.failedResults[0] as FileResult);
		expect(getScrapersSpy).toHaveBeenLastCalledWith();
	});

	it.each(['running', 'organized', 'reverted'] as const)(
		'disables profile swap when job status is %s',
		async (status) => {
			const { state, updateSpy } = await mountState(makeJob({ status }));
			expect(state.profileSwapDisabled).toBe(true);
			await state.swapProfile('prof-anime');
			expect(updateSpy).not.toHaveBeenCalled();
		},
	);

	it('disables swap while organizing and wires selector + suggested destination banner on the page', async () => {
		const { state, view: harnessView } = await mountState(makeJob({ status: 'completed' }));
		expect(state.profileSwapDisabled).toBe(false);
		state.organizing = true;
		expect(state.profileSwapDisabled).toBe(true);
		harnessView.unmount();

		const { client } = setupProfileAPIs(makeJob());
		const view = render(Page, {}, { wrapper: QueryClientWrapper, wrapperProps: { client } });
		const select = (await view.findByLabelText(m.review_profile_label())) as HTMLSelectElement;
		await waitFor(() => expect(select.options.length).toBe(3));
		await fireEvent.change(select, { target: { value: 'prof-anime' } });
		await waitFor(() =>
			expect(
				view.queryByText(m.review_profile_suggested_dest({ destination: '/dest/anime' })),
			).not.toBeNull(),
		);
		expect(select.value).toBe('prof-anime');
		await fireEvent.click(view.getByRole('button', { name: m.review_profile_use_destination() }));
		await waitFor(() =>
			expect(
				view.queryByText(m.review_profile_suggested_dest({ destination: '/dest/anime' })),
			).toBeNull(),
		);
	});
});
