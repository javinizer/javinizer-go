import { createMutation } from '@tanstack/svelte-query';
import type { QueryClient } from '@tanstack/svelte-query';
import type {
	BatchJobResponse,
	BatchExcludeRequest,
	BatchExcludeResponse,
	BulkRescrapeRequest,
	BulkRescrapeResponse,
	FieldOverrideResponse,
	FileResult,
	Movie,
	PosterCropResponse,
	PosterFromURLResponse,
	SourceResultsResponse,
} from '$lib/api/types';
import {
	normalizeCropBox,
	type PosterCropBox,
	type PosterCropState,
	type PosterPreviewOverride,
	type PosterCropMetrics,
} from '../review-utils';
import { overlayFieldOverride } from './overlay-field-override';
import {
	editedMoviesKey,
	persistStoredEditedMovies,
	posterPreviewOverridesKey,
	removeStoredOverlayPaths,
} from './review-overlay-storage.svelte';
import { reconcilePosterSuccess } from './poster-success-reconciliation';
import {
	applyCropEcho,
	clearCropGeometry,
	rescrapeClearedMovieKeys,
	siblingResultFilePaths,
} from './poster-crop-sync';
import { buildMovieToSave, rebaseOverlayOntoMovie } from './save-helpers';
import { acceptsResultSnapshot, reconcileJobSnapshot } from './reconcile-job-snapshot';
import * as m from '$lib/paraglide/messages';

interface ReviewMutationsDeps {
	getJobId: () => string;
	getJob: () => BatchJobResponse | null;
	setJob: (job: BatchJobResponse, expectedJobId?: string, expectedGeneration?: number) => void;
	isCurrentOperation?: (jobId: string, generation: number) => boolean;
	getRouteGeneration: () => number;
	skipJobSync: () => void;
	clearEditStorage: () => void;
	clearEditedMovies: () => void;
	clearPosterPreviewOverrides: () => void;
	getEditedMovies: () => Map<string, Movie>;
	getCurrentResult: () => FileResult | undefined;
	getPosterPreviewOverrides: () => Map<string, PosterPreviewOverride>;
	getPosterCropStates: () => Map<string, PosterCropState>;
	getCropMetrics: () => PosterCropMetrics | null;
	getCropBox: () => PosterCropBox | null;
	getQueryClient: () => QueryClient;
	onRefreshFailure?: (error: unknown) => void;
	onRefreshSuccess?: () => void;
	getCurrentMovieIndex: () => number;
	setCurrentMovieIndex: (index: number) => void;
	getMovieResultsLength: () => number;
	gotoJobs: () => void;
	setShowPosterCropModal: (show: boolean) => void;
	updateBatchMoviePosterFromURL: (
		jobId: string,
		resultId: string,
		body: { url: string },
	) => Promise<PosterFromURLResponse>;
	getBatchMovieSources: (jobId: string, resultId: string) => Promise<SourceResultsResponse>;
	overrideBatchMovieField: (
		jobId: string,
		resultId: string,
		body: { field: string; source: string },
	) => Promise<FieldOverrideResponse>;
	excludeBatchMovie: (jobId: string, resultId: string) => Promise<unknown>;
	updateBatchMovie: (
		jobId: string,
		resultId: string,
		movie: Movie,
		expectedResultRevision?: number | Record<string, number>,
	) => Promise<unknown>;
	updateBatchMoviePosterCrop: (
		jobId: string,
		resultId: string,
		crop: PosterCropBox,
		maxPosterHeight?: number,
		identity?: { revision: number; fingerprint: string },
	) => Promise<PosterCropResponse>;
	batchExcludeMovies: (
		jobId: string,
		request: BatchExcludeRequest,
	) => Promise<BatchExcludeResponse>;
	bulkRescrapeMovies: (
		jobId: string,
		request: BulkRescrapeRequest,
	) => Promise<BulkRescrapeResponse>;
	getSelectedMovieIds: () => Set<string>;
	clearSelectedMovieIds: () => void;
	deleteSelectedMovieId: (movieId: string) => void;
	toastSuccess: (message: string, duration?: number) => void;
	toastError: (message: string, duration?: number) => void;
}

type ScopedVars = { jobId: string; generation: number };

export function createReviewMutations(deps: ReviewMutationsDeps) {
	const queryClient = deps.getQueryClient();
	const isCurrentJob = (jobId: string, generation: number) =>
		deps.isCurrentOperation?.(jobId, generation) ?? true;

	const invalidateJobQueries = (jobId = deps.getJobId()) =>
		Promise.all([
			queryClient.invalidateQueries({ queryKey: ['batch-job', jobId] }),
			queryClient.invalidateQueries({ queryKey: ['batch-job-slim', jobId] }),
			queryClient.invalidateQueries({ queryKey: ['actresses'] }),
		]);

	const onScopedError = (format: (err: Error) => string) => (err: Error, variables: ScopedVars) => {
		if (isCurrentJob(variables.jobId, variables.generation)) deps.toastError(format(err));
	};

	function clearOverlaysForPaths(jobId: string, paths: string[]) {
		const editedMovies = deps.getEditedMovies();
		const previewOverrides = deps.getPosterPreviewOverrides();
		for (const filePath of paths) {
			editedMovies.delete(filePath);
			previewOverrides.delete(filePath);
		}
		removeStoredOverlayPaths(editedMoviesKey(jobId), paths);
		removeStoredOverlayPaths(posterPreviewOverridesKey(jobId), paths);
	}

	function applyReconciledPoster(
		job: BatchJobResponse | null,
		resultId: string,
		mutationJobId: string,
		generation: number,
		response: PosterFromURLResponse | PosterCropResponse,
		transform: (movie: Movie) => Movie,
	) {
		if (!job) return;
		const editedMovies = deps.getEditedMovies();
		const reconciled = reconcilePosterSuccess(job, editedMovies, resultId, response, transform);
		deps.skipJobSync();
		deps.setJob(reconciled.job, mutationJobId, generation);
		for (const [filePath, movie] of reconciled.editedMovieUpdates) {
			editedMovies.set(filePath, movie);
		}
	}

	const posterFromUrlMutation = createMutation<
		{ data: PosterFromURLResponse; mutationJobId: string; generation: number },
		Error,
		ScopedVars & { resultId: string; url: string }
	>(() => ({
		mutationFn: async ({ resultId, url, jobId: mutationJobId, generation }) => ({
			data: await deps.updateBatchMoviePosterFromURL(mutationJobId, resultId, { url }),
			mutationJobId,
			generation,
		}),
		onSuccess: ({ data, mutationJobId, generation }, { resultId }) => {
			if (!isCurrentJob(mutationJobId, generation)) return;
			const currentJob = deps.getJob();
			applyReconciledPoster(currentJob, resultId, mutationJobId, generation, data, (movie) =>
				clearCropGeometry({
					...movie,
					poster_url: data.poster_url,
					cropped_poster_url: data.cropped_poster_url,
					should_crop_poster: false,
				}),
			);
			const version = Date.now();
			const previewOverrides = deps.getPosterPreviewOverrides();
			for (const filePath of siblingResultFilePaths(currentJob?.results, resultId)) {
				previewOverrides.set(filePath, { url: data.cropped_poster_url, version });
			}
			void invalidateJobQueries(mutationJobId);
		},
		onError: onScopedError((err) => m.review_poster_from_screenshot_failed({ error: err.message })),
	}));

	function applyPosterFromUrl(resultId: string, url: string) {
		if (!deps.getJob() || posterFromUrlMutation.isPending) return;
		posterFromUrlMutation.mutate({
			resultId,
			url,
			jobId: deps.getJobId(),
			generation: deps.getRouteGeneration(),
		});
	}

	async function applyPosterFromUrlAsync(resultId: string, url: string) {
		if (!deps.getJob()) return;
		await posterFromUrlMutation.mutateAsync({
			resultId,
			url,
			jobId: deps.getJobId(),
			generation: deps.getRouteGeneration(),
		});
	}

	const excludeMovieMutation = createMutation<unknown, Error, ScopedVars & { resultId: string }>(
		() => ({
			mutationFn: ({ jobId, resultId }) => deps.excludeBatchMovie(jobId, resultId),
			onSuccess: async (_data, { resultId, jobId: mutationJobId, generation }) => {
				if (!isCurrentJob(mutationJobId, generation)) return;
				const job = deps.getJob();
				const excludedPaths = new Set<string>(siblingResultFilePaths(job?.results, resultId));
				for (const [filePath, r] of Object.entries(job?.results ?? {})) {
					const fr = r as FileResult;
					if (fr.result_id === resultId) {
						deps.deleteSelectedMovieId(fr.movie_id);
						excludedPaths.add(filePath);
						break;
					}
				}
				clearOverlaysForPaths(mutationJobId, Array.from(excludedPaths));
				deps.toastSuccess(m.review_movie_excluded());
				void invalidateJobQueries(mutationJobId);

				const postExcludeLength = deps.getMovieResultsLength() - 1;
				if (postExcludeLength <= 0) {
					await deps.gotoJobs();
					return;
				}
				if (deps.getCurrentMovieIndex() >= postExcludeLength) {
					deps.setCurrentMovieIndex(postExcludeLength - 1);
				}
			},
			onError: onScopedError((err) => m.review_exclude_movie_failed({ error: err.message })),
		}),
	);

	const saveEditsMutation = createMutation<
		ScopedVars & {
			rows: Array<{ key: string; status: string; paths: string[] }>;
			preSaveServer: Map<string, Movie | undefined>;
		},
		Error,
		ScopedVars
	>(() => ({
		mutationFn: async ({ jobId: mutationJobId, generation }) => {
			const job = deps.getJob();
			const latestByFamily = new Map<string, [string, Movie]>();
			const familyPathsByKey = new Map<string, string[]>();
			for (const [filePath, movie] of deps.getEditedMovies()) {
				const resultEntry = job?.results?.[filePath];
				if (!resultEntry?.result_id) continue;
				const movieId = resultEntry.movie_id ?? '';
				const key = movieId !== '' ? movieId.toLowerCase() : '__unpathed__' + filePath;
				latestByFamily.delete(key);
				latestByFamily.set(key, [filePath, movie]);
				familyPathsByKey.set(key, [...(familyPathsByKey.get(key) ?? []), filePath]);
			}
			const preSaveServer = new Map<string, Movie | undefined>();
			for (const fp of deps.getEditedMovies().keys()) {
				preSaveServer.set(fp, (job?.results?.[fp] as FileResult | undefined)?.movie);
			}
			const ops = Array.from(latestByFamily.entries());
			const savePromises = ops.map(([, [filePath, movie]]) => {
				const resultEntry = job?.results?.[filePath];
				if (!resultEntry?.result_id) return null;
				const partsRevisions: Record<string, number> = {};
				const targetMovieId = (resultEntry.movie_id ?? '').toLowerCase();
				for (const r0 of Object.values(job?.results ?? {})) {
					const r = r0 as FileResult;
					if (
						(r.movie_id ?? '').toLowerCase() === targetMovieId &&
						r.result_id &&
						typeof r.revision === 'number'
					) {
						partsRevisions[r.result_id] = r.revision;
					}
				}
				return deps.updateBatchMovie(
					mutationJobId,
					resultEntry.result_id,
					buildMovieToSave(movie),
					Object.keys(partsRevisions).length > 1 ? partsRevisions : resultEntry.revision,
				);
			});

			const settled = await Promise.allSettled(
				savePromises.filter((p): p is Promise<unknown> => p !== null),
			);
			return {
				jobId: mutationJobId,
				generation,
				rows: settled.map((s, i) => ({
					key: ops[i]?.[0] ?? '',
					status: s.status,
					paths: familyPathsByKey.get(ops[i]?.[0] ?? '') ?? [],
				})),
				preSaveServer,
			};
		},
		onSuccess: async ({ jobId: mutationJobId, generation, rows: ops0 = [], preSaveServer }) => {
			const failed = ops0.filter((r) => r.status === 'rejected');
			const succeeded = ops0.filter((r) => r.status === 'fulfilled');
			const qk = ['batch-job', mutationJobId];
			const before = queryClient.getQueryState(qk)?.dataUpdateCount ?? 0;
			let refreshSucceeded = true;
			let refreshFailure: unknown;
			try {
				await invalidateJobQueries(mutationJobId);
			} catch (error) {
				refreshSucceeded = false;
				refreshFailure = error;
			}
			if (!isCurrentJob(mutationJobId, generation)) {
				const succeededPaths = succeeded.flatMap((row) => row.paths);
				removeStoredOverlayPaths(editedMoviesKey(mutationJobId), succeededPaths);
				removeStoredOverlayPaths(posterPreviewOverridesKey(mutationJobId), succeededPaths);
				return;
			}
			const post = queryClient.getQueryState(qk);
			const refreshed =
				refreshSucceeded &&
				post?.status === 'success' &&
				post.fetchStatus === 'idle' &&
				post.dataUpdateCount > before;
			if (refreshed) deps.onRefreshSuccess?.();
			else
				deps.onRefreshFailure?.(
					refreshFailure ?? post?.error ?? new Error(m.review_refresh_error()),
				);

			if (succeeded.length > 0) {
				const editedMovies = deps.getEditedMovies();
				for (const ok of succeeded) {
					for (const fp of ok.paths) editedMovies.delete(fp);
				}
				if (failed.length === 0 && refreshed) deps.toastSuccess(m.review_changes_saved());
			}
			if (failed.length > 0) {
				deps.toastError(
					m.review_save_edits_failed({ error: `${failed.length} movie(s) rejected` }),
				);
				if (refreshed) {
					const freshJob = queryClient.getQueryData<BatchJobResponse>(qk);
					const editedMovies = deps.getEditedMovies();
					for (const bad of failed) {
						for (const fp of bad.paths) {
							const overlay = editedMovies.get(fp);
							const baseline = preSaveServer.get(fp);
							const freshMovie = (freshJob?.results?.[fp] as FileResult | undefined)?.movie;
							if (overlay && baseline && freshMovie) {
								editedMovies.set(fp, rebaseOverlayOntoMovie(baseline, overlay, freshMovie));
							}
						}
					}
				}
			}
			deps.clearPosterPreviewOverrides();
			if (failed.length > 0) {
				if (!persistStoredEditedMovies(mutationJobId, deps.getEditedMovies())) {
					deps.clearEditStorage();
				}
			} else if (refreshed) {
				deps.clearEditStorage();
			}
		},
		onError: onScopedError((err) => m.review_save_edits_failed({ error: err.message })),
	}));

	const posterCropMutation = createMutation<
		PosterCropResponse,
		Error,
		ScopedVars & {
			resultId: string;
			crop: PosterCropBox;
			maxPosterHeight?: number;
			identity?: { revision: number; fingerprint: string };
		}
	>(() => ({
		mutationFn: ({ jobId, resultId, crop, maxPosterHeight, identity }) =>
			deps.updateBatchMoviePosterCrop(jobId, resultId, crop, maxPosterHeight, identity),
		onSuccess: (response, { resultId, jobId: mutationJobId, generation }) => {
			if (!isCurrentJob(mutationJobId, generation)) return;
			const job = deps.getJob();
			applyReconciledPoster(job, resultId, mutationJobId, generation, response, (movie) =>
				applyCropEcho(movie, response),
			);
			const version = Date.now();
			const previewOverrides = deps.getPosterPreviewOverrides();
			const cropMetricsVal = deps.getCropMetrics();
			const cropBoxVal = deps.getCropBox();
			const normalizedCrop =
				cropMetricsVal && cropBoxVal ? normalizeCropBox(cropBoxVal, cropMetricsVal) : null;
			const cropStates = deps.getPosterCropStates();
			for (const filePath of siblingResultFilePaths(job?.results, resultId)) {
				previewOverrides.set(filePath, { url: response.cropped_poster_url, version });
				if (normalizedCrop) cropStates.set(filePath, normalizedCrop);
			}
			deps.toastSuccess(m.review_poster_crop_updated());
			deps.setShowPosterCropModal(false);
			void invalidateJobQueries(mutationJobId);
		},
		onError: onScopedError((err) => err.message || m.review_poster_crop_failed()),
	}));

	async function applyPosterCropAsync(
		jobId: string,
		resultId: string,
		crop: PosterCropBox,
		maxPosterHeight?: number,
		identity?: { revision: number; fingerprint: string },
	) {
		await posterCropMutation.mutateAsync({
			jobId,
			generation: deps.getRouteGeneration(),
			resultId,
			crop,
			maxPosterHeight,
			identity,
		});
	}

	const bulkExcludeMutation = createMutation<
		BatchExcludeResponse,
		Error,
		ScopedVars & { resultIds: string[] }
	>(() => ({
		mutationFn: ({ resultIds, jobId }) => deps.batchExcludeMovies(jobId, { result_ids: resultIds }),
		onSuccess: (data, { jobId: mutationJobId, generation }) => {
			if (!isCurrentJob(mutationJobId, generation)) return;
			const previousJob = deps.getJob();
			if (data.job) {
				deps.skipJobSync();
				deps.setJob(data.job, mutationJobId, generation);
			}
			const excludedMovieIds = new Set((data.excluded ?? []).map((id) => id.toLowerCase()));
			const excludedPaths = new Set<string>();
			for (const [filePath, isExcluded] of Object.entries(data.job?.excluded ?? {})) {
				if (isExcluded) excludedPaths.add(filePath);
			}
			for (const [filePath, result] of Object.entries(previousJob?.results ?? {})) {
				const fr = result as FileResult;
				if (fr.movie_id && excludedMovieIds.has(fr.movie_id.toLowerCase())) {
					excludedPaths.add(filePath);
				}
			}
			clearOverlaysForPaths(mutationJobId, Array.from(excludedPaths));
			deps.clearSelectedMovieIds();

			if (data.failed.length > 0)
				deps.toastError(m.review_exclude_failed_count({ count: data.failed.length }));
			else deps.toastSuccess(m.review_excluded_count({ count: data.excluded.length }));
			void invalidateJobQueries(mutationJobId);
		},
		onError: onScopedError((err) => m.review_exclude_movies_failed({ error: err.message })),
	}));

	const bulkRescrapeMutation = createMutation<
		BulkRescrapeResponse,
		Error,
		ScopedVars & {
			movieIds: string[];
			selectedScrapers: string[];
			showOfflineEvidence?: boolean;
			preset?: string;
			scalarStrategy?: string;
			arrayStrategy?: string;
		}
	>(() => ({
		mutationFn: ({
			jobId,
			movieIds,
			selectedScrapers,
			showOfflineEvidence,
			preset,
			scalarStrategy,
			arrayStrategy,
		}) =>
			deps.bulkRescrapeMovies(jobId, {
				movie_ids: movieIds,
				...(showOfflineEvidence ? { show_offline_evidence: true } : {}),
				selected_scrapers: selectedScrapers,
				preset: preset as BulkRescrapeRequest['preset'],
				scalar_strategy: scalarStrategy as BulkRescrapeRequest['scalar_strategy'],
				array_strategy: arrayStrategy as BulkRescrapeRequest['array_strategy'],
			}),
		onSuccess: (data, { jobId: mutationJobId, generation }) => {
			if (!isCurrentJob(mutationJobId, generation)) return;
			const previousJob = deps.getJob();
			if (data.job) {
				deps.skipJobSync();
				deps.setJob(reconcileJobSnapshot(previousJob, data.job)!, mutationJobId, generation);
			}
			const succeededIds = rescrapeClearedMovieKeys(data.results ?? []);
			const jobSnapshot = data.job ?? deps.getJob();
			if (jobSnapshot && succeededIds.size > 0) {
				const editedMovies = deps.getEditedMovies();
				for (const [filePath, result] of Object.entries(jobSnapshot.results ?? {})) {
					const fr = result as FileResult;
					if (!acceptsResultSnapshot(previousJob?.results[filePath], fr)) continue;
					if (!succeededIds.has((fr.movie_id ?? '').toLowerCase())) continue;
					const pending = editedMovies.get(filePath);
					if (pending && (pending.poster_crop_bounds != null || pending.poster_crop_source_full)) {
						editedMovies.set(filePath, clearCropGeometry(pending));
					}
				}
			}
			if (data.failed > 0) deps.toastError(m.review_rescrape_failed_count({ count: data.failed }));
			else deps.toastSuccess(m.review_rescraped_count({ count: data.succeeded }));
			void invalidateJobQueries(mutationJobId);
		},
		onError: onScopedError((err) => m.review_rescrape_movies_failed({ error: err.message })),
	}));

	const fieldOverrideMutation = createMutation<
		FieldOverrideResponse,
		Error,
		ScopedVars & { resultId: string; field: string; source: string }
	>(() => ({
		mutationFn: ({ jobId, resultId, field, source }) =>
			deps.overrideBatchMovieField(jobId, resultId, { field, source }),
		onSuccess: (data, { resultId, field, source, jobId: mutationJobId, generation }) => {
			if (!isCurrentJob(mutationJobId, generation)) return;
			const currentJob = deps.getJob();
			if (currentJob && data.movie) {
				const updatedJob: BatchJobResponse = { ...currentJob, results: { ...currentJob.results } };
				let targetFilePath: string | null = null;
				for (const [filePath, result] of Object.entries(updatedJob.results)) {
					const r = result as FileResult;
					if (r.result_id === resultId) {
						targetFilePath = filePath;
						updatedJob.results[filePath] = {
							...r,
							movie: data.movie,
							field_sources: data.field_sources ?? r.field_sources,
							actress_sources: data.actress_sources ?? r.actress_sources,
							...(data.revision !== undefined ? { revision: data.revision } : {}),
						};
						break;
					}
				}
				if (data.revisions && Object.keys(data.revisions).length > 0) {
					const resultToPath = new Map(
						Object.entries(updatedJob.results).map(
							([fp, r]) => [(r as FileResult).result_id, fp] as const,
						),
					);
					for (const [rid, revision] of Object.entries(data.revisions)) {
						const filePath = resultToPath.get(rid);
						if (filePath)
							updatedJob.results[filePath] = {
								...(updatedJob.results[filePath] as FileResult),
								revision,
							};
					}
				}
				deps.skipJobSync();
				deps.setJob(updatedJob, mutationJobId, generation);

				if (targetFilePath) {
					const editedMovies = deps.getEditedMovies();
					const movie = editedMovies.get(targetFilePath);
					if (movie && data.movie) {
						const merged: Movie = { ...movie };
						overlayFieldOverride(merged, field, data.movie);
						editedMovies.set(targetFilePath, merged);
					}
					const isPosterOverride =
						field === 'poster_url' || field === 'should_crop_poster' || field === 'cover_url';
					if (
						isPosterOverride &&
						(field !== 'cover_url' || !(movie?.poster_url ?? data.movie.poster_url))
					) {
						deps.getPosterPreviewOverrides().delete(targetFilePath);
					}
				}
			}
			deps.toastSuccess(m.review_field_replaced({ field, source }));
			void invalidateJobQueries(mutationJobId);
		},
		onError: onScopedError((err) => m.review_field_override_failed({ error: err.message })),
	}));

	async function applyFieldOverrideAsync(resultId: string, field: string, source: string) {
		if (!deps.getJob()) return;
		await fieldOverrideMutation.mutateAsync({
			jobId: deps.getJobId(),
			generation: deps.getRouteGeneration(),
			resultId,
			field,
			source,
		});
	}

	return {
		posterFromUrlMutation,
		applyPosterFromUrl,
		applyPosterFromUrlAsync,
		excludeMovieMutation,
		bulkExcludeMutation,
		bulkRescrapeMutation,
		saveEditsMutation,
		posterCropMutation,
		applyPosterCropAsync,
		fieldOverrideMutation,
		applyFieldOverrideAsync,
	};
}
