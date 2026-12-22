import { createQuery } from '@tanstack/svelte-query';
import { apiClient } from '$lib/api/client';
import { isTerminalStatus } from '$lib/utils/job-progress';

export function createConfigQuery(enabled?: () => boolean) {
	return createQuery(() => ({
		queryKey: ['config'],
		queryFn: () => apiClient.getConfig(),
		staleTime: 30_000,
		enabled: enabled?.(),
	}));
}

export function createProfilesQuery(enabled?: () => boolean) {
	return createQuery(() => ({
		queryKey: ['profiles'],
		queryFn: () => apiClient.listProfiles(),
		staleTime: 30_000,
		enabled: enabled?.(),
	}));
}

export function createScrapersQuery(getProfileId?: () => string | null | undefined) {
	return createQuery(() => {
		const profileId = getProfileId?.()?.trim() || undefined;
		return {
			queryKey: profileId ? ['scrapers', profileId] : ['scrapers'],
			queryFn: () => apiClient.getScrapers(profileId),
			staleTime: 30_000,
		};
	});
}

export function createBatchJobsQuery() {
	return createQuery(() => ({
		queryKey: ['batch-jobs'],
		queryFn: () => apiClient.listBatchJobs(),
		staleTime: 5_000,
		refetchInterval: (query) =>
			query.state.data?.jobs?.some((j) => j.status?.toLowerCase() === 'running') ? 5_000 : false,
	}));
}

export function createJobDetailQuery(jobId: string) {
	return createQuery(() => ({
		queryKey: ['job', jobId],
		queryFn: () => apiClient.getJob(jobId),
		staleTime: 5_000,
	}));
}

export function createJobOperationsQuery(jobId: string) {
	return createQuery(() => ({
		queryKey: ['job', jobId, 'operations'],
		queryFn: () => apiClient.getJobOperations(jobId),
		staleTime: 5_000,
	}));
}

export function createGenreReplacementsQuery(
	opts?: { limit?: number; offset?: number } | (() => { limit?: number; offset?: number }),
) {
	return createQuery(() => {
		const resolved = typeof opts === 'function' ? opts() : opts;
		const limit = resolved?.limit ?? 500;
		const offset = resolved?.offset ?? 0;
		return {
			queryKey: ['genre-replacements', limit, offset],
			queryFn: () => apiClient.listGenreReplacements(offset > 0 ? { limit, offset } : { limit }),
			staleTime: 30_000,
		};
	});
}

export function createIgnoredGenresQuery() {
	return createQuery(() => ({
		queryKey: ['genre-ignored'],
		queryFn: () => apiClient.listIgnoredGenres(),
		staleTime: 30_000,
	}));
}

export function createFavoriteGenresQuery() {
	return createQuery(() => ({
		queryKey: ['genre-favorites'],
		queryFn: () => apiClient.listFavoriteGenres(),
		staleTime: 30_000,
	}));
}

export function createWordReplacementsQuery(
	opts?: { limit?: number; offset?: number } | (() => { limit?: number; offset?: number }),
) {
	return createQuery(() => {
		const resolved = typeof opts === 'function' ? opts() : opts;
		const limit = resolved?.limit ?? 200;
		const offset = resolved?.offset ?? 0;
		return {
			queryKey: ['word-replacements', limit, offset],
			queryFn: () => apiClient.listWordReplacements(offset > 0 ? { limit, offset } : { limit }),
			staleTime: 30_000,
		};
	});
}

export function createApiTokensQuery() {
	return createQuery(() => ({
		queryKey: ['api-tokens'],
		queryFn: () => apiClient.listTokens(),
		staleTime: 30_000,
	}));
}

export function createBatchJobPollingQuery(jobId: string) {
	return createQuery(() => ({
		queryKey: ['batch-job-slim', jobId],
		queryFn: () => apiClient.getBatchJob(jobId),
		refetchInterval: (query) => {
			const status = query.state.data?.status;
			return isTerminalStatus(status) ? false : 2000;
		},
		refetchIntervalInBackground: true,
		staleTime: 0,
	}));
}

export function createVersionStatusQuery() {
	return createQuery(() => ({
		queryKey: ['version-status'],
		queryFn: () => apiClient.getVersionStatus(),
		staleTime: 5 * 60_000,
		refetchInterval: 10 * 60_000,
	}));
}
