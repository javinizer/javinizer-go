import { onDestroy, onMount, untrack } from 'svelte';
import { SvelteMap } from 'svelte/reactivity';
import { browser } from '$app/environment';
import { beforeNavigate, goto } from '$app/navigation';
import { createQuery, useQueryClient } from '@tanstack/svelte-query';
import { apiClient } from '$lib/api/client';
import { getErrorMessage } from '$lib/utils';
import type {
	BatchJobResponse,
	FileResult,
	Movie,
	UpdateRequest,
	ScalarMergeStrategy,
	ArrayMergeStrategy,
	ReviewApplyOverrides,
} from '$lib/api/types';
import { toastStore } from '$lib/stores/toast';
import { confirmDialog } from '$lib/stores/dialog.svelte';
import { websocketStore } from '$lib/stores/websocket';
import {
	createOrganizeController,
	type ApplyRecoveryState,
	type FileStatus,
	type OrganizeOperation,
} from '../logic/organize-controller';
import { createReviewRescrapeStore } from './review-rescrape-store.svelte';
import {
	createReviewPosterCropStore,
	fetchPreparedCropAsset,
	revokeCropAssetURL,
} from './review-poster-crop-store.svelte';
import { createReviewCollisionsStore } from './review-collisions-store.svelte';
import { createReviewSelectionModel } from './review-selection.svelte';
import { nextOrganizeProgress } from '$lib/utils/job-progress';
import { createReviewMutations } from './review-mutations.svelte';
import { buildMovieOverride } from './save-helpers';
import { reconcileJobSnapshot } from './reconcile-job-snapshot';
import { getReviewDetailTimeoutMs } from '../review-config';
import { deriveReviewLoadPhase, validateReviewJobResponse } from './review-load-state';
import {
	buildReviewApplyOverrides,
	formatReviewLoadError,
	getApplyEligibleFilePaths,
	hydrateReviewApplyControls,
	isApplyInProgress,
	isCreditBlockedResult,
	shouldClearUnstartedApplyRecovery,
	shouldHydrateReviewApplyControls,
	withCustomReviewMergeStrategy,
	type ReviewApplyControlState,
	type ReviewMergePreset,
} from './review-apply-controls';
import { collectFailedApplyPaths, createApplyRecoveryStore } from './review-apply-recovery';
import { createReviewProfileStore } from './review-profile-store.svelte';
import { createReviewCreditSync } from './review-credit-sync.svelte';
import { createReviewMediaActions } from './review-media-actions.svelte';
import { createReviewOverlayStorage } from './review-overlay-storage.svelte';
import { createReviewViewPrefs } from './review-view-prefs.svelte';
import * as m from '$lib/paraglide/messages';

export {
	buildReviewApplyOverrides,
	hydrateReviewApplyControls,
	isApplyInProgress,
	isCreditBlockedResult,
	shouldClearUnstartedApplyRecovery,
	shouldHydrateReviewApplyControls,
	withCustomReviewMergeStrategy,
	type ReviewApplyControlState,
	type ReviewMergePreset,
};

interface MovieGroup {
	movieId: string;
	results: FileResult[];
	primaryResult: FileResult;
}

export function createReviewState(
	getJobId: () => string,
	returnToJobSource: () => boolean = () => false,
) {
	const teardownJobId = getJobId();
	const jobId = $derived(getJobId());
	let routeGeneration = 0;
	let disposed = false;
	let returnNavigationEpoch = 0;
	let leavingReview = false;
	beforeNavigate((navigation) => {
		if (!navigation.to || navigation.to.url.pathname !== navigation.from?.url.pathname) {
			returnNavigationEpoch += 1;
			leavingReview = true;
		}
	});
	let operationScope: { jobId: string; generation: number } | null = null;
	const activeJobId = () => operationScope?.jobId ?? jobId;
	const activeGeneration = () => operationScope?.generation ?? routeGeneration;
	const isCurrentOperation = (candidateJobId: string, candidateGeneration: number) =>
		candidateJobId === jobId && candidateGeneration === routeGeneration;
	const setJobIfCurrent = (
		nextJob: BatchJobResponse,
		expectedJobId = nextJob.id,
		expectedGeneration = routeGeneration,
	) => {
		if (expectedJobId === jobId && expectedGeneration === routeGeneration && nextJob.id === jobId) {
			acceptJobSnapshot(nextJob);
		}
	};
	const toastSuccess = (message: string, duration?: number) =>
		toastStore.success(message, duration);
	const toastError = (message: string, duration?: number) => toastStore.error(message, duration);

	async function runForJob<T>(targetJobId: string, operation: () => Promise<T>): Promise<T> {
		const previous = operationScope;
		operationScope = { jobId: targetJobId, generation: routeGeneration };
		try {
			return await operation();
		} finally {
			operationScope = previous;
		}
	}

	const applyRecoveryStore = createApplyRecoveryStore({
		isBrowser: () => browser,
		getJob: () => job,
	});
	let currentApplyRecovery: ApplyRecoveryState | null = null;
	const readApplyRecovery = (targetJobId: string) => applyRecoveryStore.read(targetJobId);
	const writeApplyRecovery = (recovery: ApplyRecoveryState) => applyRecoveryStore.write(recovery);
	const clearApplyRecovery = (targetJobId: string) => applyRecoveryStore.clear(targetJobId);
	const writeOwnedApplyRecovery = (recovery: ApplyRecoveryState) =>
		applyRecoveryStore.writeOwned(recovery);

	const queryClient = useQueryClient();

	function cancelJobDetailQuery(targetJobId: string): void {
		const queryKey = ['batch-job', targetJobId] as const;
		void queryClient.cancelQueries({ queryKey, exact: true });
		const cachedQuery = queryClient.getQueryCache().find({ queryKey, exact: true });
		if (cachedQuery && cachedQuery.state.data === undefined) {
			queryClient.removeQueries({ queryKey, exact: true });
		}
	}

	const jobQuery = createQuery(() => ({
		queryKey: ['batch-job', jobId],
		queryFn: async ({ signal }: { signal: AbortSignal }) =>
			validateReviewJobResponse(
				await apiClient.getBatchJob(jobId, true, {
					signal,
					timeoutMs: getReviewDetailTimeoutMs(),
				}),
				jobId,
			),
		placeholderData: (prev) => (prev?.id === jobId ? prev : undefined),
		retry: false,
	}));

	let job = $state<BatchJobResponse | null>(null);
	let skipJobSync = false;

	$effect(() => {
		const data = jobQuery.data;
		const isPending = jobQuery.isPending;
		const isPlaceholder = jobQuery.isPlaceholderData;
		untrack(() => {
			if (skipJobSync) {
				skipJobSync = false;
				return;
			}
			if (data?.id === jobId) {
				acceptJobSnapshot(JSON.parse(JSON.stringify(data)));
			} else if (isPending && !isPlaceholder) {
				acceptJobSnapshot(null);
			}
		});
	});

	const hasUsableJob = $derived(job?.id === jobId);
	const currentLoadError = $derived(formatReviewLoadError(jobQuery.error, m.review_load_error()));
	const loadPhase = $derived(
		deriveReviewLoadPhase({
			hasUsableJob,
			isPending: jobQuery.isPending,
			isFetching: jobQuery.isFetching,
			hasError: currentLoadError !== null,
		}),
	);
	const loading = $derived(loadPhase === 'loading');
	const error = $derived(loadPhase === 'error' ? currentLoadError : null);
	const refreshLoadError = $derived(
		formatReviewLoadError(jobQuery.error, m.review_refresh_error()),
	);
	let recoveryStorageError = $state<string | null>(null);

	let currentMovieIndex = $state(0);
	let organizing = $state(false);
	let pendingMovieSave = $state<symbol | null>(null);
	let destinationPath = $state('');
	let organizeOperation = $state<OrganizeOperation>('move');
	let showDestinationBrowser = $state(false);
	let tempDestinationPath = $state('');
	let showTrailerModal = $state(false);
	const isUpdateMode = $derived(job?.update ?? false);
	const posterCropStatesStorageKey = $derived(`javinizer.review.posterCropStates.${jobId}`);

	let organizeProgress = $state(0);
	let organizeStatus = $state<'idle' | 'organizing' | 'completed' | 'failed'>('idle');
	const fileStatuses = new SvelteMap<string, FileStatus>();
	let expectedOrganizeFilePaths = $state<string[]>([]);

	let showAllSidebarScreenshots = $state(false);
	let showFullSourcePath = $state(false);
	let showImagePanelContent = $state(true);
	let showAllPreviewScreenshots = $state(false);
	let showSourceViewerModal = $state(false);
	let showOutputPreviewModal = $state(false);
	let showImageManagerModal = $state(false);

	let forceOverwrite = $state(false);
	let preserveNfo = $state(false);
	let skipNfo = $state(false);
	let skipDownload = $state(false);
	let overwriteExistingMedia = $state(false);
	let applyScalarStrategy = $state<ScalarMergeStrategy>('prefer-nfo');
	let applyArrayStrategy = $state<ArrayMergeStrategy>('merge');
	let applyPreset = $state<'conservative' | 'gap-fill' | 'aggressive' | undefined>(undefined);
	let hydratedApplyPlanJobId: string | null = null;
	let activeApplyJobId: string | null = null;
	const applyInvalid = $derived(
		(isUpdateMode || getEffectiveOperationMode() === 'metadata-artwork') && skipNfo && skipDownload,
	);

	const profileStore = createReviewProfileStore({
		getJobId: () => jobId,
		getRouteGeneration: () => routeGeneration,
		getJob: () => job,
		getOrganizing: () => organizing,
		getDestinationPath: () => destinationPath,
		setDestinationPath: (nextPath) => {
			destinationPath = nextPath;
		},
		acceptJobSnapshot: (nextJob) => acceptJobSnapshot(nextJob),
		invalidateCollisions: (opts) => collisions.invalidate(opts),
		queryClient,
	});

	const showCoverPanel = $derived(profileStore.config?.output?.download_cover ?? true);
	const showPosterPanel = $derived(profileStore.config?.output?.download_poster ?? true);
	const showTrailerPanel = $derived(profileStore.config?.output?.download_trailer ?? true);
	const showScreenshotsPanel = $derived(profileStore.config?.output?.download_extrafanart ?? true);

	const viewPrefs = createReviewViewPrefs();
	const overlayStorage = createReviewOverlayStorage({
		getJobId: () => jobId,
		getCurrentResult: () => currentResult,
	});
	const { editedMovies, posterPreviewOverrides } = overlayStorage;

	function failedApplyPaths(recovery?: ApplyRecoveryState | null) {
		return collectFailedApplyPaths({
			job,
			fileStatuses,
			recovery,
			currentCommittedWarning: creditSync.currentCommittedWarning,
		});
	}

	const collisions = createReviewCollisionsStore({
		getBrowser: () => browser,
		getJobId: () => jobId,
		getJob: () => job,
		getConfig: () => profileStore.config,
		getCanOrganize: () => canOrganize,
		getEditedMoviesSize: () => editedMovies.size,
		getIsUpdateMode: () => isUpdateMode,
		getOrganizing: () => organizing,
		getDestinationPath: () => destinationPath,
		getOrganizeOperation: () => organizeOperation,
		getEffectiveOperationMode,
		getRetryOptions: () =>
			organizeController.retryOptions ??
			(organizeController.hasApplyContext ? null : readApplyRecovery(jobId)),
		getFailedApplyPaths: failedApplyPaths,
		buildReviewOverrides,
	});

	function setOrganizing(next: boolean) {
		if (next && !organizing) {
			collisions.invalidate();
		}
		organizing = next;
	}

	$effect(() => {
		const currentJobId = jobId;
		if (activeApplyJobId === currentJobId) return;
		untrack(() => {
			acceptJobSnapshot(null);
			destinationPath = '';
			forceOverwrite = false;
			preserveNfo = false;
			skipNfo = false;
			skipDownload = false;
			overwriteExistingMedia = false;
			applyPreset = undefined;
			applyScalarStrategy = 'prefer-nfo';
			applyArrayStrategy = 'merge';
			hydratedApplyPlanJobId = null;
			activeApplyJobId = currentJobId;
		});
	});

	$effect(() => {
		const jobData = jobQuery.data;
		if (!jobData || !shouldHydrateReviewApplyControls(hydratedApplyPlanJobId, jobData, jobId))
			return;
		untrack(() => {
			const controls = hydrateReviewApplyControls(jobData);
			destinationPath = controls.destinationPath;
			forceOverwrite = controls.forceOverwrite;
			preserveNfo = controls.preserveNfo;
			skipNfo = controls.skipNfo;
			skipDownload = controls.skipDownload;
			overwriteExistingMedia = controls.overwriteExistingMedia;
			applyPreset = controls.applyPreset;
			applyScalarStrategy = controls.applyScalarStrategy;
			applyArrayStrategy = controls.applyArrayStrategy;
			hydratedApplyPlanJobId = jobData.id;
		});
	});

	const movieGroups = $derived<MovieGroup[]>(
		job
			? (() => {
					const excluded = (job as BatchJobResponse).excluded || {};
					const allResults = (
						Object.values((job as BatchJobResponse).results) as FileResult[]
					).filter((r) => {
						if ((r.status !== 'completed' && !isCreditBlockedResult(r)) || !r.movie) {
							return false;
						}
						if (excluded[r.file_path]) {
							return false;
						}
						return true;
					});

					const grouped = new Map<string, FileResult[]>();
					for (const result of allResults) {
						const movieId = result.movie_id;
						if (!grouped.has(movieId)) {
							grouped.set(movieId, []);
						}
						grouped.get(movieId)!.push(result);
					}

					return Array.from(grouped.entries()).map(([movieId, results]) => ({
						movieId,
						results,
						primaryResult: results[0],
					}));
				})()
			: [],
	);

	const failedResults = $derived<FileResult[]>(
		job
			? (Object.values((job as BatchJobResponse).results) as FileResult[]).filter(
					(r) =>
						r.status === 'failed' &&
						!r.recovery_warning &&
						!isCreditBlockedResult(r) &&
						!((job as BatchJobResponse).excluded ?? {})[r.file_path],
				)
			: [],
	);

	const creditBlockedResults = $derived(
		Object.values(job?.results ?? {}).filter(
			(result) =>
				!result.recovery_warning &&
				isCreditBlockedResult(result) &&
				!job?.excluded?.[result.file_path],
		),
	);
	const recoveredCreditStatuses = $derived(
		new Map<string, FileStatus>(
			creditBlockedResults.map((result) => [
				result.file_path,
				{ status: 'failed', error: result.error, error_code: result.error_code },
			]),
		),
	);

	const recoveredApplyStatuses = $derived.by(() => {
		const results = Object.values(job?.results ?? {}).filter(
			(result) => !job?.excluded?.[result.file_path],
		);
		if (!results.some((result) => result.recovery_warning)) {
			return recoveredCreditStatuses;
		}
		return new Map<string, FileStatus>(
			results.flatMap((result): [string, FileStatus][] => {
				if (result.recovery_warning)
					return [
						[result.file_path, { status: 'success', recovery_warning: result.recovery_warning }],
					];
				if (result.status === 'failed')
					return [
						[
							result.file_path,
							{
								status: 'failed',
								error: result.error,
								error_code: result.error_code,
							},
						],
					];
				if (result.status !== 'completed') return [];
				return [
					[
						result.file_path,
						{
							status:
								result.video_outcome === 'skipped'
									? 'skipped'
									: result.video_outcome === 'replaced'
										? 'replaced'
										: 'success',
							...(result.recovery_warning ? { recovery_warning: result.recovery_warning } : {}),
						},
					],
				];
			}),
		);
	});

	const creditSync = createReviewCreditSync({
		getJobId: () => jobId,
		getRouteGeneration: () => routeGeneration,
		isDisposed: () => disposed,
		getJob: () => job,
		getMovieGroups: () => movieGroups,
		getFileStatuses: () => fileStatuses,
		getRecoveredCreditStatuses: () => recoveredCreditStatuses,
		getExpectedOrganizeFilePaths: () => expectedOrganizeFilePaths,
		getAcceptedApplyGeneration: () => organizeController.retryOptions?.acceptedApplyGeneration,
		getOrganizing: () => organizing,
		hasPendingMovieSave: () => pendingMovieSave !== null,
		getEditedMovies: () => editedMovies,
		refetchJob: () => jobQuery.refetch({ cancelRefetch: true }),
		onAcceptRefreshedJob: (nextJob) => {
			skipJobSync = true;
			acceptJobSnapshot(nextJob);
		},
		onSelectMovieForGuidance: (movieIndex) => {
			currentMovieIndex = movieIndex;
			viewPrefs.viewMode = 'detail';
		},
	});

	const refreshError = $derived(
		creditSync.collisionRefreshError ??
			recoveryStorageError ??
			creditSync.creditMutationError ??
			(loadPhase === 'refresh-error' ? refreshLoadError : null),
	);

	const selection = createReviewSelectionModel({
		getMovieGroups: () => movieGroups,
		getEffectiveMovie: overlayStorage.getEffectiveMovie,
		getCompletenessConfig: () => profileStore.completenessConfig,
	});
	const { selectedMovieIds } = selection;
	const filteredMovieGroups = $derived(selection.filteredMovieGroups);
	const movieResults = $derived<FileResult[]>(movieGroups.map((g) => g.primaryResult));

	let previousMovieGroups: MovieGroup[] = [];
	let previousMovieIndex = 0;
	let previousSelectionJobId: string | null = null;
	$effect(() => {
		const groups = movieGroups;
		const index = currentMovieIndex;
		const selectionJobId = jobId;
		untrack(() => {
			const priorSelection = previousMovieGroups[previousMovieIndex]?.movieId;
			const retainedIndex =
				previousSelectionJobId === selectionJobId && index === previousMovieIndex
					? groups.findIndex((group) => group.movieId === priorSelection)
					: -1;
			currentMovieIndex =
				retainedIndex >= 0 ? retainedIndex : Math.max(0, Math.min(index, groups.length - 1));
			previousMovieGroups = groups;
			previousMovieIndex = currentMovieIndex;
			previousSelectionJobId = selectionJobId;
		});
	});

	const currentMovieGroup = $derived<MovieGroup | undefined>(movieGroups[currentMovieIndex]);
	const currentResult = $derived<FileResult | undefined>(currentMovieGroup?.primaryResult);
	const currentMovie = $derived<Movie | null>(
		currentResult && currentResult.movie
			? editedMovies.get(currentResult.file_path) || currentResult.movie
			: null,
	);

	const displayPosterUrl = $derived<string | undefined>(
		(() => {
			if (!currentMovie || !currentResult) return undefined;
			return overlayStorage.resolvePosterUrl(currentMovie, currentResult.file_path);
		})(),
	);

	const editedMovieKey = $derived.by(() => {
		const fp = currentResult?.file_path;
		if (!fp || !editedMovies.has(fp)) return '';
		return JSON.stringify(editedMovies.get(fp));
	});

	function getEffectiveOperationMode(): string {
		const planned = job?.apply_plan?.video_operation;
		if (planned === 'organize') return 'organize';
		if (planned === 'rename-in-place') return 'in-place';
		if (planned === 'rename-file') return 'in-place-norenamefolder';
		if (planned === 'leave-in-place' || planned === 'metadata-artwork') return 'metadata-artwork';
		const cfg = profileStore.config;
		const configured = job?.operation_mode_override || cfg?.output?.operation_mode || 'organize';
		if (configured === 'organize') {
			const srcDir = currentResult?.file_path
				? currentResult.file_path.substring(
						0,
						currentResult.file_path.replace(/\\/g, '/').lastIndexOf('/'),
					)
				: '';
			const destMatchesSrc =
				destinationPath.trim() !== '' && destinationPath.trim() === srcDir.trim();
			const noFolderFormat = !cfg?.output?.folder_format;
			const noSubfolderFormat =
				!cfg?.output?.subfolder_format || cfg.output.subfolder_format.length === 0;
			if (destMatchesSrc && noFolderFormat && noSubfolderFormat) {
				return 'in-place-norenamefolder';
			}
		}
		return configured;
	}

	function getCanOrganize(): boolean {
		if (isUpdateMode) return false;
		if (!profileStore.config) return false;
		const mode = getEffectiveOperationMode();
		return (
			mode === 'organize' ||
			mode === 'in-place' ||
			mode === 'in-place-norenamefolder' ||
			mode === 'metadata-artwork'
		);
	}

	const canOrganize = $derived(getCanOrganize());
	const canPreviewOutput = $derived(canOrganize || !!job?.apply_plan);

	const previewEnabled = $derived.by(() => {
		if (!currentMovie) return false;
		if (organizeStatus === 'organizing') return false;
		const operationMode = getEffectiveOperationMode();
		const needsDestination = operationMode === 'organize';
		return needsDestination ? destinationPath.trim() !== '' : true;
	});

	const previewQuery = createQuery(() => {
		const operationMode = getEffectiveOperationMode();
		return {
			queryKey: [
				'organize-preview',
				jobId,
				job?.profile_id ?? '',
				currentResult?.result_id,
				currentMovie?.id,
				operationMode,
				destinationPath,
				organizeOperation,
				skipNfo,
				skipDownload,
				overwriteExistingMedia,
				forceOverwrite,
				preserveNfo,
				applyPreset,
				applyScalarStrategy,
				applyArrayStrategy,
				editedMovieKey,
			],
			queryFn: () => {
				const copyOnly = organizeOperation !== 'move';
				const linkMode =
					organizeOperation === 'hardlink'
						? 'hard'
						: organizeOperation === 'softlink'
							? 'soft'
							: undefined;

				const fp = currentResult?.file_path ?? '';
				const isEdited = editedMovies.has(fp);
				let movieOverride: Movie | undefined;
				if (isEdited) {
					movieOverride = buildMovieOverride(editedMovies.get(fp));
				}

				return apiClient.previewOrganize(jobId, currentResult!.result_id, {
					destination: destinationPath,
					copy_only: copyOnly,
					link_mode: linkMode,
					operation_mode: operationMode as
						| 'organize'
						| 'in-place'
						| 'in-place-norenamefolder'
						| 'metadata-artwork'
						| 'preview',
					skip_nfo: skipNfo,
					skip_download: skipDownload,
					overrides: buildReviewOverrides(),
					movie: movieOverride,
				});
			},
			enabled: previewEnabled,
			staleTime: 300,
		};
	});

	const preview = $derived(previewQuery.data ?? null);
	const previewNeedsDestination = $derived(
		!!currentMovie && getEffectiveOperationMode() === 'organize' && !destinationPath.trim(),
	);

	const mutations = createReviewMutations({
		getJobId: activeJobId,
		isCurrentOperation,
		getRouteGeneration: () => activeGeneration(),
		getJob: () => job,
		setJob: setJobIfCurrent,
		skipJobSync: () => {
			skipJobSync = true;
		},
		getEditedMovies: () => editedMovies,
		getCurrentResult: () => currentResult,
		getPosterPreviewOverrides: () => posterPreviewOverrides,
		getPosterCropStates: () => posterCropController.posterCropStates,
		getCropMetrics: () => posterCropController.cropMetrics,
		getCropBox: () => posterCropController.cropBox,
		getQueryClient: () => queryClient,
		onRefreshFailure: (refreshErr) => {
			creditSync.collisionRefreshError = getErrorMessage(refreshErr, m.review_refresh_error());
		},
		onRefreshSuccess: () => {
			creditSync.collisionRefreshError = null;
		},
		getCurrentMovieIndex: () => currentMovieIndex,
		setCurrentMovieIndex: (index) => {
			currentMovieIndex = index;
		},
		getMovieResultsLength: () => movieResults.length,
		gotoJobs: () => {
			void goto('/jobs');
		},
		setShowPosterCropModal: (show) => {
			posterCropController.showPosterCropModal = show;
		},
		updateBatchMoviePosterFromURL: (mutationJobId, resultId, body) =>
			apiClient.updateBatchMoviePosterFromURL(mutationJobId, resultId, body),
		getBatchMovieSources: (mutationJobId, resultId) =>
			apiClient.getBatchMovieSources(mutationJobId, resultId),
		overrideBatchMovieField: (mutationJobId, resultId, body) =>
			apiClient.overrideBatchMovieField(mutationJobId, resultId, body),
		excludeBatchMovie: (mutationJobId, resultId) =>
			apiClient.excludeBatchMovie(mutationJobId, resultId),
		updateBatchMovie: (mutationJobId, resultId, movie, expectedResultRevision) =>
			apiClient.updateBatchMovie(mutationJobId, resultId, movie, expectedResultRevision),
		updateBatchMoviePosterCrop: (mutationJobId, resultId, crop, maxPosterHeight, identity) =>
			apiClient.updateBatchMoviePosterCrop(mutationJobId, resultId, {
				...crop,
				...(maxPosterHeight != null ? { max_poster_height: maxPosterHeight } : {}),
				...(identity
					? {
							expected_poster_revision: identity.revision,
							expected_poster_fingerprint: identity.fingerprint,
						}
					: {}),
			}),
		batchExcludeMovies: (mutationJobId, request) =>
			apiClient.batchExcludeMovies(mutationJobId, request),
		bulkRescrapeMovies: (mutationJobId, request) =>
			apiClient.bulkRescrapeMovies(mutationJobId, request),
		getSelectedMovieIds: () => selectedMovieIds,
		clearSelectedMovieIds: selection.deselectAllMovies,
		deleteSelectedMovieId: selection.deleteSelectedMovieId,
		toastSuccess,
		toastError,
		clearEditStorage: overlayStorage.clearEditStorage,
		clearEditedMovies: overlayStorage.clearEditedMovies,
		clearPosterPreviewOverrides: overlayStorage.clearPosterPreviewOverrides,
	});

	const mediaActions = createReviewMediaActions({
		getJobId: () => jobId,
		getJob: () => job,
		getCurrentResult: () => currentResult,
		getCurrentMovie: () => currentMovie,
		getEditedMovies: () => editedMovies,
		updateCurrentMovie: overlayStorage.updateCurrentMovie,
		clearPosterPreviewOverride: overlayStorage.clearPosterPreviewOverride,
		applyPosterFromUrl: (resultId, url) => mutations.applyPosterFromUrl(resultId, url),
	});

	async function bulkExcludeMovies() {
		if (selectedMovieIds.size === 0) return;
		const targetJobId = jobId;
		const targetGeneration = routeGeneration;
		const targetGroups = filteredMovieGroups.filter((g) => selectedMovieIds.has(g.movieId));
		if (targetGroups.length === 0) return;
		const count = targetGroups.length;
		const confirmed = await confirmDialog(
			m.review_exclude_movies_title(),
			m.review_exclude_movies_confirm({ count }),
			{ confirmLabel: m.review_exclude_label(), variant: 'danger' },
		);
		if (!confirmed) return;
		if (jobId !== targetJobId || routeGeneration !== targetGeneration) return;
		const resultIds = filteredMovieGroups
			.filter((g) => selectedMovieIds.has(g.movieId))
			.map((g) => g.primaryResult.result_id)
			.filter(Boolean);
		if (resultIds.length === 0) return;
		mutations.bulkExcludeMutation.mutate({
			jobId: targetJobId,
			generation: targetGeneration,
			resultIds,
		});
	}

	async function openBulkRescrapeModal() {
		await rescrapeController.openBulkRescrapeModal(Array.from(selectedMovieIds));
	}

	async function executeBulkRescrape(mode?: { showOfflineEvidence?: boolean }) {
		await rescrapeController.executeBulkRescrape(mode);
	}

	async function saveAllEdits() {
		if (pendingMovieSave || creditSync.reviewRefreshBlocked()) return;
		const targetJobId = activeJobId();
		const targetGeneration = activeGeneration();
		const token = Symbol('movie-save');
		pendingMovieSave = token;
		try {
			const result = await runForJob(targetJobId, () =>
				mutations.saveEditsMutation.mutateAsync({
					jobId: targetJobId,
					generation: targetGeneration,
				}),
			);
			const rejected = result.rows.filter((row) => row.status === 'rejected');
			if (rejected.length > 0) {
				throw Object.assign(
					new Error(m.review_save_edits_failed({ error: `${rejected.length} movie(s) rejected` })),
					{ code: 'APPLY_NOT_STARTED' },
				);
			}
		} finally {
			if (pendingMovieSave === token) pendingMovieSave = null;
		}
	}

	const organizeController = createOrganizeController({
		getJobId: activeJobId,
		getIsUpdateMode: () => isUpdateMode,
		getJob: () => job,
		setJob: setJobIfCurrent,
		getDestinationPath: () => destinationPath,
		getOrganizeOperation: () => organizeOperation,
		getOperationMode: () => getEffectiveOperationMode(),
		getEditedMovies: () => editedMovies,
		saveAllEdits: async () => {
			await saveAllEdits();
			if (creditSync.creditWritesBlocked) {
				throw Object.assign(
					new Error(
						creditSync.creditMutationError ??
							creditSync.collisionRefreshError ??
							m.common_loading(),
					),
					{
						code: 'APPLY_NOT_STARTED',
					},
				);
			}
		},
		getOrganizeStatus: () => organizeStatus,
		setOrganizeStatus: (nextStatus) => {
			organizeStatus = nextStatus;
		},
		setOrganizing: (nextOrganizing) => {
			setOrganizing(nextOrganizing);
		},
		setOrganizeProgress: (nextProgress) => {
			const next = nextOrganizeProgress(organizeProgress, nextProgress);
			if (next !== null) {
				organizeProgress = next;
			}
		},
		getFileStatuses: () => fileStatuses,
		getExpectedOrganizeFilePaths: () => expectedOrganizeFilePaths,
		setExpectedOrganizeFilePaths: (nextPaths) => {
			expectedOrganizeFilePaths = nextPaths;
		},
		clearWebSocketMessages: websocketStore.clearMessages,
		toastSuccess,
		toastError,
		toastInfo: (message, duration) => toastStore.info(message, duration),
		recordApplyAccepted: (generation) => {
			creditSync.clearCommittedWarnings();
			if (!currentApplyRecovery || currentApplyRecovery.jobId !== jobId) return;
			currentApplyRecovery.acceptedApplyGeneration = generation;
			writeOwnedApplyRecovery(currentApplyRecovery);
		},
		recordApplyFailure: (filePath, applyErr) => {
			const recovery = currentApplyRecovery ?? readApplyRecovery(jobId);
			if (recovery) {
				recovery.failed[filePath] = applyErr ?? 'Operation failed';
				writeOwnedApplyRecovery(recovery);
			}
		},
		recordApplySuccess: (filePath) => {
			creditSync.rememberCommittedWarnings();
			const recovery = currentApplyRecovery ?? readApplyRecovery(jobId);
			if (recovery) {
				delete recovery.failed[filePath];
				if (!recovery.succeeded.includes(filePath)) recovery.succeeded.push(filePath);
				writeOwnedApplyRecovery(recovery);
			}
		},
		onApplyRejected: () => {
			collisions.invalidate({ clearSignaturesOnly: true });
		},
		clearApplyRecovery: () => {
			currentApplyRecovery = null;
			applyRecoveryStore.clearOwned(jobId);
		},
		navigateBrowse: async (completedApplyGeneration) => {
			const hasRecoveryWarning = () =>
				expectedOrganizeFilePaths.some(
					(path) =>
						!job?.excluded?.[path] &&
						(!!fileStatuses.get(path)?.recovery_warning ||
							!!job?.results?.[path]?.recovery_warning ||
							!!creditSync.currentCommittedWarning(path)),
				);
			if (
				leavingReview ||
				disposed ||
				completedApplyGeneration === undefined ||
				job?.apply_generation !== completedApplyGeneration ||
				hasRecoveryWarning()
			)
				return;
			const targetJobId = jobId;
			const targetGeneration = routeGeneration;
			const targetApplyGeneration = completedApplyGeneration;
			const targetNavigationEpoch = returnNavigationEpoch;
			let source =
				returnToJobSource() && job?.id === targetJobId ? job.browse_source_path : undefined;
			if (source) {
				try {
					const listing = await apiClient.browse(
						{ path: source, scope: 'operation' },
						{ timeoutMs: 5000 },
					);
					source = listing.current_path || undefined;
				} catch {
					source = undefined;
				}
			}
			if (
				disposed ||
				jobId !== targetJobId ||
				routeGeneration !== targetGeneration ||
				returnNavigationEpoch !== targetNavigationEpoch ||
				job?.apply_generation !== targetApplyGeneration ||
				organizing ||
				organizeStatus !== 'completed' ||
				hasRecoveryWarning()
			)
				return;
			if (source) void goto('/browse', { state: { browseReturnPath: source } });
			else void goto('/browse');
		},
		isCurrentOperation,
		getRouteGeneration: () => activeGeneration(),
		api: {
			getBatchJob: (nextJobId) => apiClient.getBatchJob(nextJobId, true),
			organizeBatchJob: (nextJobId, request) => apiClient.organizeBatchJob(nextJobId, request),
			updateBatchJob: (nextJobId, request) => apiClient.updateBatchJob(nextJobId, request),
		},
	});

	function acceptJobSnapshot(nextJob: BatchJobResponse | null) {
		profileStore.invalidateScrapersIfProfileChanged(nextJob);
		job = reconcileJobSnapshot(job, nextJob);
		creditSync.rememberCommittedWarnings();
	}

	const rescrapeController = createReviewRescrapeStore({
		getJobId: activeJobId,
		isCurrentOperation,
		getRouteGeneration: () => activeGeneration(),
		getCurrentResult: () => currentResult,
		getJob: () => job,
		setJob: setJobIfCurrent,
		getEditedMovies: () => editedMovies,
		getAvailableScrapers: () => profileStore.availableScrapers,
		setAvailableScrapers: (scrapers) => {
			profileStore.availableScrapers = scrapers;
		},
		prepareScrapers: () => profileStore.invalidateScrapersIfProfileChanged(job),
		executeBulkRescrapeRequest: (params) =>
			runForJob(params.jobId, () => mutations.bulkRescrapeMutation.mutateAsync(params)),
		onBulkRescrapeComplete: (result, targetJobId) => {
			if (result.job && jobId === targetJobId) {
				skipJobSync = true;
				acceptJobSnapshot(JSON.parse(JSON.stringify(result.job)));
			}
			void queryClient.invalidateQueries({ queryKey: ['batch-job', targetJobId] });
		},
		onRescrapeComplete: (targetJobId, affectedFilePaths) => {
			if (jobId === targetJobId) {
				for (const fp of affectedFilePaths) {
					posterPreviewOverrides.delete(fp);
				}
			}
			void queryClient.invalidateQueries({ queryKey: ['batch-job', targetJobId] });
			void queryClient.invalidateQueries({ queryKey: ['batch-job-slim', targetJobId] });
		},
		toastSuccess,
		toastError,
		api: {
			getScrapers: () => profileStore.ensureScrapersForActiveProfile(),
			rescrapeBatchMovie: (nextJobId, resultId, req) =>
				apiClient.rescrapeBatchMovie(nextJobId, resultId, req),
		},
	});

	const posterCropController = createReviewPosterCropStore({
		getBrowser: () => browser,
		getJobId: activeJobId,
		isCurrentOperation,
		getRouteGeneration: () => activeGeneration(),
		getCurrentMovie: () => currentMovie,
		getCurrentResult: () => currentResult,
		prepareCropAsset: fetchPreparedCropAsset,
		releaseCropAsset: revokeCropAssetURL,
		applyPosterFromUrlAsync: (resultId, url) => mutations.applyPosterFromUrlAsync(resultId, url),
		mutatePosterCropAsync: (mutationJobId, resultId, crop, maxPosterHeightArg, identity) =>
			mutations.applyPosterCropAsync(mutationJobId, resultId, crop, maxPosterHeightArg, identity),
	});

	function openDestinationBrowser() {
		tempDestinationPath = destinationPath;
		showDestinationBrowser = true;
	}

	function confirmDestination() {
		destinationPath = tempDestinationPath;
		showDestinationBrowser = false;
	}

	function cancelDestination() {
		showDestinationBrowser = false;
	}

	function excludeCurrentMovie() {
		if (!currentResult || !currentMovie || !job) return;
		mutations.excludeMovieMutation.mutate({
			jobId: job.id,
			generation: activeGeneration(),
			resultId: currentResult.result_id,
		});
	}

	function applyRescrapePreset(preset: 'conservative' | 'gap-fill' | 'aggressive') {
		rescrapeController.applyRescrapePreset(preset);
	}

	function openSourceViewerModal() {
		if (!currentResult) return;
		showSourceViewerModal = true;
	}

	function loadSources(resultId: string) {
		const targetJobId = jobId;
		return apiClient.getBatchMovieSources(targetJobId, resultId);
	}

	async function applyFieldOverride(field: string, source: string) {
		if (!currentResult) return;
		const targetJobId = jobId;
		await runForJob(targetJobId, () =>
			mutations.applyFieldOverrideAsync(currentResult!.result_id, field, source),
		);
	}

	async function openRescrapeModal(movieId: string) {
		const group = movieGroups.find((g) => g.movieId === movieId);
		if (!group) {
			toastStore.error(m.review_unable_to_open_rescrape());
			return;
		}
		await rescrapeController.openRescrapeModal(group.primaryResult.result_id);
	}

	async function openRescrapeModalForFailed(result: FileResult) {
		await rescrapeController.openRescrapeModalForFailed(result);
	}

	async function executeRescrape(mode?: {
		manualSearchMode: boolean;
		manualSearchInput: string;
		showOfflineEvidence?: boolean;
	}) {
		const targetJobId = jobId;
		await runForJob(targetJobId, () => rescrapeController.executeRescrape(mode));
	}

	function buildReviewOverrides(): ReviewApplyOverrides {
		const overrides = buildReviewApplyOverrides(
			{
				destinationPath,
				forceOverwrite,
				preserveNfo,
				skipNfo,
				skipDownload,
				overwriteExistingMedia,
				applyPreset,
				applyScalarStrategy,
				applyArrayStrategy,
			},
			isUpdateMode,
			getEffectiveOperationMode() as ReviewApplyOverrides['operation_mode'],
		);
		if (!isUpdateMode) {
			overrides.video_collision_policy = job?.apply_plan?.video_collision_policy ?? 'fail';
			overrides.video_collision_decisions = JSON.parse(JSON.stringify(collisions.decisions));
		}
		return overrides;
	}

	function defaultApplyPaths(): string[] {
		return creditBlockedResults.length > 0
			? [
					...getApplyEligibleFilePaths(job),
					...creditBlockedResults.map((result) => result.file_path),
				]
			: [];
	}

	function prepareApplyRecovery(recovery: ApplyRecoveryState): boolean {
		recovery = structuredClone(recovery);
		if (writeApplyRecovery(recovery)) {
			currentApplyRecovery = recovery;
			recoveryStorageError = null;
			return true;
		}
		organizeController.cleanup();
		currentApplyRecovery = null;
		recoveryStorageError = m.review_retry_storage_unavailable();
		return false;
	}

	async function organizeAll(
		skipNfoArg = skipNfo,
		skipDownloadArg = skipDownload,
		overridesArg: ReviewApplyOverrides | null = buildReviewOverrides(),
		retryPaths: string[] = defaultApplyPaths(),
		operationArg: OrganizeOperation = organizeOperation,
		destinationArg = destinationPath,
		modeArg = getEffectiveOperationMode(),
		expectedApplyGeneration?: number,
	) {
		if (organizing || pendingMovieSave !== null || creditSync.reviewRefreshBlocked()) return;
		const targetJobId = jobId;
		if (
			!prepareApplyRecovery({
				jobId: targetJobId,
				operation: 'organize',
				preApplyGeneration: job?.apply_generation,
				destination: destinationArg,
				operationMode: modeArg,
				skipNfo: skipNfoArg,
				skipDownload: skipDownloadArg,
				organizeOperation: operationArg,
				overrides: overridesArg ?? undefined,
				failed: {},
				succeeded: [],
				eligibleFilePaths: Array.from(new Set([...getApplyEligibleFilePaths(job), ...retryPaths])),
			})
		)
			return;
		await runForJob(targetJobId, () =>
			organizeController.organizeAll(
				skipNfoArg,
				skipDownloadArg,
				overridesArg ?? undefined,
				retryPaths,
				operationArg,
				destinationArg,
				modeArg,
				expectedApplyGeneration,
			),
		);
	}

	async function updateAll(
		options?: UpdateRequest,
		retryPaths: string[] = defaultApplyPaths(),
		expectedApplyGeneration?: number,
	) {
		if (organizing || pendingMovieSave !== null || creditSync.reviewRefreshBlocked()) return;
		const targetJobId = jobId;
		const request: UpdateRequest = options ?? { overrides: buildReviewOverrides() };
		if (
			!prepareApplyRecovery({
				jobId: targetJobId,
				operation: 'update',
				preApplyGeneration: job?.apply_generation,
				destination: '',
				skipNfo: false,
				skipDownload: false,
				organizeOperation: 'move',
				updateOptions: request,
				failed: {},
				succeeded: [],
				eligibleFilePaths: Array.from(new Set([...getApplyEligibleFilePaths(job), ...retryPaths])),
			})
		)
			return;
		await runForJob(targetJobId, () =>
			organizeController.updateAll(request, retryPaths, expectedApplyGeneration),
		);
	}

	async function retryFailed() {
		if (
			recoveryStorageError ||
			organizing ||
			pendingMovieSave !== null ||
			creditSync.reviewRefreshBlocked()
		)
			return;
		const targetJobId = jobId;
		const currentOptions = organizeController.retryOptions;
		const recovery = organizeController.hasApplyContext ? null : readApplyRecovery(targetJobId);
		const options = currentOptions ?? recovery;
		if (!options) return;
		const paths = failedApplyPaths(recovery);
		if (paths.length === 0) return;
		if (options?.operation === 'update') {
			await updateAll(options.updateOptions, paths, options.acceptedApplyGeneration);
			return;
		}
		if (options?.operation === 'organize') {
			if (collisions.isBlocked()) await collisions.review();
			if (
				jobId !== targetJobId ||
				job?.apply_generation !== options.acceptedApplyGeneration ||
				collisions.isBlocked()
			)
				return;
			const overrides = collisions.request().overrides;
			await organizeAll(
				options.skipNfo,
				options.skipDownload,
				overrides,
				paths,
				options.organizeOperation,
				options.destination,
				options.operationMode,
				options.acceptedApplyGeneration,
			);
			return;
		}
	}

	let lastRouteJobId = teardownJobId;

	$effect(() => {
		const currentJobId = jobId;
		if (lastRouteJobId === currentJobId) return;
		const previousJobId = lastRouteJobId;
		lastRouteJobId = currentJobId;
		leavingReview = false;
		if (previousJobId) cancelJobDetailQuery(previousJobId);
		routeGeneration += 1;
		pendingMovieSave = null;
		creditSync.resetForJob();
		recoveryStorageError = null;
		currentApplyRecovery = null;
		operationScope = null;
		mutations.posterFromUrlMutation.reset();
		mutations.posterCropMutation.reset();
		mutations.excludeMovieMutation.reset();
		mutations.bulkExcludeMutation.reset();
		mutations.bulkRescrapeMutation.reset();
		mutations.saveEditsMutation.reset();
		mutations.fieldOverrideMutation.reset();
		organizeController.cleanup();
		posterCropController.cleanup();

		untrack(() => {
			skipJobSync = false;
			acceptJobSnapshot(null);
			currentMovieIndex = 0;
			selection.reset();
			organizing = false;
			organizeOperation = 'move';
			organizeProgress = 0;
			organizeStatus = 'idle';
			fileStatuses.clear();
			expectedOrganizeFilePaths = [];
			showDestinationBrowser = false;
			tempDestinationPath = '';
			showTrailerModal = false;
			showAllSidebarScreenshots = false;
			showFullSourcePath = false;
			showImagePanelContent = true;
			showAllPreviewScreenshots = false;
			showSourceViewerModal = false;
			showOutputPreviewModal = false;
			showImageManagerModal = false;
			posterCropController.resetForJob();
			profileStore.resetForJob();
			rescrapeController.resetForJob();
			mediaActions.resetForJob();
		});

		untrack(() => {
			posterCropController.loadFromStorage(posterCropStatesStorageKey);
		});
	});

	$effect(() => {
		const loadedJob = job;
		if (!loadedJob || loadedJob.id !== jobId || organizing || organizeController.hasApplyContext)
			return;
		const recovery = readApplyRecovery(loadedJob.id);
		if (!recovery) return;
		if (recovery.operation === 'organize') {
			organizeOperation = recovery.organizeOperation;
			if (recovery.destination) destinationPath = recovery.destination;
		}
		if (organizeStatus === 'idle') organizeController.resumePolling(recovery);
	});

	$effect(() => {
		currentMovieIndex;
		showFullSourcePath = false;
	});

	$effect(() => {
		posterCropController.persistToStorage(posterCropStatesStorageKey);
	});

	$effect(() => {
		const unsubscribe = websocketStore.subscribe((ws) => {
			organizeController.handleWebSocketMessage(ws.messages.at(-1));
		});
		return unsubscribe;
	});

	onMount(() => {
		if (browser) {
			viewPrefs.initFromStorage(profileStore.config?.webui?.default_review_view);
			untrack(() => {
				posterCropController.loadFromStorage(posterCropStatesStorageKey);
			});
		}

		window.addEventListener('resize', posterCropController.handleWindowResize);

		return () => {
			window.removeEventListener('resize', posterCropController.handleWindowResize);
		};
	});

	onDestroy(() => {
		disposed = true;
		cancelJobDetailQuery(lastRouteJobId);
		organizeController.cleanup();
		posterCropController.cleanup();
	});

	return {
		get videoCollisionReport() {
			return collisions.report;
		},
		get videoCollisionPending() {
			return collisions.pending;
		},
		get videoCollisionError() {
			return collisions.error;
		},
		get videoCollisionBlocked() {
			return collisions.blocked;
		},
		get videoCollisionDecisions() {
			return collisions.decisions;
		},
		reviewVideoCollisions: collisions.review,
		decideVideoCollision: collisions.decide,
		get job() {
			return job;
		},
		get loading() {
			return loading;
		},
		get error() {
			return error;
		},
		get refreshError() {
			return refreshError;
		},
		async retryLoad() {
			if (creditSync.pendingCreditMutationCount > 0) return;
			const targetJobId = jobId;
			const targetGeneration = routeGeneration;
			if (recoveryStorageError && clearApplyRecovery(targetJobId)) recoveryStorageError = null;
			await creditSync.refreshAfterCollision('');
			if (
				jobId === targetJobId &&
				routeGeneration === targetGeneration &&
				!creditSync.collisionRefreshError
			) {
				creditSync.clearCreditMutationErrors();
			}
		},
		refreshAfterCollision: creditSync.refreshAfterCollision,
		beginCreditMutation: creditSync.beginCreditMutation,
		get creditMutationError() {
			return creditSync.creditMutationError;
		},
		get creditWritesBlocked() {
			return creditSync.creditWritesBlocked;
		},
		get config() {
			return profileStore.config;
		},
		get completenessConfig() {
			return profileStore.completenessConfig;
		},
		get currentMovieIndex() {
			return currentMovieIndex;
		},
		set currentMovieIndex(v) {
			currentMovieIndex = v;
		},
		get editedMovies() {
			return editedMovies;
		},
		get organizing() {
			return organizing;
		},
		set organizing(v) {
			setOrganizing(v);
		},
		get destinationPath() {
			return destinationPath;
		},
		set destinationPath(v) {
			destinationPath = v;
		},
		get organizeOperation() {
			return organizeOperation;
		},
		set organizeOperation(v) {
			organizeOperation = v;
		},
		get showDestinationBrowser() {
			return showDestinationBrowser;
		},
		set showDestinationBrowser(v) {
			showDestinationBrowser = v;
		},
		get tempDestinationPath() {
			return tempDestinationPath;
		},
		set tempDestinationPath(v) {
			tempDestinationPath = v;
		},
		get showTrailerModal() {
			return showTrailerModal;
		},
		set showTrailerModal(v) {
			showTrailerModal = v;
		},
		get isUpdateMode() {
			return isUpdateMode;
		},
		get showFieldScraperSources() {
			return viewPrefs.showFieldScraperSources;
		},
		set showFieldScraperSources(v) {
			viewPrefs.showFieldScraperSources = v;
		},
		get viewMode() {
			return viewPrefs.viewMode;
		},
		set viewMode(v) {
			viewPrefs.viewMode = v;
		},
		get viewModeInitialized() {
			return viewPrefs.viewModeInitialized;
		},
		get organizeProgress() {
			return organizeProgress;
		},
		get organizeStatus() {
			if (organizeStatus !== 'idle') return organizeStatus;
			if (Array.from(recoveredApplyStatuses.values()).some((status) => status.status === 'failed'))
				return 'failed';
			return recoveredApplyStatuses.size > 0 ? 'completed' : organizeStatus;
		},
		get canRetryFailed() {
			return (
				!recoveryStorageError && organizeStatus !== 'idle' && organizeController.hasRetryContext
			);
		},
		set organizeStatus(v) {
			organizeStatus = v;
		},
		openCreditGuidance: creditSync.openCreditGuidance,
		get creditGuidance() {
			return creditSync.creditGuidance;
		},
		get creditGuidanceFilePath() {
			return creditSync.creditGuidanceFilePath;
		},
		get creditGuidanceRequest() {
			return creditSync.creditGuidanceRequest;
		},
		get displayedFileStatuses() {
			if (fileStatuses.size === 0) return organizing ? fileStatuses : recoveredApplyStatuses;
			let displayed: Map<string, FileStatus> | undefined;
			for (const path of expectedOrganizeFilePaths) {
				const warning = creditSync.currentCommittedWarning(path);
				if (!warning) continue;
				const live = fileStatuses.get(path);
				displayed ??= new Map(fileStatuses);
				displayed.set(path, {
					status: live?.status === 'replaced' ? 'replaced' : 'success',
					recovery_warning: warning,
				});
			}
			return displayed ?? fileStatuses;
		},
		get fileStatuses() {
			return fileStatuses;
		},
		get expectedOrganizeFilePaths() {
			return expectedOrganizeFilePaths;
		},
		set expectedOrganizeFilePaths(v) {
			expectedOrganizeFilePaths = v;
		},
		get showCoverPanel() {
			return showCoverPanel;
		},
		get showPosterPanel() {
			return showPosterPanel;
		},
		get showTrailerPanel() {
			return showTrailerPanel;
		},
		get showScreenshotsPanel() {
			return showScreenshotsPanel;
		},
		get showImageViewer() {
			return mediaActions.showImageViewer;
		},
		set showImageViewer(v) {
			mediaActions.showImageViewer = v;
		},
		get imageViewerImages() {
			return mediaActions.imageViewerImages;
		},
		set imageViewerImages(v) {
			mediaActions.imageViewerImages = v;
		},
		get imageViewerIndex() {
			return mediaActions.imageViewerIndex;
		},
		set imageViewerIndex(v) {
			mediaActions.imageViewerIndex = v;
		},
		get imageViewerTitle() {
			return mediaActions.imageViewerTitle;
		},
		set imageViewerTitle(v) {
			mediaActions.imageViewerTitle = v;
		},
		get showAllSidebarScreenshots() {
			return showAllSidebarScreenshots;
		},
		set showAllSidebarScreenshots(v) {
			showAllSidebarScreenshots = v;
		},
		get showFullSourcePath() {
			return showFullSourcePath;
		},
		set showFullSourcePath(v) {
			showFullSourcePath = v;
		},
		get forceOverwrite() {
			return forceOverwrite;
		},
		set forceOverwrite(v) {
			forceOverwrite = v;
			if (v) preserveNfo = false;
		},
		get preserveNfo() {
			return preserveNfo;
		},
		set preserveNfo(v) {
			preserveNfo = v;
			if (v) forceOverwrite = false;
		},
		get skipNfo() {
			return skipNfo;
		},
		set skipNfo(v) {
			skipNfo = v;
		},
		get skipDownload() {
			return skipDownload;
		},
		set skipDownload(v) {
			skipDownload = v;
			if (v) overwriteExistingMedia = false;
		},
		get overwriteExistingMedia() {
			return overwriteExistingMedia;
		},
		set overwriteExistingMedia(v) {
			overwriteExistingMedia = v;
			if (v) skipDownload = false;
		},
		get applyPreset() {
			return applyPreset;
		},
		set applyPreset(v) {
			applyPreset = v;
		},
		get applyScalarStrategy() {
			return applyScalarStrategy;
		},
		set applyScalarStrategy(v) {
			applyScalarStrategy = v;
			applyPreset = undefined;
		},
		get applyArrayStrategy() {
			return applyArrayStrategy;
		},
		set applyArrayStrategy(v) {
			applyArrayStrategy = v;
			applyPreset = undefined;
		},
		get usesLegacyApplyDefaults() {
			return !job?.apply_plan;
		},
		get showImagePanelContent() {
			return showImagePanelContent;
		},
		set showImagePanelContent(v) {
			showImagePanelContent = v;
		},
		get showAllPreviewScreenshots() {
			return showAllPreviewScreenshots;
		},
		set showAllPreviewScreenshots(v) {
			showAllPreviewScreenshots = v;
		},
		get showPosterCropModal() {
			return posterCropController.showPosterCropModal;
		},
		set showPosterCropModal(v) {
			posterCropController.showPosterCropModal = v;
		},
		get showSourceViewerModal() {
			return showSourceViewerModal;
		},
		set showSourceViewerModal(v) {
			showSourceViewerModal = v;
		},
		get showOutputPreviewModal() {
			return showOutputPreviewModal;
		},
		set showOutputPreviewModal(v) {
			showOutputPreviewModal = v;
		},
		get showImageManagerModal() {
			return showImageManagerModal;
		},
		set showImageManagerModal(v) {
			showImageManagerModal = v;
		},
		openSourceViewerModal,
		loadSources,
		applyFieldOverride,
		get fieldOverridePending() {
			return mutations.fieldOverrideMutation.isPending;
		},
		get posterCropLoadError() {
			return posterCropController.posterCropLoadError;
		},
		set posterCropLoadError(v) {
			posterCropController.posterCropLoadError = v;
		},
		get cropSourceURL() {
			return posterCropController.cropSourceURL;
		},
		set cropSourceURL(v) {
			posterCropController.cropSourceURL = v;
		},
		get cropImageElement() {
			return posterCropController.cropImageElement;
		},
		set cropImageElement(v) {
			posterCropController.cropImageElement = v;
		},
		get cropMetrics() {
			return posterCropController.cropMetrics;
		},
		set cropMetrics(v) {
			posterCropController.cropMetrics = v;
		},
		get cropBox() {
			return posterCropController.cropBox;
		},
		set cropBox(v) {
			posterCropController.cropBox = v;
		},
		get maxPosterHeight() {
			return posterCropController.maxPosterHeight;
		},
		set maxPosterHeight(v) {
			posterCropController.maxPosterHeight = v;
		},
		get cropDragState() {
			return posterCropController.cropDragState;
		},
		set cropDragState(v) {
			posterCropController.cropDragState = v;
		},
		get posterPreviewOverrides() {
			return posterPreviewOverrides;
		},
		get posterCropStates() {
			return posterCropController.posterCropStates;
		},
		get availableScrapers() {
			return profileStore.availableScrapers;
		},
		set availableScrapers(v) {
			profileStore.availableScrapers = v;
		},
		get showRescrapeModal() {
			return rescrapeController.showRescrapeModal;
		},
		set showRescrapeModal(v) {
			rescrapeController.showRescrapeModal = v;
		},
		get rescrapeMovieId() {
			return rescrapeController.rescrapeMovieId;
		},
		set rescrapeMovieId(v) {
			rescrapeController.rescrapeMovieId = v;
		},
		get rescrapeResultId() {
			return rescrapeController.rescrapeResultId;
		},
		set rescrapeResultId(v) {
			rescrapeController.rescrapeResultId = v;
		},
		get rescrapeSelectedScrapers() {
			return rescrapeController.rescrapeSelectedScrapers;
		},
		set rescrapeSelectedScrapers(v) {
			rescrapeController.rescrapeSelectedScrapers = v;
		},
		get rescrapingStates() {
			return rescrapeController.rescrapingStates;
		},
		get manualSearchMode() {
			return rescrapeController.manualSearchMode;
		},
		set manualSearchMode(v) {
			rescrapeController.manualSearchMode = v;
		},
		get manualSearchInput() {
			return rescrapeController.manualSearchInput;
		},
		set manualSearchInput(v) {
			rescrapeController.manualSearchInput = v;
		},
		get rescrapePreset() {
			return rescrapeController.rescrapePreset;
		},
		set rescrapePreset(v) {
			rescrapeController.rescrapePreset = v;
		},
		get rescrapeScalarStrategy() {
			return rescrapeController.rescrapeScalarStrategy;
		},
		set rescrapeScalarStrategy(v) {
			rescrapeController.rescrapeScalarStrategy = v;
		},
		get rescrapeArrayStrategy() {
			return rescrapeController.rescrapeArrayStrategy;
		},
		set rescrapeArrayStrategy(v) {
			rescrapeController.rescrapeArrayStrategy = v;
		},
		get movieGroups() {
			return movieGroups;
		},
		get failedResults() {
			return failedResults;
		},
		get movieResults() {
			return movieResults;
		},
		get currentMovieGroup() {
			return currentMovieGroup;
		},
		get currentResult() {
			return currentResult;
		},
		get existingNfo() {
			return mediaActions.existingNfo;
		},
		get nfoDifferences() {
			return mediaActions.nfoDifferences;
		},
		get canResetPoster() {
			return mediaActions.canResetPoster;
		},
		get canResetCover() {
			return mediaActions.canResetCover;
		},
		get currentMovie() {
			return currentMovie;
		},
		get displayPosterUrl() {
			return displayPosterUrl;
		},
		get preview() {
			return preview;
		},
		get previewNeedsDestination() {
			return previewNeedsDestination;
		},
		get canOrganize() {
			return canOrganize;
		},
		get canPreviewOutput() {
			return canPreviewOutput;
		},
		get applyInvalid() {
			return applyInvalid;
		},
		posterFromUrlMutation: mutations.posterFromUrlMutation,
		posterCropMutation: mutations.posterCropMutation,
		get posterCropSaving() {
			return mutations.posterCropMutation.isPending || posterCropController.cropApplying;
		},
		bulkExcludeMutation: mutations.bulkExcludeMutation,
		bulkRescrapeMutation: mutations.bulkRescrapeMutation,
		resolvePosterUrl: overlayStorage.resolvePosterUrl,
		getEffectiveMovie: overlayStorage.getEffectiveMovie,
		getEffectiveOperationMode,
		updateCurrentMovie: overlayStorage.updateCurrentMovie,
		resetCurrentMovie: overlayStorage.resetCurrentMovie,
		resetPoster: mediaActions.resetPoster,
		resetCover: mediaActions.resetCover,
		useScreenshotAsPoster: mediaActions.useScreenshotAsPoster,
		useScreenshotAsCover: mediaActions.useScreenshotAsCover,
		saveAllEdits,
		get isSavingEdits() {
			return (
				pendingMovieSave !== null ||
				creditSync.pendingCreditMutationCount > 0 ||
				creditSync.collisionRefreshPending
			);
		},
		get editedMovieCount() {
			return editedMovies.size;
		},
		get selectedMovieIds() {
			return selectedMovieIds;
		},
		get selectedCount() {
			return selection.selectedCount;
		},
		get allSelected() {
			return selection.allSelected;
		},
		toggleMovieSelection: selection.toggleMovieSelection,
		selectMovieRange: selection.selectMovieRange,
		selectAllMovies: selection.selectAllMovies,
		deselectAllMovies: selection.deselectAllMovies,
		get completenessFilter() {
			return selection.completenessFilter;
		},
		get selectionMode() {
			return selection.selectionMode;
		},
		get filteredMovieGroups() {
			return filteredMovieGroups;
		},
		get tierCounts() {
			return selection.tierCounts;
		},
		toggleCompletenessTier: selection.toggleCompletenessTier,
		toggleSelectionMode: selection.toggleSelectionMode,
		bulkExcludeMovies,
		get bulkRescraping() {
			return rescrapeController.bulkRescraping;
		},
		get bulkRescrapeProgress() {
			return rescrapeController.bulkRescrapeProgress;
		},
		get bulkRescrapeMovieIds() {
			return rescrapeController.bulkRescrapeMovieIds;
		},
		dismissBulkRescrapeProgress: rescrapeController.dismissBulkRescrapeProgress,
		openBulkRescrapeModal,
		executeBulkRescrape,
		organizeController,
		rescrapeController,
		posterCropController,
		hasChanges: overlayStorage.hasChanges,
		openDestinationBrowser,
		confirmDestination,
		cancelDestination,
		previewImageURL: mediaActions.previewImageURL,
		openScreenshotViewer: mediaActions.openScreenshotViewer,
		openCoverViewer: mediaActions.openCoverViewer,
		closeImageViewer: mediaActions.closeImageViewer,
		excludeCurrentMovie,
		applyRescrapePreset,
		openRescrapeModal,
		openRescrapeModalForFailed,
		executeRescrape,
		organizeAll,
		updateAll,
		retryFailed,
		get profiles() {
			return profileStore.profiles;
		},
		get swappingProfile() {
			return profileStore.swappingProfile;
		},
		get profileSwapDisabled() {
			return profileStore.profileSwapDisabled;
		},
		get suggestedProfileDestination() {
			return profileStore.suggestedProfileDestination;
		},
		swapProfile: profileStore.swapProfile,
		useSuggestedProfileDestination: profileStore.useSuggestedProfileDestination,
		dismissSuggestedProfileDestination: profileStore.dismissSuggestedProfileDestination,
	};
}
