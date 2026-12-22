import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { QueryClient } from '@tanstack/query-core';
import type {
	BatchJobResponse,
	FileResult,
	Movie,
	PosterCropResponse,
	PosterFromURLResponse,
} from '$lib/api/types';
import { deferred, makeBatchJob, makeFileResult, makeMovie as baseMovie } from '$lib/test-fixtures';
import type { PosterCropState, PosterPreviewOverride } from '../review-utils';
import { overlayFieldOverride } from './overlay-field-override';

type TestMutationOptions = {
	mutationFn: (variables: unknown) => Promise<unknown>;
	onSuccess?: (data: unknown, variables: unknown, context: unknown) => Promise<void> | void;
	onError?: (error: unknown, variables: unknown, context: unknown) => Promise<void> | void;
};

vi.mock('@tanstack/svelte-query', () => ({
	createMutation: (getOptions: () => TestMutationOptions) => {
		const options = getOptions();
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

type Deps = Parameters<typeof createReviewMutations>[0];

function makeDeps(overrides: Partial<Deps> = {}): Deps {
	const queryClient = new QueryClient();
	return {
		getJobId: () => 'job-a',
		getJob: () => null,
		setJob: vi.fn(),
		isCurrentOperation: () => true,
		getRouteGeneration: () => 1,
		skipJobSync: vi.fn(),
		clearEditStorage: vi.fn(),
		clearEditedMovies: vi.fn(),
		clearPosterPreviewOverrides: vi.fn(),
		getEditedMovies: () => new Map<string, Movie>(),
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
		updateBatchMovie: vi.fn(),
		updateBatchMoviePosterCrop: vi.fn(),
		batchExcludeMovies: vi.fn(),
		bulkRescrapeMovies: vi.fn(),
		getSelectedMovieIds: () => new Set<string>(),
		clearSelectedMovieIds: vi.fn(),
		deleteSelectedMovieId: vi.fn(),
		toastSuccess: vi.fn(),
		toastError: vi.fn(),
		...overrides,
	};
}

describe('review mutations route-change, conflict, bulk, and exclude', () => {
	beforeEach(() => sessionStorage.clear());

	it('invalidates and removes fulfilled job A overlays after navigating to job B', async () => {
		const queryClient = new QueryClient();
		const invalidateQueries = vi
			.spyOn(queryClient, 'invalidateQueries')
			.mockResolvedValue(undefined);
		const savedPath = '/media/a.mp4';
		const untouchedPath = '/media/a-untouched.mp4';
		const savedMovie = baseMovie({ id: 'saved', title: 'saved' });
		const untouchedMovie = baseMovie({ id: 'untouched', title: 'untouched' });
		const job = makeBatchJob({
			id: 'job-a',
			results: {
				[savedPath]: makeFileResult({
					result_id: 'result-a',
					file_path: savedPath,
					movie_id: 'saved',
					revision: 1,
					movie: savedMovie,
				}),
			},
		});
		let activeEditedMovies = new Map<string, Movie>([[savedPath, savedMovie]]);
		let routeIsCurrent = true;
		const patch = deferred<void>();
		const deps = makeDeps({
			getJob: () => job,
			isCurrentOperation: () => routeIsCurrent,
			getEditedMovies: () => activeEditedMovies,
			getQueryClient: () => queryClient,
			updateBatchMovie: vi.fn(() => patch.promise as never),
		});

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

		const save = createReviewMutations(deps).saveEditsMutation.mutateAsync({
			jobId: 'job-a',
			generation: 1,
		});
		expect(deps.updateBatchMovie).toHaveBeenCalledOnce();
		activeEditedMovies = new Map<string, Movie>([
			['/media/b.mp4', baseMovie({ id: 'job-b', title: 'job-b' })],
		]);
		routeIsCurrent = false;
		patch.resolve();
		await save;

		expect(invalidateQueries).toHaveBeenCalledWith({ queryKey: ['batch-job', 'job-a'] });
		expect(invalidateQueries).toHaveBeenCalledWith({ queryKey: ['batch-job-slim', 'job-a'] });
		expect(
			JSON.parse(sessionStorage.getItem('javinizer.review.editedMovies.job-a') ?? '{}'),
		).toEqual({ [untouchedPath]: untouchedMovie });
		expect(
			JSON.parse(sessionStorage.getItem('javinizer.review.posterPreviewOverrides.job-a') ?? '{}'),
		).toEqual({ [untouchedPath]: { url: 'keep-preview' } });
		expect(Array.from(activeEditedMovies.keys())).toEqual(['/media/b.mp4']);
		expect(deps.clearEditStorage).not.toHaveBeenCalled();
		expect(deps.clearPosterPreviewOverrides).not.toHaveBeenCalled();
		expect(deps.toastSuccess).not.toHaveBeenCalled();
		expect(deps.toastError).not.toHaveBeenCalled();
	});

	it('transmits cast generation and multipart revisions, surfacing conflicts without retry', async () => {
		const firstPath = '/media/a.mp4';
		const secondPath = '/media/a.part2.mp4';
		const firstMovie = baseMovie({ id: 'movie-1', title: 'Title', cast_version: 'cast-v7' });
		const latestMovie = { ...firstMovie, maker: 'User Maker', actresses: [{ id: 2 }] };
		const job = makeBatchJob({
			id: 'job-a',
			results: {
				[firstPath]: makeFileResult({
					result_id: 'result-a',
					file_path: firstPath,
					movie_id: 'movie-1',
					revision: 7,
					movie: firstMovie,
				}),
				[secondPath]: makeFileResult({
					result_id: 'result-b',
					file_path: secondPath,
					movie_id: 'movie-1',
					revision: 8,
					movie: latestMovie,
				}),
			},
		});
		const editedMovies = new Map<string, Movie>([
			[firstPath, firstMovie],
			[secondPath, latestMovie],
		]);
		const deps = makeDeps({
			getJob: () => job,
			getEditedMovies: () => editedMovies,
			getMovieResultsLength: () => 2,
			updateBatchMovie: vi.fn().mockRejectedValue(new Error('409 cast conflict')),
		});

		await createReviewMutations(deps).saveEditsMutation.mutateAsync({
			jobId: 'job-a',
			generation: 1,
		});
		expect(deps.updateBatchMovie).toHaveBeenCalledOnce();
		expect(deps.updateBatchMovie).toHaveBeenCalledWith(
			'job-a',
			'result-b',
			expect.objectContaining({ cast_version: 'cast-v7', maker: 'User Maker' }),
			{ 'result-a': 7, 'result-b': 8 },
		);
		expect(deps.toastError).toHaveBeenCalled();
		expect(editedMovies.has(secondPath)).toBe(true);
	});

	it.each([undefined, false, true])(
		'bulk request serializes only explicit evidence opt-in (%s)',
		async (enabled) => {
			const bulkRescrapeMovies = vi
				.fn()
				.mockResolvedValue({ results: [], succeeded: 0, failed: 0 });
			const deps = makeDeps({ isCurrentOperation: () => false, bulkRescrapeMovies });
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
			let current = makeBatchJob({
				id: 'job-a',
				results: {
					[file]: makeFileResult({
						result_id: 'r1',
						file_path: file,
						movie_id: 'EVIDENCE-001',
						revision: 1,
					}),
				},
			});
			const report = {
				outcome: 'evidence_available' as const,
				admitted_at: 'stored',
				snapshot_digest: 'A',
				observations: [],
			};
			const req = deferred<unknown>();
			const edited = new Map([
				[file, baseMovie({ id: 'EVIDENCE-001', poster_crop_source_full: true })],
			]);
			const deps = makeDeps({
				getJob: () => current,
				setJob: (j: BatchJobResponse) => {
					current = j;
				},
				getEditedMovies: () => edited,
				bulkRescrapeMovies: () => req.promise as never,
			});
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
			req.resolve({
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
		const [part1, part2, other] = [
			'/media/MOV-1-pt1.mp4',
			'/media/MOV-1-pt2.mp4',
			'/media/MOV-2.mp4',
		];
		const m1 = baseMovie({ id: 'MOV-1', title: 'MOV-1' });
		const m2 = baseMovie({ id: 'MOV-2', title: 'MOV-2' });
		const job = makeBatchJob({
			id: 'job-ex',
			results: {
				[part1]: makeFileResult({
					result_id: 'r1',
					file_path: part1,
					movie_id: 'MOV-1',
					movie: m1,
				}),
				[part2]: makeFileResult({
					result_id: 'r2',
					file_path: part2,
					movie_id: 'mov-1',
					movie: m1,
				}),
				[other]: makeFileResult({
					result_id: 'r3',
					file_path: other,
					movie_id: 'MOV-2',
					movie: m2,
				}),
			},
		});
		const editedMovies = new Map([
			[part1, m1],
			[part2, m1],
			[other, m2],
		]);
		const previews = new Map([
			[part1, { url: '/p1', version: 1 }],
			[part2, { url: '/p2', version: 1 }],
			[other, { url: '/p3', version: 1 }],
		]);
		sessionStorage.setItem(
			'javinizer.review.editedMovies.job-ex',
			JSON.stringify({ [part1]: m1, [other]: m2 }),
		);
		const deps = makeDeps({
			getJobId: () => 'job-ex',
			getJob: () => job,
			getEditedMovies: () => editedMovies,
			getPosterPreviewOverrides: () => previews,
			getQueryClient: () => queryClient,
			getMovieResultsLength: () => 2,
			excludeBatchMovie: vi.fn().mockResolvedValue({}),
		});
		await createReviewMutations(deps).excludeMovieMutation.mutateAsync({
			jobId: 'job-ex',
			resultId: 'r1',
			generation: 1,
		});
		expect([...editedMovies.keys()]).toEqual([other]);
		expect([...previews.keys()]).toEqual([other]);
		expect(
			JSON.parse(sessionStorage.getItem('javinizer.review.editedMovies.job-ex') ?? '{}'),
		).toEqual({ [other]: m2 });
	});
});

describe('poster URL and crop reconciliation', () => {
	const [targetPath, siblingPath, noMoviePath, unrelatedPath, orphanPath] = [
		'/media/movie.part1.mp4',
		'/media/movie.part2.mp4',
		'/media/movie.part3.mp4',
		'/media/unrelated.mp4',
		'/media/overlay-without-result.mp4',
	];
	const originalBounds = { x: 0.1, y: 0.2, width: 0.4, height: 0.6 };
	const echoedBounds = { x: 0.2, y: 0.1, width: 0.5, height: 0.7 };
	const crop = { x: 10, y: 20, width: 100, height: 150 };
	const identity = { revision: 4, fingerprint: 'poster-before' };
	const urlResponse: PosterFromURLResponse = {
		poster_url: 'https://new.example/poster.jpg',
		cropped_poster_url: '/temp/new-url-poster.jpg',
	};
	const cropResponse: PosterCropResponse = {
		cropped_poster_url: '/temp/new-crop-poster.jpg',
		should_crop_poster: false,
		poster_crop_bounds: echoedBounds,
		poster_crop_source_full: true,
		original_poster_url: '',
		original_cropped_poster_url: 'server-original-crop.jpg',
		original_should_crop_poster: null,
	};
	type MutationKind = 'URL' | 'crop';
	type RevisionEcho = Pick<PosterCropResponse, 'revision' | 'revisions'>;

	const posterMovie = (id: string, title = 'Server title'): Movie =>
		baseMovie({
			id,
			title,
			maker: 'Server maker',
			poster_url: 'https://old.example/poster.jpg',
			cropped_poster_url: '/temp/old-poster.jpg',
			should_crop_poster: true,
			poster_crop_bounds: originalBounds,
			poster_crop_source_full: true,
			original_poster_url: 'client-original.jpg',
			original_cropped_poster_url: 'client-original-crop.jpg',
			original_should_crop_poster: true,
		});

	const posterResult = (
		file_path: string,
		result_id: string,
		movie_id: string,
		revision: number,
	): FileResult =>
		makeFileResult({
			file_path,
			result_id,
			movie_id,
			revision,
			movie: posterMovie(movie_id),
			status: 'success',
			is_multi_part: true,
			part_number: revision,
			part_suffix: String(revision),
		});

	function setupPoster(kind: MutationKind, revisions: RevisionEcho = {}) {
		const initialJob = makeBatchJob({
			id: 'job-a',
			destination: '/organized',
			results: {
				[targetPath]: posterResult(targetPath, 'target', 'MOVIE-001', 1),
				[siblingPath]: posterResult(siblingPath, 'sibling', 'movie-001', 2),
				[noMoviePath]: {
					...posterResult(noMoviePath, 'without-movie', 'Movie-001', 3),
					movie: undefined,
				},
				[unrelatedPath]: posterResult(unrelatedPath, 'unrelated', 'OTHER-001', 4),
			},
		});
		let job: BatchJobResponse | null = initialJob;
		let currentResult: FileResult | undefined = initialJob.results[targetPath];
		let currentJobId = 'job-a';
		let generation = 3;
		const editedMovies = new Map([
			[targetPath, posterMovie('MOVIE-001', 'Unsaved target title')],
			[siblingPath, posterMovie('movie-001', 'Unsaved sibling title')],
			[noMoviePath, posterMovie('Movie-001', 'Overlay without a server movie')],
			[unrelatedPath, posterMovie('OTHER-001', 'Unsaved unrelated title')],
			[orphanPath, posterMovie('MOVIE-001', 'Orphan overlay')],
		]);
		const initialOverlays = new Map(editedMovies);
		const previews = new Map<string, PosterPreviewOverride>();
		const cropStates = new Map<string, PosterCropState>();
		const queryClient = new QueryClient();
		const invalidateQueries = vi
			.spyOn(queryClient, 'invalidateQueries')
			.mockResolvedValue(undefined);
		const response =
			kind === 'URL' ? { ...urlResponse, ...revisions } : { ...cropResponse, ...revisions };
		const deps = makeDeps({
			getJobId: () => currentJobId,
			getJob: () => job,
			setJob: vi.fn((updatedJob: BatchJobResponse) => {
				job = updatedJob;
			}),
			isCurrentOperation: vi.fn(
				(jobId: string, gen: number) => jobId === currentJobId && gen === generation,
			),
			getRouteGeneration: () => generation,
			getEditedMovies: () => editedMovies,
			getCurrentResult: () => currentResult,
			getPosterPreviewOverrides: () => previews,
			getPosterCropStates: () => cropStates,
			getCropMetrics: vi.fn(() => ({
				sourceWidth: 200,
				sourceHeight: 300,
				displayWidth: 200,
				displayHeight: 300,
				imageOffsetX: 0,
				imageOffsetY: 0,
			})),
			getCropBox: vi.fn(() => crop),
			getQueryClient: () => queryClient,
			getMovieResultsLength: () => 4,
			updateBatchMoviePosterFromURL: vi.fn().mockResolvedValue(response),
			updateBatchMoviePosterCrop: vi.fn().mockResolvedValue(response),
		});
		const mutations = createReviewMutations(deps);
		return {
			deps,
			initialJob,
			initialOverlays,
			editedMovies,
			previews,
			cropStates,
			invalidateQueries,
			getJob: () => job!,
			setJob: (v: BatchJobResponse | null) => {
				job = v;
			},
			setCurrentResult: (v: FileResult | undefined) => {
				currentResult = v;
			},
			navigate: (id: string, gen: number) => {
				currentJobId = id;
				generation = gen;
			},
			run: (resultId = 'target') =>
				kind === 'URL'
					? mutations.applyPosterFromUrlAsync(resultId, 'https://input.example/poster.jpg')
					: mutations.applyPosterCropAsync('job-a', resultId, crop, 1000, identity),
		};
	}

	describe.each<MutationKind>(['URL', 'crop'])('poster %s success reconciliation', (kind) => {
		beforeEach(() => vi.spyOn(Date, 'now').mockReturnValue(1234));
		afterEach(() => vi.restoreAllMocks());

		it('reconciles multipart rows & existing overlays immutably without creating unedited overlays', async () => {
			const h = setupPoster(kind);
			for (const r of Object.values(h.initialJob.results)) {
				if (r.movie) Object.freeze(r.movie);
				Object.freeze(r);
			}
			Object.freeze(h.initialJob.results);
			Object.freeze(h.initialJob);
			for (const m of h.initialOverlays.values()) Object.freeze(m);
			await h.run();
			const expectedCropUrl =
				kind === 'URL' ? urlResponse.cropped_poster_url : cropResponse.cropped_poster_url;
			expect(h.getJob()).not.toBe(h.initialJob);
			for (const p of [targetPath, siblingPath]) {
				expect(h.getJob().results[p].movie).toMatchObject({
					title: 'Server title',
					maker: 'Server maker',
					cropped_poster_url: expectedCropUrl,
					should_crop_poster: false,
				});
				expect(h.editedMovies.get(p)?.title).toBe(h.initialOverlays.get(p)?.title);
				expect(h.initialJob.results[p].movie?.poster_crop_bounds).toEqual(originalBounds);
			}
			expect(h.getJob().results[noMoviePath]).toBe(h.initialJob.results[noMoviePath]);
			expect(h.editedMovies.get(noMoviePath)?.cropped_poster_url).toBe(expectedCropUrl);
			for (const p of [unrelatedPath, orphanPath])
				expect(h.editedMovies.get(p)).toBe(h.initialOverlays.get(p));
			expect(h.getJob().results[unrelatedPath]).toBe(h.initialJob.results[unrelatedPath]);
			expect(h.editedMovies.size).toBe(5);
			expect(h.deps.skipJobSync).toHaveBeenCalledOnce();
			expect(h.deps.setJob).toHaveBeenCalledWith(h.getJob(), 'job-a', 3);

			const h2 = setupPoster(kind);
			h2.editedMovies.delete(siblingPath);
			await h2.run();
			expect(h2.editedMovies.has(siblingPath)).toBe(false);
			expect(h2.getJob().results[siblingPath].movie?.should_crop_poster).toBe(false);
		});

		it.each<{ name: string; echo: RevisionEcho; expected: number[] }>([
			{
				name: 'nonempty map wins over scalar',
				echo: { revision: 999, revisions: { target: 11, sibling: 12, 'without-movie': 13 } },
				expected: [11, 12, 13, 4],
			},
			{
				name: 'nonempty map absent target',
				echo: { revision: 999, revisions: { sibling: 12 } },
				expected: [1, 12, 3, 4],
			},
			{
				name: 'nonempty unknown-only map',
				echo: { revision: 999, revisions: { missing: 12 } },
				expected: [1, 2, 3, 4],
			},
			{
				name: 'map updates known and ignores unknown',
				echo: { revisions: { unrelated: 14, missing: 99 } },
				expected: [1, 2, 3, 14],
			},
			{
				name: 'empty map falls back to scalar',
				echo: { revision: 11, revisions: {} },
				expected: [11, 2, 3, 4],
			},
			{ name: 'missing map falls back to scalar', echo: { revision: 11 }, expected: [11, 2, 3, 4] },
			{ name: 'zero scalar is present', echo: { revision: 0 }, expected: [0, 2, 3, 4] },
			{ name: 'empty map without scalar', echo: { revisions: {} }, expected: [1, 2, 3, 4] },
			{ name: 'missing revisions preserve baselines', echo: {}, expected: [1, 2, 3, 4] },
		])('revision echo: $name', async ({ echo, expected }) => {
			const h = setupPoster(kind, echo);
			await h.run();
			expect(Object.values(h.getJob().results).map((r) => r.revision)).toEqual(expected);
			expect(Object.values(h.initialJob.results).map((r) => r.revision)).toEqual([1, 2, 3, 4]);
		});

		it.each(['missing', 'without-family'])('keeps poster state for %s target', async (resultId) => {
			const h = setupPoster(kind, { revision: 99 });
			if (resultId === 'without-family') {
				h.initialJob.results[targetPath].result_id = resultId;
				h.initialJob.results[targetPath].movie_id = '';
			}
			await h.run(resultId);
			for (const [p, r] of Object.entries(h.initialJob.results))
				expect(h.getJob().results[p].movie).toBe(r.movie);
			expect(h.editedMovies).toEqual(h.initialOverlays);
			expect(h.getJob().results[targetPath].revision).toBe(resultId === 'missing' ? 1 : 99);
		});

		it('updates previews/crop states for mutated family regardless of currentResult, and guards removed job / navigation', async () => {
			const h = setupPoster(kind);
			h.setCurrentResult(h.initialJob.results[unrelatedPath]);
			await h.run();
			const expectedPreview = {
				url: kind === 'URL' ? urlResponse.cropped_poster_url : cropResponse.cropped_poster_url,
				version: 1234,
			};
			expect(h.previews).toEqual(
				new Map([
					[targetPath, expectedPreview],
					[siblingPath, expectedPreview],
					[noMoviePath, expectedPreview],
				]),
			);
			expect(h.invalidateQueries.mock.calls).toEqual([
				[{ queryKey: ['batch-job', 'job-a'] }],
				[{ queryKey: ['batch-job-slim', 'job-a'] }],
				[{ queryKey: ['actresses'] }],
			]);
			if (kind === 'URL') {
				expect(h.deps.updateBatchMoviePosterFromURL).toHaveBeenCalledWith('job-a', 'target', {
					url: 'https://input.example/poster.jpg',
				});
				expect(h.cropStates.size).toBe(0);
			} else {
				expect(h.deps.updateBatchMoviePosterCrop).toHaveBeenCalledWith(
					'job-a',
					'target',
					crop,
					1000,
					identity,
				);
				const expectedCrop = { xRatio: 0.05, yRatio: 20 / 300, widthRatio: 0.5, heightRatio: 0.5 };
				expect(h.cropStates.get(targetPath)).toEqual(expectedCrop);
				expect(h.cropStates.get(siblingPath)).toEqual(expectedCrop);
				expect(h.cropStates.get(noMoviePath)).toEqual(expectedCrop);
				expect(h.deps.setShowPosterCropModal).toHaveBeenCalledWith(false);
				expect(h.deps.toastSuccess).toHaveBeenCalledOnce();
			}

			const hNoCurrent = setupPoster(kind);
			hNoCurrent.setCurrentResult(undefined);
			await hNoCurrent.run();
			expect(hNoCurrent.previews.size).toBe(3);
			expect(hNoCurrent.cropStates.size).toBe(kind === 'crop' ? 3 : 0);

			const hRemoved = setupPoster(kind);
			const p1 = hRemoved.run();
			hRemoved.setJob(null);
			await p1;
			expect(hRemoved.deps.setJob).not.toHaveBeenCalled();
			expect(hRemoved.invalidateQueries).toHaveBeenCalledTimes(3);

			for (const [jobId, gen] of [
				['job-b', 4],
				['job-a', 4],
			] as const) {
				const hNav = setupPoster(kind);
				const p2 = hNav.run();
				hNav.navigate(jobId, gen);
				await p2;
				expect(hNav.deps.setJob).not.toHaveBeenCalled();
				expect(hNav.previews.size).toBe(0);
				expect(hNav.invalidateQueries).not.toHaveBeenCalled();
			}
		});
	});

	it('applies URL null-geometry clearing, crop authoritative geometry, and legacy crop cleanup', async () => {
		const hUrl = setupPoster('URL');
		await hUrl.run();
		for (const m of [
			hUrl.getJob().results[targetPath].movie!,
			hUrl.editedMovies.get(siblingPath)!,
		]) {
			expect(m).toMatchObject({
				poster_url: urlResponse.poster_url,
				cropped_poster_url: urlResponse.cropped_poster_url,
				should_crop_poster: false,
				poster_crop_bounds: null,
				poster_crop_source_full: true,
				original_poster_url: 'client-original.jpg',
			});
			expect(JSON.parse(JSON.stringify(m))).toHaveProperty('poster_crop_bounds', null);
		}

		const hCrop = setupPoster('crop');
		await hCrop.run();
		for (const m of [
			hCrop.getJob().results[targetPath].movie!,
			hCrop.editedMovies.get(siblingPath)!,
		]) {
			expect(m).toMatchObject({
				poster_url: 'https://old.example/poster.jpg',
				poster_crop_bounds: echoedBounds,
				poster_crop_source_full: true,
				original_poster_url: '',
				original_cropped_poster_url: 'server-original-crop.jpg',
				original_should_crop_poster: null,
			});
		}

		for (const bounds of [null, undefined] as const) {
			const hLegacy = setupPoster('crop');
			vi.mocked(hLegacy.deps.updateBatchMoviePosterCrop).mockResolvedValue({
				cropped_poster_url: '/legacy-crop.jpg',
				should_crop_poster: false,
				...(bounds === null ? { poster_crop_bounds: null } : {}),
			} as never);
			await hLegacy.run();
			for (const m of [
				hLegacy.getJob().results[targetPath].movie!,
				hLegacy.editedMovies.get(siblingPath)!,
			]) {
				expect(m).not.toHaveProperty('poster_crop_bounds');
				expect(m).not.toHaveProperty('poster_crop_source_full');
				expect(m.original_poster_url).toBe('client-original.jpg');
				expect(m.cropped_poster_url).toBe('/legacy-crop.jpg');
			}
		}
	});
});

describe('overlayFieldOverride', () => {
	const movie = (overrides: Partial<Movie> = {}): Movie =>
		baseMovie({
			id: 'orig-id',
			code: 'orig-code',
			title: 'Orig Title',
			display_title: 'Orig Title',
			maker: 'Orig Maker',
			director: 'Orig Director',
			release_date: '2020-01-01',
			release_year: 2020,
			...overrides,
		});
	const bounds = { x: 0.1, y: 0.1, width: 0.4, height: 0.9 };

	it.each([
		[
			'title',
			{},
			{ title: 'New Title', display_title: 'New Title' },
			{ title: 'New Title', display_title: 'New Title' },
		],
		['content_id', { code: 'old-code' }, { code: 'new-code' }, { code: 'new-code' }],
		[
			'release_date',
			{ release_date: '2020-01-01', release_year: 2020 },
			{ release_date: '2023-06-15', release_year: 2023 },
			{ release_date: '2023-06-15', release_year: 2023 },
		],
		[
			'maker',
			{ maker: 'Orig Maker', director: 'Orig Director', poster_crop_bounds: bounds },
			{ maker: 'New Maker', director: 'Src Director' },
			{ maker: 'New Maker', director: 'Orig Director', poster_crop_bounds: bounds },
		],
		[
			'poster_url',
			{
				poster_url: 'https://old/p.jpg',
				cropped_poster_url: '/old.jpg',
				poster_crop_bounds: bounds,
				poster_crop_source_full: true,
			},
			{ poster_url: 'https://new/p.jpg', cropped_poster_url: '/new.jpg' },
			{
				poster_url: 'https://new/p.jpg',
				cropped_poster_url: '/new.jpg',
				poster_crop_bounds: null,
				poster_crop_source_full: false,
			},
		],
		[
			'should_crop_poster',
			{ poster_crop_bounds: bounds, poster_crop_source_full: true },
			{ should_crop_poster: true },
			{ should_crop_poster: true, poster_crop_bounds: null },
		],
		[
			'cover_url',
			{
				poster_url: 'https://cdn.example/explicit.jpg',
				poster_crop_bounds: bounds,
				poster_crop_source_full: true,
			},
			{ cover_url: 'https://cdn.example/new-cover.jpg' },
			{ cover_url: 'https://cdn.example/new-cover.jpg', poster_crop_bounds: bounds },
		],
		[
			'cover_url',
			{ poster_url: '', cropped_poster_url: '/old.jpg', poster_crop_bounds: bounds },
			{ cover_url: 'https://cdn.example/new-cover.jpg', cropped_poster_url: '/new.jpg' },
			{
				cover_url: 'https://cdn.example/new-cover.jpg',
				cropped_poster_url: '/new.jpg',
				poster_crop_bounds: null,
			},
		],
		[
			'actresses',
			{ actresses: [{ id: 1 }], credits: [{ actress_id: 1 } as never], cast_version: 'v1' },
			{ actresses: [{ id: 2 }], credits: [{ actress_id: 2 } as never], cast_version: 'v2' },
			{ actresses: [{ id: 2 }], credits: [{ actress_id: 2 }], cast_version: 'v2' },
		],
	])('overrides %s correctly', (field, targetPatch, srcPatch, expected) => {
		const target = movie(targetPatch);
		overlayFieldOverride(target, field, movie(srcPatch));
		expect(target).toMatchObject(expected);
	});
});
