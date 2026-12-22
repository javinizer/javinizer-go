import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import { createTestQueryClient } from '$lib/test-setup';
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
	{
		id: 'prof-anime',
		slug: 'anime',
		name: 'Anime 4K',
		description: '',
		source_dir: '/src/anime',
		destination_dir: '/dest/anime',
		selected_scrapers: ['dmm'],
		overrides: {},
		overridden_sections: [],
		version: 1,
		created_at: '2026-01-01T00:00:00Z',
		updated_at: '2026-01-01T00:00:00Z',
	},
	{
		id: 'prof-drama',
		slug: 'drama',
		name: 'Drama',
		description: '',
		source_dir: '/src/drama',
		destination_dir: '/dest/drama',
		selected_scrapers: ['r18dev'],
		overrides: {},
		overridden_sections: [],
		version: 1,
		created_at: '2026-01-01T00:00:00Z',
		updated_at: '2026-01-01T00:00:00Z',
	},
];

const completedPath = '/incoming/IPX-001.mp4';
const failedPath = '/incoming/FAIL-002.mp4';

function makeJob(overrides: Partial<BatchJobResponse> = {}): BatchJobResponse {
	return {
		id: 'job-profile-1',
		status: 'completed',
		total_files: 2,
		completed: 1,
		failed: 1,
		operation_count: 0,
		reverted_count: 0,
		noop_count: 0,
		excluded: {},
		progress: 100,
		destination: '/dest/initial',
		update: false,
		apply_generation: 0,
		started_at: '2026-01-01T00:00:00Z',
		results: {
			[completedPath]: {
				result_id: 'res-1',
				file_path: completedPath,
				movie_id: 'IPX-001',
				status: 'completed',
				revision: 1,
				started_at: '2026-01-01T00:00:00Z',
				is_multi_part: false,
				part_number: 1,
				part_suffix: '',
				movie: {
					id: 'IPX-001',
					title: 'Sample Movie',
					actresses: [],
					credits: [],
					genres: [],
				},
			},
			[failedPath]: {
				result_id: 'res-failed',
				file_path: failedPath,
				movie_id: 'FAIL-002',
				status: 'failed',
				error: 'not found',
				started_at: '2026-01-01T00:00:00Z',
				is_multi_part: false,
				part_number: 1,
				part_suffix: '',
			},
		},
		...overrides,
	};
}

const clients: QueryClient[] = [];

async function mountState(initialJob: BatchJobResponse) {
	let liveJob = structuredClone(initialJob);
	vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(liveJob));
	vi.spyOn(apiClient, 'listProfiles').mockResolvedValue({
		profiles: profileList,
		total: profileList.length,
	});
	vi.spyOn(apiClient, 'getProfile').mockImplementation(async (id) => {
		const base = profileList.find((p) => p.id === id) ?? profileList[0];
		return {
			...base,
			effective_config: id === 'prof-anime' ? animeConfig : dramaConfig,
		};
	});

	const client = createTestQueryClient({
		defaultOptions: {
			queries: { retry: false, gcTime: 0 },
			mutations: { retry: false, gcTime: 0 },
		},
	});
	clients.push(client);

	let state!: ReturnType<typeof createReviewState>;
	const view = render(
		Harness,
		{
			jobId: initialJob.id,
			capture: (captured) => {
				state = captured;
			},
		},
		{ wrapper: QueryClientWrapper, wrapperProps: { client } },
	);

	await waitFor(() => expect(state.job?.id).toBe(initialJob.id));
	return {
		state,
		view,
		client,
		setLiveJob: (next: BatchJobResponse) => {
			liveJob = structuredClone(next);
		},
		getLiveJob: () => liveJob,
	};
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
	it('hydrates effective_config when job starts with an active profile', async () => {
		const { state } = await mountState(
			makeJob({
				profile_id: 'prof-anime',
				profile_name: 'Anime 4K',
				profile_missing: false,
			}),
		);

		await waitFor(() => {
			expect(state.profiles).toHaveLength(2);
			expect(state.config?.output?.folder_format).toBe('[<MAKER>] <ID>');
		});
		expect(apiClient.getProfile).toHaveBeenCalledWith('prof-anime', true);
		expect(state.showTrailerPanel).toBe(false);
		expect(state.completenessConfig?.tiers.essential.weight).toBe(60);
	});

	it('swaps profile, invalidates queries, refetches organize preview, and manages destination suggestion', async () => {
		const initial = makeJob();
		const { state, client, setLiveJob, getLiveJob } = await mountState(initial);
		const invalidateSpy = vi.spyOn(client, 'invalidateQueries');
		const toastSuccessSpy = vi.spyOn(toastStore, 'success');

		await waitFor(() => expect(apiClient.previewOrganize).toHaveBeenCalledTimes(1));

		const updateSpy = vi
			.spyOn(apiClient, 'updateBatchJobProfile')
			.mockImplementation(async (_jobId, profileId) => {
				if (profileId === 'prof-anime') {
					setLiveJob({
						...getLiveJob(),
						profile_id: 'prof-anime',
						profile_name: 'Anime 4K',
						profile_missing: false,
					});
					return {
						job_id: initial.id,
						profile_id: 'prof-anime',
						profile_name: 'Anime 4K',
						destination_dir: '/dest/anime',
					};
				}
				setLiveJob({
					...getLiveJob(),
					profile_id: undefined,
					profile_name: undefined,
					profile_missing: false,
				});
				return {
					job_id: initial.id,
					profile_id: '',
					profile_name: '',
					destination_dir: '',
				};
			});

		await state.swapProfile('prof-anime');

		expect(updateSpy).toHaveBeenCalledWith(initial.id, 'prof-anime');
		expect(state.job?.profile_id).toBe('prof-anime');
		expect(state.job?.profile_name).toBe('Anime 4K');
		expect(state.job?.profile_missing).toBe(false);
		expect(state.suggestedProfileDestination).toBe('/dest/anime');
		expect(toastSuccessSpy).toHaveBeenCalledWith(
			m.review_profile_swapped_toast({ name: 'Anime 4K' }),
		);

		expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['batch-job', initial.id] });
		expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['batch-jobs'] });
		expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['organize-preview', initial.id] });
		expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['profile-effective'] });

		await waitFor(() => {
			expect(state.config?.output?.folder_format).toBe('[<MAKER>] <ID>');
			expect(vi.mocked(apiClient.previewOrganize).mock.calls.length).toBeGreaterThanOrEqual(2);
		});

		state.dismissSuggestedProfileDestination();
		expect(state.suggestedProfileDestination).toBeNull();
		expect(state.destinationPath).toBe('/dest/initial');

		await state.swapProfile('prof-anime');
		expect(state.suggestedProfileDestination).toBe('/dest/anime');

		state.useSuggestedProfileDestination();
		expect(state.destinationPath).toBe('/dest/anime');
		expect(state.suggestedProfileDestination).toBeNull();

		await state.swapProfile('');
		expect(state.job?.profile_id).toBeUndefined();
		expect(state.suggestedProfileDestination).toBeNull();
		expect(state.config?.output?.folder_format).toBe('<ID>');
		expect(toastSuccessSpy).toHaveBeenCalledWith(
			m.review_profile_swapped_toast({ name: m.profile_default_option() }),
		);
	});

	it('clears destination suggestion when profile destination matches current destination', async () => {
		const initial = makeJob({ destination: '/dest/anime' });
		const { state, setLiveJob, getLiveJob } = await mountState(initial);

		vi.spyOn(apiClient, 'updateBatchJobProfile').mockImplementation(async () => {
			setLiveJob({
				...getLiveJob(),
				profile_id: 'prof-anime',
				profile_name: 'Anime 4K',
				profile_missing: false,
			});
			return {
				job_id: initial.id,
				profile_id: 'prof-anime',
				profile_name: 'Anime 4K',
				destination_dir: '/dest/anime',
			};
		});

		await state.swapProfile('prof-anime');
		expect(state.suggestedProfileDestination).toBeNull();
	});

	it('shows error toast and preserves job profile when swap fails', async () => {
		const initial = makeJob({
			profile_id: 'prof-anime',
			profile_name: 'Anime 4K',
			profile_missing: false,
		});
		const { state } = await mountState(initial);
		const toastErrorSpy = vi.spyOn(toastStore, 'error');

		vi.spyOn(apiClient, 'updateBatchJobProfile').mockRejectedValue(new Error('profile not found'));

		await state.swapProfile('prof-drama');

		expect(state.job?.profile_id).toBe('prof-anime');
		expect(state.swappingProfile).toBe(false);
		expect(toastErrorSpy).toHaveBeenCalledWith(
			m.review_profile_swap_failed({ error: 'profile not found' }),
		);
	});

	it('falls back to global config and default scrapers when profile_missing is true', async () => {
		const initial = makeJob({
			profile_id: 'prof-deleted',
			profile_missing: true,
		});
		const getScrapersSpy = vi
			.spyOn(apiClient, 'getScrapers')
			.mockResolvedValue([{ name: 'dmm', display_title: 'DMM', enabled: true } as Scraper]);
		const { state } = await mountState(initial);

		await waitFor(() => expect(state.profiles).toHaveLength(2));
		expect(apiClient.getProfile).not.toHaveBeenCalled();
		expect(state.config?.output?.folder_format).toBe('<ID>');

		await state.openRescrapeModal('IPX-001');
		expect(getScrapersSpy).toHaveBeenCalledWith();
	});

	it('refreshes scrapers across all rescrape paths when switching profiles', async () => {
		const initial = makeJob({
			profile_id: 'prof-anime',
			profile_name: 'Anime 4K',
			profile_missing: false,
		});
		const { state, setLiveJob, getLiveJob } = await mountState(initial);
		const getScrapersSpy = vi
			.spyOn(apiClient, 'getScrapers')
			.mockResolvedValue([{ name: 'dmm', display_title: 'DMM', enabled: true } as Scraper]);

		await state.openRescrapeModal('IPX-001');
		expect(getScrapersSpy).toHaveBeenLastCalledWith('prof-anime');

		state.showRescrapeModal = false;
		vi.spyOn(apiClient, 'updateBatchJobProfile').mockImplementation(async (_jobId, profileId) => {
			setLiveJob({
				...getLiveJob(),
				profile_id: profileId || undefined,
				profile_name: profileId ? 'Drama' : undefined,
				profile_missing: false,
			});
			return {
				job_id: initial.id,
				profile_id: profileId ?? '',
				profile_name: profileId ? 'Drama' : '',
				destination_dir: '',
			};
		});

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
			const { state } = await mountState(makeJob({ status }));
			expect(state.profileSwapDisabled).toBe(true);

			const updateSpy = vi.spyOn(apiClient, 'updateBatchJobProfile');
			await state.swapProfile('prof-anime');
			expect(updateSpy).not.toHaveBeenCalled();
		},
	);

	it('disables profile swap while organizing is true', async () => {
		const { state } = await mountState(makeJob({ status: 'completed' }));
		expect(state.profileSwapDisabled).toBe(false);
		state.organizing = true;
		expect(state.profileSwapDisabled).toBe(true);
	});

	it('wires profile selector and suggested destination banner on the review page', async () => {
		let liveJob = makeJob();
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(liveJob));
		vi.spyOn(apiClient, 'listProfiles').mockResolvedValue({
			profiles: profileList,
			total: profileList.length,
		});
		vi.spyOn(apiClient, 'getProfile').mockImplementation(async (id) => ({
			...(profileList.find((p) => p.id === id) ?? profileList[0]),
			effective_config: animeConfig,
		}));
		vi.spyOn(apiClient, 'updateBatchJobProfile').mockImplementation(async () => {
			liveJob = {
				...liveJob,
				profile_id: 'prof-anime',
				profile_name: 'Anime 4K',
				profile_missing: false,
			};
			return {
				job_id: liveJob.id,
				profile_id: 'prof-anime',
				profile_name: 'Anime 4K',
				destination_dir: '/dest/anime',
			};
		});

		const client = createTestQueryClient({
			defaultOptions: {
				queries: { retry: false, gcTime: 0 },
				mutations: { retry: false, gcTime: 0 },
			},
		});
		clients.push(client);

		const view = render(Page, {}, { wrapper: QueryClientWrapper, wrapperProps: { client } });

		const select = (await view.findByLabelText(m.review_profile_label())) as HTMLSelectElement;
		await waitFor(() => expect(select.options.length).toBe(3));

		await fireEvent.change(select, { target: { value: 'prof-anime' } });

		await waitFor(() => {
			expect(
				view.queryByText(m.review_profile_suggested_dest({ destination: '/dest/anime' })),
			).not.toBeNull();
		});
		expect(select.value).toBe('prof-anime');

		await fireEvent.click(view.getByRole('button', { name: m.review_profile_use_destination() }));
		await waitFor(() => {
			expect(
				view.queryByText(m.review_profile_suggested_dest({ destination: '/dest/anime' })),
			).toBeNull();
		});
	});
});
