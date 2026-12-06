import { beforeEach, describe, expect, it, vi } from 'vitest';
import { QueryClient } from '@tanstack/query-core';
import type { BatchJobResponse, FileResult, Movie } from '$lib/api/types';

type TestMutationOptions = {
	mutationFn: (variables: unknown) => Promise<unknown>;
	onSuccess?: (data: unknown, variables: unknown, context: unknown) => Promise<void> | void;
	onError?: (error: unknown, variables: unknown, context: unknown) => Promise<void> | void;
};

const mutationOptions: TestMutationOptions[] = [];

vi.mock('@tanstack/svelte-query', () => ({
	createMutation: (getOptions: () => TestMutationOptions) => {
		const options = getOptions();
		mutationOptions.push(options);
		return {
			mutate: vi.fn(),
			mutateAsync: async (variables: unknown) => {
				try {
					const data = await options.mutationFn(variables);
					await options.onSuccess?.(data, variables, undefined);
					return data;
				} catch (error) {
					await options.onError?.(error, variables, undefined);
					throw error;
				}
			},
			reset: vi.fn(),
			isPending: false,
		};
	},
}));

import { createReviewMutations } from './review-mutations.svelte';

function makeMovie(id: string): Movie {
	return { id, title: id } as Movie;
}

function makeJob(filePath: string, movie: Movie): BatchJobResponse {
	const result = {
		result_id: 'result-a',
		movie_id: movie.id,
		revision: 1,
		movie,
	} as unknown as FileResult;
	return {
		id: 'job-a',
		results: { [filePath]: result },
	} as unknown as BatchJobResponse;
}

describe('review mutations route-change reconciliation', () => {
	beforeEach(() => {
		mutationOptions.length = 0;
		sessionStorage.clear();
	});

	it('invalidates and removes fulfilled job A overlays after navigating to job B', async () => {
		const queryClient = new QueryClient();
		const invalidateQueries = vi
			.spyOn(queryClient, 'invalidateQueries')
			.mockResolvedValue(undefined);
		const savedPath = '/media/a.mp4';
		const untouchedPath = '/media/a-untouched.mp4';
		const savedMovie = makeMovie('saved');
		const untouchedMovie = makeMovie('untouched');
		const job = makeJob(savedPath, savedMovie);
		const jobAEditedMovies = new Map<string, Movie>([[savedPath, savedMovie]]);
		const jobBEditedMovies = new Map<string, Movie>([['/media/b.mp4', makeMovie('job-b')]]);
		let activeEditedMovies = jobAEditedMovies;
		let routeIsCurrent = true;
		let releasePatch!: () => void;
		const patch = new Promise<void>((resolve) => {
			releasePatch = resolve;
		});
		const updateBatchMovie = vi.fn(() => patch);
		const clearEditStorage = vi.fn();
		const clearPosterPreviewOverrides = vi.fn();
		const toastSuccess = vi.fn();
		const toastError = vi.fn();

		sessionStorage.setItem(
			'javinizer.review.editedMovies.job-a',
			JSON.stringify({ [savedPath]: savedMovie, [untouchedPath]: untouchedMovie }),
		);
		sessionStorage.setItem(
			'javinizer.review.posterPreviewOverrides.job-a',
			JSON.stringify({
				[savedPath]: { url: 'saved-preview' },
				[untouchedPath]: { url: 'keep-preview' },
			}),
		);

		const deps = {
			getJobId: () => 'job-a',
			getJob: () => job,
			setJob: vi.fn(),
			isCurrentOperation: () => routeIsCurrent,
			getRouteGeneration: () => 1,
			skipJobSync: vi.fn(),
			clearEditStorage,
			clearEditedMovies: vi.fn(),
			clearPosterPreviewOverrides,
			getEditedMovies: () => activeEditedMovies,
			getCurrentResult: () => undefined,
			getPosterPreviewOverrides: () => new Map(),
			getPosterCropStates: () => new Map(),
			getCropMetrics: () => null,
			getCropBox: () => null,
			getQueryClient: () => queryClient,
			getCurrentMovieIndex: () => 0,
			setCurrentMovieIndex: vi.fn(),
			getMovieResultsLength: () => 1,
			gotoJobs: vi.fn(),
			setShowPosterCropModal: vi.fn(),
			updateBatchMoviePosterFromURL: vi.fn(),
			getBatchMovieSources: vi.fn(),
			overrideBatchMovieField: vi.fn(),
			excludeBatchMovie: vi.fn(),
			updateBatchMovie,
			updateBatchMoviePosterCrop: vi.fn(),
			batchExcludeMovies: vi.fn(),
			bulkRescrapeMovies: vi.fn(),
			getSelectedMovieIds: () => new Set<string>(),
			clearSelectedMovieIds: vi.fn(),
			deleteSelectedMovieId: vi.fn(),
			toastSuccess,
			toastError,
		} as Parameters<typeof createReviewMutations>[0];
		const mutations = createReviewMutations(deps);

		const save = mutations.saveEditsMutation.mutateAsync({ jobId: 'job-a', generation: 1 });
		expect(updateBatchMovie).toHaveBeenCalledOnce();
		activeEditedMovies = jobBEditedMovies;
		routeIsCurrent = false;
		releasePatch();
		await save;

		expect(invalidateQueries).toHaveBeenCalledWith({ queryKey: ['batch-job', 'job-a'] });
		expect(invalidateQueries).toHaveBeenCalledWith({ queryKey: ['batch-job-slim', 'job-a'] });
		expect(
			JSON.parse(sessionStorage.getItem('javinizer.review.editedMovies.job-a') ?? '{}'),
		).toEqual({
			[untouchedPath]: untouchedMovie,
		});
		expect(
			JSON.parse(sessionStorage.getItem('javinizer.review.posterPreviewOverrides.job-a') ?? '{}'),
		).toEqual({
			[untouchedPath]: { url: 'keep-preview' },
		});
		expect(Array.from(activeEditedMovies.keys())).toEqual(['/media/b.mp4']);
		expect(clearEditStorage).not.toHaveBeenCalled();
		expect(clearPosterPreviewOverrides).not.toHaveBeenCalled();
		expect(toastSuccess).not.toHaveBeenCalled();
		expect(toastError).not.toHaveBeenCalled();
	});

	it('transmits cast generation and multipart revisions, then surfaces a conflict without retry', async () => {
		const queryClient = new QueryClient();
		const firstPath = '/media/a.mp4';
		const secondPath = '/media/a.part2.mp4';
		const firstMovie = { id: 'movie-1', title: 'Title', cast_version: 'cast-v7' } as Movie;
		const latestMovie = { ...firstMovie, maker: 'User Maker', actresses: [{ id: 2 }] };
		const job = {
			id: 'job-a',
			results: {
				[firstPath]: { result_id: 'result-a', movie_id: 'movie-1', revision: 7, movie: firstMovie },
				[secondPath]: {
					result_id: 'result-b',
					movie_id: 'movie-1',
					revision: 8,
					movie: latestMovie,
				},
			},
		} as unknown as BatchJobResponse;
		const editedMovies = new Map<string, Movie>([
			[firstPath, firstMovie],
			[secondPath, latestMovie],
		]);
		const updateBatchMovie = vi.fn().mockRejectedValue(new Error('409 cast conflict'));
		const toastError = vi.fn();
		const deps = {
			getJobId: () => 'job-a',
			getJob: () => job,
			setJob: vi.fn(),
			isCurrentOperation: () => true,
			getRouteGeneration: () => 1,
			skipJobSync: vi.fn(),
			clearEditStorage: vi.fn(),
			clearEditedMovies: vi.fn(),
			clearPosterPreviewOverrides: vi.fn(),
			getEditedMovies: () => editedMovies,
			getCurrentResult: () => undefined,
			getPosterPreviewOverrides: () => new Map(),
			getPosterCropStates: () => new Map(),
			getCropMetrics: () => null,
			getCropBox: () => null,
			getQueryClient: () => queryClient,
			getCurrentMovieIndex: () => 0,
			setCurrentMovieIndex: vi.fn(),
			getMovieResultsLength: () => 2,
			gotoJobs: vi.fn(),
			setShowPosterCropModal: vi.fn(),
			updateBatchMoviePosterFromURL: vi.fn(),
			getBatchMovieSources: vi.fn(),
			overrideBatchMovieField: vi.fn(),
			excludeBatchMovie: vi.fn(),
			updateBatchMovie,
			updateBatchMoviePosterCrop: vi.fn(),
			batchExcludeMovies: vi.fn(),
			bulkRescrapeMovies: vi.fn(),
			getSelectedMovieIds: () => new Set<string>(),
			clearSelectedMovieIds: vi.fn(),
			deleteSelectedMovieId: vi.fn(),
			toastSuccess: vi.fn(),
			toastError,
		} as Parameters<typeof createReviewMutations>[0];

		const mutations = createReviewMutations(deps);
		await mutations.saveEditsMutation.mutateAsync({ jobId: 'job-a', generation: 1 });

		expect(updateBatchMovie).toHaveBeenCalledOnce();
		expect(updateBatchMovie).toHaveBeenCalledWith(
			'job-a',
			'result-b',
			expect.objectContaining({ cast_version: 'cast-v7', maker: 'User Maker' }),
			{ 'result-a': 7, 'result-b': 8 },
		);
		expect(toastError).toHaveBeenCalled();
		expect(editedMovies.has(secondPath)).toBe(true);
	});
});

it.each([undefined, false, true])(
	'bulk request serializes only explicit evidence opt-in (%s)',
	async (enabled) => {
		const bulkRescrapeMovies = vi.fn().mockResolvedValue({ results: [], succeeded: 0, failed: 0 });
		const deps = {
			getQueryClient: () => new QueryClient(),
			getJobId: () => 'job-a',
			getRouteGeneration: () => 1,
			isCurrentOperation: () => false,
			bulkRescrapeMovies,
		} as unknown as Parameters<typeof createReviewMutations>[0];
		await createReviewMutations(deps).bulkRescrapeMutation.mutateAsync({
			jobId: 'job-a',
			generation: 1,
			movieIds: ['ABC-001'],
			selectedScrapers: ['r18dev'],
			showOfflineEvidence: enabled,
		});
		const request = bulkRescrapeMovies.mock.calls[0][1];
		if (enabled) expect(request.show_offline_evidence).toBe(true);
		else expect(request).not.toHaveProperty('show_offline_evidence');
	},
);
it.each([false, true])(
	'late bulk snapshot preserves newer evidence presence=%s and editor geometry',
	async (present) => {
		const file = '/media/a.mp4';
		let current = makeJob(file, makeMovie('EVIDENCE-001'));
		const report = { outcome: 'evidence_available', admitted_at: 'stored', snapshot_digest: 'A' };
		let deliver!: (value: unknown) => void;
		const response = new Promise((resolve) => {
			deliver = resolve;
		});
		const edited = new Map([
			[file, { ...makeMovie('EVIDENCE-001'), poster_crop_source_full: true }],
		]);
		const deps = {
			getQueryClient: () => new QueryClient(),
			getJobId: () => 'job-a',
			getRouteGeneration: () => 1,
			getJob: () => current,
			setJob: (job: BatchJobResponse) => {
				current = job;
			},
			isCurrentOperation: () => true,
			skipJobSync: vi.fn(),
			getEditedMovies: () => edited,
			toastSuccess: vi.fn(),
			toastError: vi.fn(),
			bulkRescrapeMovies: () => response,
		} as unknown as Parameters<typeof createReviewMutations>[0];
		const pending = createReviewMutations(deps).bulkRescrapeMutation.mutateAsync({
			jobId: 'job-a',
			generation: 1,
			movieIds: ['EVIDENCE-001'],
			selectedScrapers: ['r18dev'],
			showOfflineEvidence: true,
		});
		const returned = structuredClone(current);
		returned.results[file].revision = 2;
		returned.results[file].offline_evidence = present ? undefined : report;
		current = structuredClone(current);
		current.results[file].revision = 3;
		current.results[file].offline_evidence = present ? report : undefined;
		const latest = current.results[file];
		deliver({
			job: returned,
			results: [{ movie_id: 'EVIDENCE-001', status: 'success' }],
			succeeded: 1,
			failed: 0,
		});
		await pending;
		expect(current.results[file]).toBe(latest);
		expect(edited.get(file)?.poster_crop_source_full).toBe(true);
	},
);

it('clears dirty editedMovies, posterPreviewOverrides, and storage when excluding a movie', async () => {
	const queryClient = new QueryClient();
	vi.spyOn(queryClient, 'invalidateQueries').mockResolvedValue(undefined);
	const part1 = '/media/MOV-1-pt1.mp4';
	const part2 = '/media/MOV-1-pt2.mp4';
	const other = '/media/MOV-2.mp4';
	const job = {
		id: 'job-ex',
		results: {
			[part1]: { result_id: 'r1', movie_id: 'MOV-1', movie: makeMovie('MOV-1') },
			[part2]: { result_id: 'r2', movie_id: 'mov-1', movie: makeMovie('MOV-1') },
			[other]: { result_id: 'r3', movie_id: 'MOV-2', movie: makeMovie('MOV-2') },
		},
	} as unknown as BatchJobResponse;
	const editedMovies = new Map<string, Movie>([
		[part1, makeMovie('MOV-1')],
		[part2, makeMovie('MOV-1')],
		[other, makeMovie('MOV-2')],
	]);
	const previews = new Map([
		[part1, { url: '/p1', version: 1 }],
		[part2, { url: '/p2', version: 1 }],
		[other, { url: '/p3', version: 1 }],
	]);
	sessionStorage.setItem(
		'javinizer.review.editedMovies.job-ex',
		JSON.stringify({ [part1]: makeMovie('MOV-1'), [other]: makeMovie('MOV-2') }),
	);
	const deps = {
		getJobId: () => 'job-ex',
		getJob: () => job,
		setJob: vi.fn(),
		isCurrentOperation: () => true,
		getRouteGeneration: () => 1,
		skipJobSync: vi.fn(),
		clearEditStorage: vi.fn(),
		clearEditedMovies: vi.fn(),
		clearPosterPreviewOverrides: vi.fn(),
		getEditedMovies: () => editedMovies,
		getCurrentResult: () => undefined,
		getPosterPreviewOverrides: () => previews,
		getPosterCropStates: () => new Map(),
		getCropMetrics: () => null,
		getCropBox: () => null,
		getQueryClient: () => queryClient,
		getCurrentMovieIndex: () => 0,
		setCurrentMovieIndex: vi.fn(),
		getMovieResultsLength: () => 2,
		gotoJobs: vi.fn(),
		setShowPosterCropModal: vi.fn(),
		updateBatchMoviePosterFromURL: vi.fn(),
		getBatchMovieSources: vi.fn(),
		overrideBatchMovieField: vi.fn(),
		excludeBatchMovie: vi.fn().mockResolvedValue({}),
		updateBatchMovie: vi.fn(),
		updateBatchMoviePosterCrop: vi.fn(),
		batchExcludeMovies: vi.fn(),
		bulkRescrapeMovies: vi.fn(),
		getSelectedMovieIds: () => new Set<string>(),
		clearSelectedMovieIds: vi.fn(),
		deleteSelectedMovieId: vi.fn(),
		toastSuccess: vi.fn(),
		toastError: vi.fn(),
	} as Parameters<typeof createReviewMutations>[0];

	const mutations = createReviewMutations(deps);
	await mutations.excludeMovieMutation.mutateAsync({
		jobId: 'job-ex',
		resultId: 'r1',
		generation: 1,
	});

	expect(editedMovies.has(part1)).toBe(false);
	expect(editedMovies.has(part2)).toBe(false);
	expect(editedMovies.has(other)).toBe(true);
	expect(previews.has(part1)).toBe(false);
	expect(previews.has(part2)).toBe(false);
	expect(previews.has(other)).toBe(true);
	expect(
		JSON.parse(sessionStorage.getItem('javinizer.review.editedMovies.job-ex') ?? '{}'),
	).toEqual({ [other]: makeMovie('MOV-2') });
});
