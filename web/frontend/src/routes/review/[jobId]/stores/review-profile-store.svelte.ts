import { createQuery, type QueryClient } from '@tanstack/svelte-query';
import { apiClient } from '$lib/api/client';
import { getErrorMessage } from '$lib/utils';
import { createConfigQuery } from '$lib/query/queries';
import type {
	BatchJobResponse,
	CompletenessConfig,
	ProfileResponse,
	Scraper,
} from '$lib/api/types';
import { toastStore } from '$lib/stores/toast';
import { defineAccessors, defineGetters } from '$lib/stores/reactive';
import * as m from '$lib/paraglide/messages';

export interface ReviewProfileStoreDeps {
	getJobId: () => string;
	getRouteGeneration: () => number;
	getJob: () => BatchJobResponse | null;
	getOrganizing: () => boolean;
	getDestinationPath: () => string;
	setDestinationPath: (path: string) => void;
	acceptJobSnapshot: (nextJob: BatchJobResponse | null) => void;
	invalidateCollisions: (opts?: { clearReport?: boolean }) => void;
	queryClient: QueryClient;
}

export function createReviewProfileStore(deps: ReviewProfileStoreDeps) {
	const configQuery = createConfigQuery();
	const profilesQuery = createQuery(() => ({
		queryKey: ['profiles'],
		queryFn: () => {
			if (typeof apiClient.listProfiles !== 'function') {
				return Promise.resolve({ profiles: [], total: 0 });
			}
			return apiClient.listProfiles();
		},
		staleTime: 30_000,
		retry: false,
	}));
	const profiles = $derived<ProfileResponse[]>(profilesQuery.data?.profiles ?? []);
	const profileEffectiveQuery = createQuery(() => {
		const job = deps.getJob();
		const profileId = job?.profile_id?.trim() ?? '';
		return {
			queryKey: ['profile-effective', profileId],
			queryFn: () => {
				if (!profileId || typeof apiClient.getProfile !== 'function') {
					return Promise.resolve(null);
				}
				return apiClient.getProfile(profileId, true);
			},
			enabled: Boolean(profileId && !job?.profile_missing),
			staleTime: 30_000,
			retry: false,
		};
	});
	const config = $derived(
		deps.getJob()?.profile_id && !deps.getJob()?.profile_missing
			? (profileEffectiveQuery.data?.effective_config ?? configQuery.data ?? null)
			: (configQuery.data ?? null),
	);
	const completenessConfig = $derived<CompletenessConfig | undefined>(
		config?.metadata?.completeness?.enabled ? config.metadata.completeness : undefined,
	);

	let availableScrapers = $state<Scraper[]>([]);
	let scrapersProfileId: string | null = null;
	let swappingProfile = $state(false);
	let suggestedProfileDestination = $state<string | null>(null);

	const profileSwapDisabled = $derived.by(() => {
		const job = deps.getJob();
		return (
			!job ||
			job.status === 'running' ||
			job.status === 'organized' ||
			job.status === 'reverted' ||
			deps.getOrganizing() ||
			swappingProfile
		);
	});

	function activeScraperProfileId(targetJob: BatchJobResponse | null = deps.getJob()): string {
		return targetJob?.profile_id && !targetJob?.profile_missing ? targetJob.profile_id : '';
	}

	function invalidateScrapersIfProfileChanged(nextJob: BatchJobResponse | null) {
		const nextProfileId = activeScraperProfileId(nextJob);
		if (scrapersProfileId !== null && scrapersProfileId !== nextProfileId) {
			availableScrapers = [];
			scrapersProfileId = null;
		}
	}

	async function ensureScrapersForActiveProfile(): Promise<Scraper[]> {
		const targetJobId = deps.getJobId();
		const targetGeneration = deps.getRouteGeneration();
		const activeProfileId = activeScraperProfileId();
		if (availableScrapers.length > 0 && scrapersProfileId === activeProfileId) {
			return availableScrapers;
		}
		const loaded = activeProfileId
			? await apiClient.getScrapers(activeProfileId)
			: await apiClient.getScrapers();
		if (deps.getJobId() !== targetJobId || deps.getRouteGeneration() !== targetGeneration) {
			return availableScrapers;
		}
		availableScrapers = loaded;
		scrapersProfileId = activeProfileId;
		return loaded;
	}

	async function swapProfile(newProfileId: string) {
		const job = deps.getJob();
		if (!job || profileSwapDisabled) return;
		const targetJobId = deps.getJobId();
		const targetGeneration = deps.getRouteGeneration();
		swappingProfile = true;
		try {
			const resp = await apiClient.updateBatchJobProfile(targetJobId, newProfileId);
			if (deps.getJobId() !== targetJobId || deps.getRouteGeneration() !== targetGeneration) return;
			const currentJob = deps.getJob();
			if (currentJob && currentJob.id === targetJobId) {
				deps.acceptJobSnapshot({
					...currentJob,
					profile_id: resp.profile_id || undefined,
					profile_name: resp.profile_name || undefined,
					profile_missing: false,
				});
			}
			availableScrapers = [];
			scrapersProfileId = null;
			deps.invalidateCollisions({ clearReport: true });
			void deps.queryClient.invalidateQueries({ queryKey: ['batch-job', targetJobId] });
			void deps.queryClient.invalidateQueries({ queryKey: ['batch-jobs'] });
			void deps.queryClient.invalidateQueries({ queryKey: ['organize-preview', targetJobId] });
			void deps.queryClient.invalidateQueries({ queryKey: ['profile-effective'] });
			toastStore.success(
				m.review_profile_swapped_toast({
					name: resp.profile_name || m.profile_default_option(),
				}),
			);
			const nextDest = resp.destination_dir?.trim() ?? '';
			if (nextDest && nextDest !== deps.getDestinationPath().trim()) {
				suggestedProfileDestination = nextDest;
			} else {
				suggestedProfileDestination = null;
			}
		} catch (err) {
			if (deps.getJobId() !== targetJobId || deps.getRouteGeneration() !== targetGeneration) return;
			toastStore.error(
				m.review_profile_swap_failed({
					error: getErrorMessage(err, String(err)),
				}),
			);
		} finally {
			if (deps.getJobId() === targetJobId && deps.getRouteGeneration() === targetGeneration) {
				swappingProfile = false;
			}
		}
	}

	function useSuggestedProfileDestination() {
		if (!suggestedProfileDestination) return;
		deps.setDestinationPath(suggestedProfileDestination);
		suggestedProfileDestination = null;
	}

	function dismissSuggestedProfileDestination() {
		suggestedProfileDestination = null;
	}

	function resetForJob() {
		availableScrapers = [];
		scrapersProfileId = null;
		swappingProfile = false;
		suggestedProfileDestination = null;
	}

	const base = defineGetters(
		{
			invalidateScrapersIfProfileChanged,
			ensureScrapersForActiveProfile,
			swapProfile,
			useSuggestedProfileDestination,
			dismissSuggestedProfileDestination,
			resetForJob,
		},
		{
			profiles: () => profiles,
			config: () => config,
			completenessConfig: () => completenessConfig,
			swappingProfile: () => swappingProfile,
			suggestedProfileDestination: () => suggestedProfileDestination,
			profileSwapDisabled: () => profileSwapDisabled,
		},
	);
	return defineAccessors(base, {
		availableScrapers: [() => availableScrapers, (v: Scraper[]) => (availableScrapers = v)],
	});
}
