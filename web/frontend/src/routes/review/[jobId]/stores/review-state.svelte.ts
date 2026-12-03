import { getCreditFailureKind, getCreditGuidance } from '../logic/credit-guidance';
import { onDestroy, onMount, untrack } from 'svelte';
import { SvelteMap, SvelteSet } from 'svelte/reactivity';
import { browser } from '$app/environment';
import { beforeNavigate, goto } from '$app/navigation';
import {
	VIEW_URL_PARAM,
	viewModeToUrlParam as sharedViewModeToUrlParam,
	type ReviewViewMode,
} from '$lib/utils/review-tab-sync';
import { createQuery, useQueryClient } from '@tanstack/svelte-query';
import { apiClient } from '$lib/api/client';
import { ApiError, BaseClient } from '$lib/api/clients/common';
import { translateErrorCode } from '$lib/i18n/api-messages';
import { createConfigQuery } from '$lib/query/queries';
import type {
	BatchJobResponse,
	FileResult,
	Movie,
	ProfileResponse,
	Scraper,
	UpdateRequest,
	CompletenessConfig,
	ExistingNFOResponse,
	FieldDifference,
	ScalarMergeStrategy,
	ArrayMergeStrategy,
	ReviewApplyOverrides,
	VideoCollision,
	VideoCollisionDecision,
	VideoCollisionReport,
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
import {
	createRescrapeController,
	type ArrayStrategy,
	type ScalarStrategy,
} from '../logic/rescrape-controller';
import {
	createPosterCropController,
	type PosterCropDragState,
} from '../logic/poster-crop-controller';
import { createReviewPageController } from '../logic/review-page-controller';
import {
	normalizeCropBox,
	resolvePosterUrl as resolvePosterUrlPure,
	type PosterCropBox,
	type PosterCropMetrics,
	type PosterCropState,
	type PosterPreviewOverride,
} from '../review-utils';
import equal from 'fast-deep-equal';
import type { BeginCreditMutation } from '$lib/utils/credit-mutation';
import { createReviewSelectionModel } from './review-selection.svelte';
import { nextOrganizeProgress } from '$lib/utils/job-progress';
import { createReviewMutations } from './review-mutations.svelte';
import { buildMovieOverride, rebaseOverlayOntoMovie } from './save-helpers';
import { acceptsResultSnapshot, reconcileJobSnapshot } from './reconcile-job-snapshot';
import { clearCropGeometry, siblingResultFilePaths } from './poster-crop-sync';
import { getReviewDetailTimeoutMs } from '../review-config';
import {
	deriveReviewLoadPhase,
	isAbortError,
	validateReviewJobResponse,
} from './review-load-state';
import * as m from '$lib/paraglide/messages';

interface MovieGroup {
	movieId: string;
	results: FileResult[];
	primaryResult: FileResult;
}

export type ReviewMergePreset = 'conservative' | 'gap-fill' | 'aggressive';

export interface ReviewApplyControlState {
	destinationPath: string;
	forceOverwrite: boolean;
	preserveNfo: boolean;
	skipNfo: boolean;
	skipDownload: boolean;
	overwriteExistingMedia: boolean;
	applyPreset?: ReviewMergePreset;
	applyScalarStrategy: ScalarMergeStrategy;
	applyArrayStrategy: ArrayMergeStrategy;
}

export function hydrateReviewApplyControls(job: BatchJobResponse): ReviewApplyControlState {
	const plan = job.apply_plan;
	return {
		destinationPath: plan ? (plan.destination ?? '') : (job.destination ?? ''),
		forceOverwrite: false,
		preserveNfo: false,
		skipNfo: plan?.nfo_output === 'skip',
		skipDownload: plan?.media_policy === 'skip',
		overwriteExistingMedia: plan?.media_policy === 'replace',
		applyPreset: plan?.merge?.source_preset,
		applyScalarStrategy: plan?.merge?.scalar_strategy ?? 'prefer-nfo',
		applyArrayStrategy: plan?.merge?.array_strategy ?? 'merge',
	};
}

export function shouldHydrateReviewApplyControls(
	hydratedJobId: string | null,
	job: BatchJobResponse,
	routeJobId: string,
): boolean {
	return job.id === routeJobId && hydratedJobId !== job.id;
}

export function withCustomReviewMergeStrategy(
	state: ReviewApplyControlState,
	change: { scalar?: ScalarMergeStrategy; array?: ArrayMergeStrategy },
): ReviewApplyControlState {
	return {
		...state,
		applyScalarStrategy: change.scalar ?? state.applyScalarStrategy,
		applyArrayStrategy: change.array ?? state.applyArrayStrategy,
		applyPreset: undefined,
	};
}

export function buildReviewApplyOverrides(
	state: ReviewApplyControlState,
	isUpdateMode: boolean,
	operationMode: ReviewApplyOverrides['operation_mode'],
): ReviewApplyOverrides {
	const overrides: ReviewApplyOverrides = {
		operation_mode: operationMode,
		destination: state.destinationPath,
		skip_nfo: state.skipNfo,
		skip_download: state.skipDownload,
		overwrite_existing_media: state.overwriteExistingMedia,
	};
	if (isUpdateMode) {
		overrides.preset = state.applyPreset;
		overrides.scalar_strategy = state.applyScalarStrategy;
		overrides.array_strategy = state.applyArrayStrategy;
		overrides.force_overwrite = state.forceOverwrite;
		overrides.preserve_nfo = state.preserveNfo;
	}
	return overrides;
}
function formatReviewLoadError(error: unknown, fallback: string): string | null {
	if (!error || isAbortError(error)) return null;
	if (error instanceof ApiError) {
		const detail = error.message.trim().slice(0, 240);
		return translateErrorCode(error.code ?? '', error.params ?? null, detail || fallback);
	}
	return fallback;
}

export function isApplyInProgress(job: BatchJobResponse): boolean {
	const activeFileCount = Object.keys(job.results ?? {}).filter(
		(filePath) => !job.excluded?.[filePath],
	).length;
	return (
		(job.status === 'running' &&
			(job.update || (activeFileCount > 0 && job.completed + job.failed >= activeFileCount))) ||
		(job.status === 'completed' && job.failed > 0)
	);
}

export function shouldClearUnstartedApplyRecovery(
	loadedJob: Pick<BatchJobResponse, 'status' | 'failed' | 'apply_generation'>,
	recovery: Pick<ApplyRecoveryState, 'preApplyGeneration' | 'failed' | 'succeeded'>,
	localApplyPending: boolean,
): boolean {
	if (localApplyPending) return false;
	const hasRecordedApplyOutcome =
		Object.keys(recovery.failed).length > 0 || recovery.succeeded.length > 0;
	return (
		!hasRecordedApplyOutcome &&
		(loadedJob.status === 'failed' ||
			loadedJob.status === 'cancelled' ||
			(loadedJob.status === 'completed' && loadedJob.failed > 0)) &&
		recovery.preApplyGeneration !== undefined &&
		loadedJob.apply_generation === recovery.preApplyGeneration
	);
}

export function isCreditBlockedResult(result: FileResult): boolean {
	return getCreditFailureKind(result) !== null;
}

function validRecoveryOptions(value: unknown): boolean {
	if (!value || typeof value !== 'object' || Array.isArray(value)) return false;
	const options = value as Record<string, unknown>;
	for (const key of [
		'force_overwrite',
		'preserve_nfo',
		'overwrite_existing_media',
		'skip_nfo',
		'skip_download',
	]) {
		if (options[key] !== undefined && typeof options[key] !== 'boolean') return false;
	}
	const choices: Record<string, string[]> = {
		video_collision_policy: ['fail', 'skip', 'replace'],
		preset: ['conservative', 'gap-fill', 'aggressive'],
		scalar_strategy: [
			'prefer-nfo',
			'prefer-scraper',
			'preserve-existing',
			'fill-missing-only',
			'merge-arrays',
		],
		array_strategy: ['merge', 'replace'],
		operation_mode: [
			'organize',
			'in-place',
			'in-place-norenamefolder',
			'metadata-artwork',
			'preview',
		],
	};
	for (const [key, allowed] of Object.entries(choices)) {
		if (options[key] !== undefined && !allowed.includes(options[key] as string)) return false;
	}
	if (options.destination !== undefined && typeof options.destination !== 'string') return false;
	if (
		options.retry_file_paths !== undefined &&
		(!Array.isArray(options.retry_file_paths) ||
			options.retry_file_paths.some((path) => typeof path !== 'string'))
	)
		return false;
	if (options.video_collision_decisions !== undefined) {
		if (
			!options.video_collision_decisions ||
			typeof options.video_collision_decisions !== 'object' ||
			Array.isArray(options.video_collision_decisions)
		)
			return false;
		for (const [path, raw] of Object.entries(options.video_collision_decisions)) {
			if (!raw || typeof raw !== 'object') return false;
			const decision = raw as Record<string, unknown>;
			if (
				decision.source !== path ||
				typeof decision.destination !== 'string' ||
				typeof decision.review_token !== 'string' ||
				!['fail', 'skip', 'replace'].includes(decision.policy as string)
			)
				return false;
		}
	}
	return options.overrides === undefined || validRecoveryOptions(options.overrides);
}

export function createReviewState(
	getJobId: () => string,
	returnToJobSource: () => boolean = () => false,
) {
	const teardownJobId = getJobId();
	let jobId = $derived(getJobId());
	let routeGeneration = 0;
	let disposed = false;
	let returnNavigationEpoch = 0;
	let leavingReview = false;
	beforeNavigate((navigation) => {
		// Navigation intent precedes unmount when the destination is still loading.
		// Same-page tab/view query synchronization must not cancel completion.
		if (!navigation.to || navigation.to.url.pathname !== navigation.from?.url.pathname) {
			returnNavigationEpoch += 1;
			leavingReview = true;
		}
	});
	let operationScope: { jobId: string; generation: number } | null = null;
	const activeJobId = () => operationScope?.jobId ?? jobId;
	const activeGeneration = () => operationScope?.generation ?? routeGeneration;

	async function runForJob<T>(targetJobId: string, operation: () => Promise<T>): Promise<T> {
		const previous = operationScope;
		operationScope = { jobId: targetJobId, generation: routeGeneration };
		try {
			return await operation();
		} finally {
			operationScope = previous;
		}
	}

	// Apply receipts belong to this tab. Session storage survives reloads without
	// allowing another tab to overwrite or erase an in-flight attempt. Shared
	// legacy localStorage recovery is deliberately not adopted.
	const applyRecoveryKey = (targetJobId: string) => `javinizer.review.applyRecovery.${targetJobId}`;
	const failedRecoveryWrites = new Set<string>();
	const recoveryWriteSnapshots = new Map<string, string | null>();
	let currentApplyRecovery: ApplyRecoveryState | null = null;

	function readApplyRecovery(targetJobId: string): ApplyRecoveryState | null {
		if (!browser || failedRecoveryWrites.has(targetJobId)) return null;
		try {
			const raw = sessionStorage.getItem(applyRecoveryKey(targetJobId));
			if (!raw) return null;
			const parsed = JSON.parse(raw) as Partial<ApplyRecoveryState>;
			const organizeOperations: OrganizeOperation[] = ['move', 'copy', 'hardlink', 'softlink'];
			const modes = [
				'organize',
				'in-place',
				'in-place-norenamefolder',
				'metadata-artwork',
				'preview',
			];
			if (
				parsed.jobId !== targetJobId ||
				(parsed.operation !== 'organize' && parsed.operation !== 'update') ||
				typeof parsed.skipNfo !== 'boolean' ||
				typeof parsed.skipDownload !== 'boolean' ||
				(parsed.operation === 'organize' &&
					(!organizeOperations.includes(parsed.organizeOperation as OrganizeOperation) ||
						typeof parsed.destination !== 'string' ||
						!modes.includes(parsed.operationMode ?? ''))) ||
				(parsed.preApplyGeneration !== undefined &&
					(typeof parsed.preApplyGeneration !== 'number' ||
						!Number.isSafeInteger(parsed.preApplyGeneration) ||
						parsed.preApplyGeneration < 0)) ||
				typeof parsed.acceptedApplyGeneration !== 'number' ||
				!Number.isSafeInteger(parsed.acceptedApplyGeneration) ||
				parsed.acceptedApplyGeneration <= 0 ||
				(parsed.operation === 'update' && !validRecoveryOptions(parsed.updateOptions)) ||
				(parsed.overrides !== undefined && !validRecoveryOptions(parsed.overrides)) ||
				(parsed.eligibleFilePaths !== undefined && !Array.isArray(parsed.eligibleFilePaths)) ||
				(parsed.succeeded !== undefined && !Array.isArray(parsed.succeeded))
			) {
				clearApplyRecovery(targetJobId);
				return null;
			}
			// A valid record for a different generation may belong to another tab.
			if (job?.id !== targetJobId || job.apply_generation !== parsed.acceptedApplyGeneration)
				return null;
			recoveryWriteSnapshots.set(targetJobId, raw);
			const failed = parsed.failed && typeof parsed.failed === 'object' ? parsed.failed : {};
			const eligibleFilePaths = Array.isArray(parsed.eligibleFilePaths)
				? parsed.eligibleFilePaths.filter(
						(filePath): filePath is string => typeof filePath === 'string',
					)
				: [];
			const succeeded = Array.isArray(parsed.succeeded)
				? parsed.succeeded.filter((filePath): filePath is string => typeof filePath === 'string')
				: [];
			return {
				jobId: parsed.jobId,
				operation: parsed.operation,
				preApplyGeneration: parsed.preApplyGeneration,
				acceptedApplyGeneration: parsed.acceptedApplyGeneration,
				operationMode: parsed.operationMode,
				destination: typeof parsed.destination === 'string' ? parsed.destination : '',
				skipNfo: parsed.skipNfo,
				skipDownload: parsed.skipDownload,
				organizeOperation: (parsed.organizeOperation as OrganizeOperation | undefined) ?? 'move',
				overrides: parsed.overrides,
				updateOptions: parsed.updateOptions,
				failed: failed as Record<string, string>,
				succeeded,
				eligibleFilePaths,
			};
		} catch {
			clearApplyRecovery(targetJobId);
			return null;
		}
	}

	function writeApplyRecovery(recovery: ApplyRecoveryState): boolean {
		if (!browser) return true;
		let previousRecord: string | null | undefined;
		try {
			previousRecord = sessionStorage.getItem(applyRecoveryKey(recovery.jobId));
		} catch {
			// Unreadable storage is not proof that no older authority exists.
		}
		try {
			const raw = JSON.stringify(recovery);
			sessionStorage.setItem(applyRecoveryKey(recovery.jobId), raw);
			recoveryWriteSnapshots.set(recovery.jobId, raw);
			failedRecoveryWrites.delete(recovery.jobId);
			return true;
		} catch {
			// A failed replacement must not revive an older operation's options.
			// Keep the active controller usable, but revoke stale disk recovery.
			failedRecoveryWrites.add(recovery.jobId);
			const removed = clearApplyRecovery(recovery.jobId);
			if (previousRecord === null || removed) {
				recoveryWriteSnapshots.set(recovery.jobId, null);
				return true;
			}
			recoveryWriteSnapshots.delete(recovery.jobId);
			return false;
		}
	}

	function clearApplyRecovery(targetJobId: string): boolean {
		if (!browser) return true;
		try {
			sessionStorage.removeItem(applyRecoveryKey(targetJobId));
			return true;
		} catch {
			// Blocked storage cannot establish or clear a trusted retry context.
			return false;
		}
	}

	function ownsRecoveryStorage(targetJobId: string): boolean {
		if (!browser) return true;
		try {
			if (
				recoveryWriteSnapshots.has(targetJobId) &&
				sessionStorage.getItem(applyRecoveryKey(targetJobId)) ===
					recoveryWriteSnapshots.get(targetJobId)
			)
				return true;
		} catch {
			// A delayed callback cannot revoke or overwrite an unreadable owner.
		}
		failedRecoveryWrites.add(targetJobId);
		recoveryWriteSnapshots.delete(targetJobId);
		return false;
	}

	function writeOwnedApplyRecovery(recovery: ApplyRecoveryState) {
		if (ownsRecoveryStorage(recovery.jobId)) writeApplyRecovery(recovery);
	}

	function getApplyEligibleFilePaths(batchJob: BatchJobResponse | null): string[] {
		if (!batchJob) return [];
		return Object.entries(batchJob.results ?? {})
			.filter(
				([filePath, result]) =>
					!batchJob.excluded?.[filePath] && result.status === 'completed' && !!result.movie,
			)
			.map(([filePath]) => filePath);
	}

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

	let hasUsableJob = $derived(job?.id === jobId);
	let currentLoadError = $derived(formatReviewLoadError(jobQuery.error, m.review_load_error()));
	let loadPhase = $derived(
		deriveReviewLoadPhase({
			hasUsableJob,
			isPending: jobQuery.isPending,
			isFetching: jobQuery.isFetching,
			hasError: currentLoadError !== null,
		}),
	);
	let loading = $derived(loadPhase === 'loading');
	let error = $derived(loadPhase === 'error' ? currentLoadError : null);
	let refreshLoadError = $derived(formatReviewLoadError(jobQuery.error, m.review_refresh_error()));
	let collisionRefreshError = $state<string | null>(null);
	let recoveryStorageError = $state<string | null>(null);
	let collisionRefreshPending = $state(false);
	let collisionRefreshToken = 0;
	const pendingCreditMutations = new SvelteSet<symbol>();
	const creditMutationErrors = new SvelteMap<string, string>();
	const creditMutationError = $derived(Array.from(creditMutationErrors.values())[0] ?? null);
	const creditWritesBlocked = $derived(
		pendingCreditMutations.size > 0 ||
			collisionRefreshPending ||
			!!collisionRefreshError ||
			!!creditMutationError,
	);
	let refreshError = $derived(
		collisionRefreshError ??
			recoveryStorageError ??
			creditMutationError ??
			(loadPhase === 'refresh-error' ? refreshLoadError : null),
	);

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
	let profiles = $derived<ProfileResponse[]>(profilesQuery.data?.profiles ?? []);
	const profileEffectiveQuery = createQuery(() => {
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
	let config = $derived(
		job?.profile_id && !job?.profile_missing
			? (profileEffectiveQuery.data?.effective_config ?? configQuery.data ?? null)
			: (configQuery.data ?? null),
	);

	let completenessConfig = $derived<CompletenessConfig | undefined>(
		config?.metadata?.completeness?.enabled ? config.metadata.completeness : undefined,
	);

	let currentMovieIndex = $state(0);
	let editedMovies = new SvelteMap<string, Movie>();
	let organizing = $state(false);
	let swappingProfile = $state(false);
	let suggestedProfileDestination = $state<string | null>(null);
	let profileSwapDisabled = $derived(
		!job ||
			job.status === 'running' ||
			job.status === 'organized' ||
			job.status === 'reverted' ||
			organizing ||
			swappingProfile,
	);
	let pendingMovieSave = $state<symbol | null>(null);
	let destinationPath = $state('');
	let organizeOperation = $state<OrganizeOperation>('move');
	let showDestinationBrowser = $state(false);
	let tempDestinationPath = $state('');
	let showTrailerModal = $state(false);

	let isUpdateMode = $derived(job?.update ?? false);
	let showFieldScraperSources = $state(false);
	const SHOW_FIELD_SCRAPER_SOURCES_KEY = 'javinizer.review.showFieldScraperSources';
	const VIEW_MODE_KEY = 'javinizer.review.viewMode';
	const VIEW_MODE_URL_PARAM = VIEW_URL_PARAM;
	type ViewMode = ReviewViewMode;
	const viewModeToUrlParam = sharedViewModeToUrlParam;
	function urlParamToViewMode(param: string | null): ViewMode | null {
		if (param === 'detail') return 'detail';
		if (param === 'poster') return 'grid-poster';
		if (param === 'cover') return 'grid-cover';
		return null;
	}
	let viewMode = $state<ViewMode>('detail');
	let viewModeInitialized = $state(false);
	let posterCropStatesStorageKey = $derived(`javinizer.review.posterCropStates.${jobId}`);
	let editedMoviesStorageKey = $derived(`javinizer.review.editedMovies.${jobId}`);
	let posterPreviewOverridesStorageKey = $derived(
		`javinizer.review.posterPreviewOverrides.${jobId}`,
	);

	let organizeProgress = $state(0);
	let organizeStatus = $state<'idle' | 'organizing' | 'completed' | 'failed'>('idle');
	let fileStatuses = new SvelteMap<string, FileStatus>();
	let expectedOrganizeFilePaths = $state<string[]>([]);

	const showCoverPanel = $derived(config?.output?.download_cover ?? true);
	const showPosterPanel = $derived(config?.output?.download_poster ?? true);
	const showTrailerPanel = $derived(config?.output?.download_trailer ?? true);
	const showScreenshotsPanel = $derived(config?.output?.download_extrafanart ?? true);

	let showImageViewer = $state(false);
	let imageViewerImages = $state<string[]>([]);
	let imageViewerIndex = $state(0);
	let imageViewerTitle = $state<string | undefined>(undefined);

	let showAllSidebarScreenshots = $state(false);
	let showFullSourcePath = $state(false);

	let videoCollisionDecisions = $state<Record<string, VideoCollisionDecision>>({});
	let videoCollisionReport = $state<VideoCollisionReport | null>(null);
	let videoCollisionPending = $state(false);
	let videoCollisionPendingJob = $state('');
	let videoCollisionEpoch = 0;
	let videoCollisionError = $state<string | null>(null);
	let videoCollisionSignature = $state('');
	let videoCollisionAttemptSignature = $state('');
	$effect(() => {
		const signature = currentVideoCollisionSignature();
		if (
			!canOrganize ||
			editedMovies.size > 0 ||
			isUpdateMode ||
			organizing ||
			(videoCollisionPending && videoCollisionPendingJob === jobId) ||
			getEffectiveOperationMode() === 'metadata-artwork' ||
			(!destinationPath && getEffectiveOperationMode() === 'organize') ||
			videoCollisionAttemptSignature === signature
		)
			return;
		const timer = setTimeout(() => void reviewVideoCollisions(), 250);
		return () => clearTimeout(timer);
	});
	let videoDecisionsJobId = $state('');
	function failedApplyPaths(recovery?: ApplyRecoveryState | null) {
		const paths = new Set(Object.keys(recovery?.failed ?? {}));
		for (const [path, status] of fileStatuses) {
			if (status.status === 'failed') paths.add(path);
		}
		for (const [path, result] of Object.entries(job?.results ?? {})) {
			if (result.status === 'failed' && !result.recovery_warning && result.movie) paths.add(path);
		}
		return Array.from(paths).filter(
			(path) =>
				!job?.excluded?.[path] &&
				!job?.results?.[path]?.recovery_warning &&
				!fileStatuses.get(path)?.recovery_warning &&
				!currentCommittedWarning(path),
		);
	}
	function videoCollisionRequest() {
		const options =
			organizeController.retryOptions ??
			(organizeController.hasApplyContext ? null : readApplyRecovery(jobId));
		if (options?.operation === 'organize') {
			const paths = failedApplyPaths('failed' in options ? options : null);
			const current = buildReviewOverrides();
			return {
				destination: options.destination,
				operation_mode: options.operationMode as ReviewApplyOverrides['operation_mode'],
				copy_only: options.organizeOperation !== 'move',
				link_mode:
					options.organizeOperation === 'hardlink'
						? ('hard' as const)
						: options.organizeOperation === 'softlink'
							? ('soft' as const)
							: undefined,
				retry_file_paths: paths,
				overrides: {
					...options.overrides,
					video_collision_policy: current.video_collision_policy,
					video_collision_decisions: Object.fromEntries(
						Object.entries(current.video_collision_decisions ?? {}).filter(([path]) =>
							paths.includes(path),
						),
					),
				},
			};
		}
		return {
			destination: destinationPath,
			operation_mode: getEffectiveOperationMode() as ReviewApplyOverrides['operation_mode'],
			copy_only: organizeOperation !== 'move',
			link_mode:
				organizeOperation === 'hardlink'
					? ('hard' as const)
					: organizeOperation === 'softlink'
						? ('soft' as const)
						: undefined,
			overrides: buildReviewOverrides(),
		};
	}
	function currentVideoCollisionSignature() {
		return JSON.stringify([
			jobId,
			job?.apply_generation,
			videoCollisionRequest(),
			job?.excluded,
			Object.values(job?.results ?? {}).map((result) => [result.file_path, result.revision]),
			config?.output,
		]);
	}
	function videoCollisionBlocked() {
		return (
			!isUpdateMode &&
			canOrganize &&
			getEffectiveOperationMode() !== 'metadata-artwork' &&
			(editedMovies.size > 0 ||
				!videoCollisionReport ||
				(videoCollisionPending && videoCollisionPendingJob === jobId) ||
				!!videoCollisionError ||
				videoCollisionReport.unresolved > 0 ||
				videoCollisionSignature !== currentVideoCollisionSignature())
		);
	}
	function setOrganizing(next: boolean) {
		if (next && !organizing) {
			// A preflight response belongs to the editable review phase, never the
			// running Apply (or a later retry). Invalidate synchronously, before
			// a queued promise callback can publish its stale report or error.
			videoCollisionEpoch += 1;
			videoCollisionPending = false;
			videoCollisionAttemptSignature = '';
			videoCollisionSignature = '';
		}
		organizing = next;
	}
	async function reviewVideoCollisions() {
		if (organizing || editedMovies.size > 0) return;
		const targetJobId = jobId;
		const epoch = ++videoCollisionEpoch;
		videoCollisionPendingJob = targetJobId;
		videoCollisionAttemptSignature = currentVideoCollisionSignature();
		videoCollisionPending = true;
		videoCollisionError = null;
		try {
			if (videoDecisionsJobId !== targetJobId) {
				videoDecisionsJobId = targetJobId;
				videoCollisionDecisions = {};
				if (browser) {
					const saved = sessionStorage.getItem(`javinizer.review.videoCollisions.${targetJobId}`);
					if (saved) {
						const parsed = JSON.parse(saved);
						if (validRecoveryOptions({ video_collision_decisions: parsed }))
							videoCollisionDecisions = parsed;
					}
				}
			}
			const signature = currentVideoCollisionSignature();
			videoCollisionAttemptSignature = signature;
			const report = await apiClient.reviewVideoCollisions(targetJobId, videoCollisionRequest());
			if (jobId !== targetJobId || epoch !== videoCollisionEpoch) return;
			videoCollisionReport = report;
			videoCollisionSignature = signature;
		} catch (error) {
			if (jobId === targetJobId && epoch === videoCollisionEpoch)
				videoCollisionError =
					error instanceof Error ? error.message : m.review_video_review_failed();
		} finally {
			if (epoch === videoCollisionEpoch) videoCollisionPending = false;
		}
	}
	async function decideVideoCollision(item: VideoCollision, policy: 'fail' | 'skip' | 'replace') {
		if (organizing) return;
		const selected = item.selected_source
			? videoCollisionReport?.items.find(
					(candidate) => candidate.source === item.selected_source && !candidate.selected_source,
				)
			: item;
		if (!selected) return;
		const next = { ...videoCollisionDecisions };
		if (policy === 'fail') delete next[selected.source];
		else
			next[selected.source] = {
				source: selected.source,
				destination: selected.destination,
				policy,
				review_token: selected.review_token ?? '',
			};
		videoCollisionDecisions = next;
		try {
			if (browser)
				sessionStorage.setItem(`javinizer.review.videoCollisions.${jobId}`, JSON.stringify(next));
		} catch {
			videoCollisionError = m.review_retry_storage_unavailable();
			return;
		}
		await reviewVideoCollisions();
	}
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
	let applyInvalid = $derived(
		(isUpdateMode || getEffectiveOperationMode() === 'metadata-artwork') && skipNfo && skipDownload,
	);

	let showImagePanelContent = $state(true);
	let showAllPreviewScreenshots = $state(false);

	let showPosterCropModal = $state(false);
	let showSourceViewerModal = $state(false);
	let showOutputPreviewModal = $state(false);
	let showImageManagerModal = $state(false);
	let posterCropLoadError = $state<string | null>(null);
	let cropSourceURL = $state('');
	let cropImageElement = $state<HTMLImageElement | null>(null);
	let cropMetrics = $state<PosterCropMetrics | null>(null);
	let cropBox = $state<PosterCropBox | null>(null);
	let maxPosterHeight = $state<number | null>(null);
	let cropDragState = $state<PosterCropDragState | null>(null);
	let cropApplying = $state(false);
	let posterPreviewOverrides = new SvelteMap<string, PosterPreviewOverride>();
	let posterCropStates = new SvelteMap<string, PosterCropState>();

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

	let availableScrapers: Scraper[] = $state([]);
	let scrapersProfileId: string | null = null;

	function activeScraperProfileId(targetJob: BatchJobResponse | null = job): string {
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
		const targetJobId = jobId;
		const targetGeneration = routeGeneration;
		const activeProfileId = activeScraperProfileId();
		if (availableScrapers.length > 0 && scrapersProfileId === activeProfileId) {
			return availableScrapers;
		}
		const loaded = activeProfileId
			? await apiClient.getScrapers(activeProfileId)
			: await apiClient.getScrapers();
		if (jobId !== targetJobId || routeGeneration !== targetGeneration) {
			return availableScrapers;
		}
		availableScrapers = loaded;
		scrapersProfileId = activeProfileId;
		return loaded;
	}

	async function tryLoadScrapersForActiveProfile(
		targetJobId: string,
		targetGeneration: number,
	): Promise<boolean> {
		try {
			await ensureScrapersForActiveProfile();
			return jobId === targetJobId && routeGeneration === targetGeneration;
		} catch {
			if (jobId === targetJobId && routeGeneration === targetGeneration) {
				toastStore.error(m.review_failed_to_load_scrapers());
			}
			return false;
		}
	}

	async function swapProfile(newProfileId: string) {
		if (!job || profileSwapDisabled) return;
		const targetJobId = jobId;
		const targetGeneration = routeGeneration;
		swappingProfile = true;
		try {
			const resp = await apiClient.updateBatchJobProfile(targetJobId, newProfileId);
			if (jobId !== targetJobId || routeGeneration !== targetGeneration) return;
			if (job && job.id === targetJobId) {
				acceptJobSnapshot({
					...job,
					profile_id: resp.profile_id || undefined,
					profile_name: resp.profile_name || undefined,
					profile_missing: false,
				});
			}
			availableScrapers = [];
			scrapersProfileId = null;
			videoCollisionEpoch += 1;
			videoCollisionPending = false;
			videoCollisionAttemptSignature = '';
			videoCollisionSignature = '';
			videoCollisionReport = null;
			videoCollisionError = null;
			void queryClient.invalidateQueries({ queryKey: ['batch-job', targetJobId] });
			void queryClient.invalidateQueries({ queryKey: ['batch-jobs'] });
			void queryClient.invalidateQueries({ queryKey: ['organize-preview', targetJobId] });
			void queryClient.invalidateQueries({ queryKey: ['profile-effective'] });
			toastStore.success(
				m.review_profile_swapped_toast({
					name: resp.profile_name || m.profile_default_option(),
				}),
			);
			const nextDest = resp.destination_dir?.trim() ?? '';
			if (nextDest && nextDest !== destinationPath.trim()) {
				suggestedProfileDestination = nextDest;
			} else {
				suggestedProfileDestination = null;
			}
		} catch (err) {
			if (jobId !== targetJobId || routeGeneration !== targetGeneration) return;
			toastStore.error(
				m.review_profile_swap_failed({
					error: err instanceof Error ? err.message : String(err),
				}),
			);
		} finally {
			if (jobId === targetJobId && routeGeneration === targetGeneration) {
				swappingProfile = false;
			}
		}
	}

	function useSuggestedProfileDestination() {
		if (!suggestedProfileDestination) return;
		destinationPath = suggestedProfileDestination;
		suggestedProfileDestination = null;
	}

	function dismissSuggestedProfileDestination() {
		suggestedProfileDestination = null;
	}
	let showRescrapeModal = $state(false);
	let rescrapeMovieId = $state('');
	let rescrapeResultId = $state('');
	let rescrapeSelectedScrapers: string[] = $state([]);
	let rescrapingStates = new SvelteMap<string, boolean>();
	let manualSearchMode = $state(false);
	let manualSearchInput = $state('');
	let rescrapeTargetResult = $state<FileResult | null>(null);

	let rescrapePreset: string | undefined = $state(undefined);
	let rescrapeScalarStrategy: ScalarStrategy = $state('prefer-nfo');
	let rescrapeArrayStrategy: ArrayStrategy = $state('merge');

	let bulkRescraping = $state(false);
	let bulkRescrapeProgress: { movie_id: string; status: string; error?: string }[] = $state([]);
	let bulkRescrapeMovieIds: string[] = $state([]);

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

	const creditGuidance = $derived(
		new Map(
			Array.from(fileStatuses.size > 0 ? fileStatuses : recoveredCreditStatuses).flatMap(
				([path, status]) => {
					const guidance = getCreditGuidance(path, status, job, movieGroups);
					return guidance ? [[path, guidance] as const] : [];
				},
			),
		),
	);
	let creditGuidanceFilePath = $state<string | null>(null);
	let creditGuidanceRequest = $state(0);
	function openCreditGuidance(filePath: string): boolean {
		if (creditWritesBlocked || pendingMovieSave !== null || organizing) return false;
		const guidance = creditGuidance.get(filePath);
		if (!guidance || guidance.movieIndex === null) return false;
		currentMovieIndex = guidance.movieIndex;
		viewMode = 'detail';
		creditGuidanceFilePath = filePath;
		creditGuidanceRequest += 1;
		return true;
	}

	const selection = createReviewSelectionModel({
		getMovieGroups: () => movieGroups,
		getEffectiveMovie,
		getCompletenessConfig: () => completenessConfig,
	});
	const { selectedMovieIds } = selection;
	const filteredMovieGroups = $derived(selection.filteredMovieGroups);

	const movieResults = $derived<FileResult[]>(movieGroups.map((g) => g.primaryResult));

	// Polling and reload can move a credit failure out of Movies. Preserve the
	// selected group when it remains, otherwise select a valid neighbour.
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

	function getEffectiveMovie(filePath: string, original: Movie | null | undefined): Movie | null {
		if (!original) return null;
		return editedMovies.get(filePath) || original;
	}

	function resolvePosterUrl(movie: Movie, filePath: string): string | undefined {
		return resolvePosterUrlPure(movie, filePath, posterPreviewOverrides, () =>
			BaseClient.getSessionID(),
		);
	}

	const displayPosterUrl = $derived<string | undefined>(
		(() => {
			if (!currentMovie || !currentResult) return undefined;
			return resolvePosterUrl(currentMovie, currentResult.file_path);
		})(),
	);

	let editedMovieKey = $derived.by(() => {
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
		const configured = job?.operation_mode_override || config?.output?.operation_mode || 'organize';
		if (configured === 'organize') {
			const srcDir = currentResult?.file_path
				? currentResult.file_path.substring(
						0,
						currentResult.file_path.replace(/\\/g, '/').lastIndexOf('/'),
					)
				: '';
			const destMatchesSrc =
				destinationPath.trim() !== '' && destinationPath.trim() === srcDir.trim();
			const noFolderFormat = !config?.output?.folder_format;
			const noSubfolderFormat =
				!config?.output?.subfolder_format || config.output.subfolder_format.length === 0;
			if (destMatchesSrc && noFolderFormat && noSubfolderFormat) {
				return 'in-place-norenamefolder';
			}
		}
		return configured;
	}

	function getCanOrganize(): boolean {
		if (isUpdateMode) return false;
		if (!config) return false;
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

	let previewEnabled = $derived.by(() => {
		if (!currentMovie) return false;
		if (organizeStatus === 'organizing') return false;
		const operationMode = getEffectiveOperationMode();
		const needsDestination = operationMode === 'organize';
		return needsDestination ? destinationPath.trim() !== '' : true;
	});

	const previewQuery = createQuery(() => {
		// Resolve the effective operation mode ONCE in this reactive callback so it
		// participates in the queryKey. getEffectiveOperationMode reads reactive
		// state not otherwise covered by the key (job.operation_mode_override,
		// config.output.operation_mode, folder/subfolder format); without it here a
		// config/override mode change with the other key parts unchanged would
		// reuse a stale preview. queryFn captures the same value as the key.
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

	let preview = $derived(previewQuery.data ?? null);
	let previewNeedsDestination = $derived(
		!!currentMovie && getEffectiveOperationMode() === 'organize' && !destinationPath.trim(),
	);

	const mutations = createReviewMutations({
		getJobId: activeJobId,
		isCurrentOperation: (candidateJobId, candidateGeneration) =>
			candidateJobId === jobId && candidateGeneration === routeGeneration,
		getRouteGeneration: () => activeGeneration(),
		getJob: () => job,
		setJob: (nextJob, expectedJobId = nextJob.id, expectedGeneration = routeGeneration) => {
			if (expectedJobId === jobId && expectedGeneration === routeGeneration && nextJob.id === jobId)
				acceptJobSnapshot(nextJob);
		},
		skipJobSync: () => {
			skipJobSync = true;
		},
		getEditedMovies: () => editedMovies,
		getCurrentResult: () => currentResult,
		getPosterPreviewOverrides: () => posterPreviewOverrides,
		getPosterCropStates: () => posterCropStates,
		getCropMetrics: () => cropMetrics,
		getCropBox: () => cropBox,
		getQueryClient: () => queryClient,
		onRefreshFailure: (error) => {
			collisionRefreshError = error instanceof Error ? error.message : m.review_refresh_error();
		},
		onRefreshSuccess: () => {
			collisionRefreshError = null;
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
			showPosterCropModal = show;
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
				// Omit max_poster_height when null OR undefined so a nullable crop
				// height is never serialized as `max_poster_height: null`.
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
		toastSuccess: (message, duration) => toastStore.success(message, duration),
		toastError: (message, duration) => toastStore.error(message, duration),
		clearEditStorage,
		clearEditedMovies,
		clearPosterPreviewOverrides,
	});

	function updateCurrentMovie(movie: Movie) {
		if (!currentResult?.movie) return;

		const isActuallyModified = !equal(movie, currentResult.movie);

		if (isActuallyModified) {
			// Post-HARDENING: delete-then-set re-inserts the entry at the tail,
			// so editedMovies iteration order reflects real edit recency —
			// multipart save dedupe picks the freshest sibling overlay (codex r11).
			editedMovies.delete(currentResult.file_path);
			editedMovies.set(currentResult.file_path, movie);

			if (
				movie.poster_url !== currentResult.movie?.poster_url ||
				movie.cropped_poster_url !== currentResult.movie?.cropped_poster_url
			) {
				posterPreviewOverrides.delete(currentResult.file_path);
			}
		} else {
			editedMovies.delete(currentResult.file_path);
		}
	}

	function resetCurrentMovie() {
		if (!currentResult?.movie) return;
		editedMovies.delete(currentResult.file_path);
	}

	async function bulkExcludeMovies() {
		if (selectedMovieIds.size === 0) return;
		const targetJobId = jobId;
		const targetGeneration = routeGeneration;
		const count = selectedMovieIds.size;
		const confirmed = await confirmDialog(
			m.review_exclude_movies_title(),
			m.review_exclude_movies_confirm({ count }),
			{ confirmLabel: m.review_exclude_label(), variant: 'danger' },
		);
		if (!confirmed) return;
		if (jobId !== targetJobId || routeGeneration !== targetGeneration) return;
		mutations.bulkExcludeMutation.mutate({
			jobId: targetJobId,
			generation: targetGeneration,
			resultIds: filteredMovieGroups
				.filter((g) => selectedMovieIds.has(g.movieId))
				.flatMap((g) => g.results.map((r) => r.result_id)),
		});
	}

	async function openBulkRescrapeModal() {
		if (selectedMovieIds.size === 0) return;
		const targetJobId = jobId;
		const targetGeneration = routeGeneration;
		if (!(await tryLoadScrapersForActiveProfile(targetJobId, targetGeneration))) return;
		rescrapeMovieId = '';
		bulkRescrapeMovieIds = Array.from(selectedMovieIds);
		rescrapeSelectedScrapers = availableScrapers.filter((s) => s.enabled).map((s) => s.name);
		manualSearchMode = false;
		manualSearchInput = '';
		rescrapePreset = undefined;
		rescrapeScalarStrategy = 'prefer-nfo';
		rescrapeArrayStrategy = 'merge';
		showRescrapeModal = true;
	}

	async function executeBulkRescrape(mode?: { showOfflineEvidence?: boolean }) {
		if (bulkRescrapeMovieIds.length === 0) return;
		const selectedScrapers = rescrapeSelectedScrapers;
		if (selectedScrapers.length === 0) {
			toastStore.error(m.review_select_at_least_one_scraper());
			return;
		}

		bulkRescraping = true;
		bulkRescrapeProgress = bulkRescrapeMovieIds.map((id) => ({ movie_id: id, status: 'pending' }));
		showRescrapeModal = false;

		const targetJobId = jobId;
		const targetGeneration = routeGeneration;
		try {
			const result = await runForJob(targetJobId, () =>
				mutations.bulkRescrapeMutation.mutateAsync({
					jobId: targetJobId,
					generation: targetGeneration,
					movieIds: bulkRescrapeMovieIds,
					showOfflineEvidence: mode?.showOfflineEvidence === true,
					selectedScrapers,
					preset: rescrapePreset,
					scalarStrategy: rescrapeScalarStrategy || undefined,
					arrayStrategy: rescrapeArrayStrategy || undefined,
				}),
			);

			if (jobId !== targetJobId || routeGeneration !== targetGeneration) return;
			bulkRescrapeProgress = result.results.map((r) => ({
				movie_id: r.movie_id,
				status: r.status,
				error: r.error,
			}));

			if (result.job && jobId === targetJobId) {
				skipJobSync = true;
				acceptJobSnapshot(JSON.parse(JSON.stringify(result.job)));
			}

			void queryClient.invalidateQueries({ queryKey: ['batch-job', targetJobId] });
		} catch (error) {
			if (jobId !== targetJobId || routeGeneration !== targetGeneration) return;
			const errorMessage = error instanceof Error ? error.message : String(error);
			toastStore.error(m.review_bulk_rescrape_failed({ error: errorMessage }));
		} finally {
			if (jobId === targetJobId && routeGeneration === targetGeneration) bulkRescraping = false;
		}
	}

	function clearPosterPreviewOverride() {
		if (!currentResult) return;
		posterPreviewOverrides.delete(currentResult.file_path);
	}

	// The scraped-image revert baseline. The backend populates the
	// poster-original group (OriginalPosterURL/OriginalCroppedPosterURL/
	// OriginalShouldCropPoster/OriginalCoverURL) at scrape + rescrape time, so
	// the authoritative baseline lives on the movie itself — reading it from
	// the movie (not a one-shot snapshot map) means it stays correct across an
	// in-review rescrape, where the snapshot maps would go stale and Reset
	// would restore the *prior* content's image. The `|| current` fallback
	// covers older movies persisted before the baseline was eagerly set.
	//
	// The fallback reads from the unedited loaded movie (`currentResult.movie`)
	// — NOT `currentMovie`, which may already be an `editedMovies` override.
	// Anchoring the fallback to the edited movie would make the baseline drift
	// with the edit, so Reset (which compares the edited `currentMovie` against
	// this baseline) would no-op incorrectly for legacy rows.
	const posterBaseline = $derived.by(() => {
		if (!currentResult || !currentResult.movie) return undefined;
		const loaded = currentResult.movie;
		return {
			poster_url: loaded.original_poster_url || loaded.poster_url || '',
			cropped_poster_url: loaded.original_cropped_poster_url || loaded.cropped_poster_url || '',
			should_crop_poster: loaded.original_should_crop_poster ?? loaded.should_crop_poster ?? false,
		};
	});

	const coverBaseline = $derived.by(() => {
		if (!currentResult || !currentResult.movie) return undefined;
		const loaded = currentResult.movie;
		return loaded.original_cover_url || loaded.cover_url || '';
	});

	// Whether the current movie has drifted from its scraped baseline — mirrors
	// resetPoster/resetCover's no-op guards so the Reset button is disabled
	// exactly when Reset would do nothing (UX: no "reset" when already at baseline).
	const canResetPoster = $derived.by(() => {
		if (!currentResult || !currentMovie) return false;
		const original = posterBaseline;
		if (!original) return false;
		// No scraped poster baseline AND no pending crop: nothing to restore.
		// Pending geometry alone makes Reset meaningful even for cover-fallback
		// movies (empty baseline poster_url) — it restores the scraped intent
		// and clears the crop.
		if (!original.poster_url && currentMovie.poster_crop_bounds == null) return false;
		return (
			currentMovie.poster_url !== original.poster_url ||
			currentMovie.cropped_poster_url !== original.cropped_poster_url ||
			currentMovie.should_crop_poster !== original.should_crop_poster ||
			// pending manual crop geometry is drift from the baseline even when
			// URL/intent fields happen to match it
			currentMovie.poster_crop_bounds != null
		);
	});

	const canResetCover = $derived.by(() => {
		if (!currentResult || !currentMovie) return false;
		const original = coverBaseline;
		if (original === undefined || original === '') return false;
		return currentMovie.cover_url !== original;
	});

	function resetPoster() {
		if (!currentResult || !currentMovie) return;

		const original = posterBaseline;
		if (!original) return;
		// see canResetPoster: pending geometry alone makes Reset meaningful
		if (!original.poster_url && currentMovie.poster_crop_bounds == null) return;

		const posterChanged =
			currentMovie.poster_url !== original.poster_url ||
			currentMovie.cropped_poster_url !== original.cropped_poster_url ||
			currentMovie.should_crop_poster !== original.should_crop_poster ||
			currentMovie.poster_crop_bounds != null;
		if (!posterChanged) return;

		// No restorable URL when the baseline is empty (cover-only fallback).
		if (original.poster_url !== '' && original.poster_url !== currentMovie.poster_url) {
			mutations.applyPosterFromUrl(currentResult!.result_id, original.poster_url);
		} else {
			updateCurrentMovie(
				// explicit null: the next save clears stored crop geometry on the
				// server (an omitted key would preserve it)
				clearCropGeometry({
					...currentMovie,
					cropped_poster_url: original.cropped_poster_url,
					should_crop_poster: original.should_crop_poster,
				}),
			);
			// Multipart: poster state is movie-wide and each part's save PATCHes
			// all parts — propagate the reset into sibling overlays too, or a
			// sibling's pending edit can out-race this part's save and restore
			// the geometry that was just cleared.
			if (job) {
				for (const fp of siblingResultFilePaths(
					job.results as Record<string, FileResult>,
					currentResult!.result_id,
				)) {
					if (fp === currentResult!.file_path) continue;
					const sibling = editedMovies.get(fp);
					if (sibling) {
						editedMovies.set(
							fp,
							clearCropGeometry({
								...sibling,
								poster_url: original.poster_url,
								cropped_poster_url: original.cropped_poster_url,
								should_crop_poster: original.should_crop_poster,
							}),
						);
					}
				}
			}
			clearPosterPreviewOverride();
		}
	}

	function resetCover() {
		if (!currentResult || !currentMovie) return;

		const original = coverBaseline;
		if (original === undefined || original === '') return;

		if (currentMovie.cover_url === original) return;

		updateCurrentMovie({ ...currentMovie, cover_url: original });
	}

	async function useScreenshotAsPoster(url: string) {
		if (!currentMovie || !currentResult) return;

		const confirmed = await confirmDialog(
			m.review_set_as_poster_title(),
			m.review_set_as_poster_confirm(),
		);

		if (!confirmed) return;

		clearPosterPreviewOverride();
		mutations.applyPosterFromUrl(currentResult!.result_id, url);
	}

	async function useScreenshotAsCover(url: string) {
		if (!currentMovie || !currentResult) return;

		const confirmed = await confirmDialog(
			m.review_set_as_cover_title(),
			m.review_set_as_cover_confirm(),
		);

		if (!confirmed) return;

		updateCurrentMovie({ ...currentMovie, cover_url: url });
	}

	function clearEditStorage() {
		if (!browser) return;
		sessionStorage.removeItem(editedMoviesStorageKey);
		sessionStorage.removeItem(posterPreviewOverridesStorageKey);
	}

	function clearEditedMovies() {
		editedMovies.clear();
	}

	function clearPosterPreviewOverrides() {
		posterPreviewOverrides.clear();
	}

	async function saveAllEdits() {
		if (pendingMovieSave || reviewRefreshBlocked()) return;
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
			// allSettled lets the mutation reconcile successful and rejected families.
			// A fresh baseline does not mean every edit was saved: callers must stop
			// before Apply when any family still needs an explicit save retry.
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
		setJob: (nextJob, expectedJobId = nextJob.id, expectedGeneration = routeGeneration) => {
			if (expectedJobId === jobId && expectedGeneration === routeGeneration && nextJob.id === jobId)
				acceptJobSnapshot(nextJob);
		},
		getDestinationPath: () => destinationPath,
		getOrganizeOperation: () => organizeOperation,
		getOperationMode: () => getEffectiveOperationMode(),
		getEditedMovies: () => editedMovies,
		saveAllEdits: async () => {
			await saveAllEdits();
			// A catalog refresh can fail while the pre-Apply save is in flight.
			// Reject inside the controller's handled path before it starts Apply.
			if (creditWritesBlocked) {
				throw Object.assign(
					new Error(creditMutationError ?? collisionRefreshError ?? m.common_loading()),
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
			// Monotonic high-water guard: the organize bar must never move backward
			// during a run. Aggregate progress-stream messages are already monotonic
			// (backend high-water mutex); this guards against any per-file message
			// that slips through the controller's bar-drive filter and out-of-order
			// delivery. An explicit 0 resets the bar for a fresh run
			// (prepareOrganizeRun -> setOrganizeProgress(0)); allow it through.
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
		toastSuccess: (message, duration) => toastStore.success(message, duration),
		toastError: (message, duration) => toastStore.error(message, duration),
		toastInfo: (message, duration) => toastStore.info(message, duration),
		recordApplyAccepted: (generation) => {
			committedWarningViews.clear();
			if (!currentApplyRecovery || currentApplyRecovery.jobId !== jobId) return;
			currentApplyRecovery.acceptedApplyGeneration = generation;
			writeOwnedApplyRecovery(currentApplyRecovery);
		},
		recordApplyFailure: (filePath, error) => {
			const recovery = currentApplyRecovery ?? readApplyRecovery(jobId);
			if (recovery) {
				recovery.failed[filePath] = error ?? 'Operation failed';
				writeOwnedApplyRecovery(recovery);
			}
		},
		recordApplySuccess: (filePath) => {
			rememberCommittedWarnings();
			const recovery = currentApplyRecovery ?? readApplyRecovery(jobId);
			if (recovery) {
				delete recovery.failed[filePath];
				if (!recovery.succeeded.includes(filePath)) recovery.succeeded.push(filePath);
				writeOwnedApplyRecovery(recovery);
			}
		},
		onApplyRejected: () => {
			videoCollisionSignature = '';
			videoCollisionAttemptSignature = '';
		},
		clearApplyRecovery: () => {
			currentApplyRecovery = null;
			failedRecoveryWrites.add(jobId);
			if (ownsRecoveryStorage(jobId)) clearApplyRecovery(jobId);
			recoveryWriteSnapshots.delete(jobId);
		},
		navigateBrowse: async (completedApplyGeneration) => {
			// Cleanup warnings may arrive after the controller scheduled its timer,
			// or while source validation awaits I/O. Keep either live or REST warning visible.
			const hasRecoveryWarning = () =>
				expectedOrganizeFilePaths.some(
					(path) =>
						!job?.excluded?.[path] &&
						(!!fileStatuses.get(path)?.recovery_warning ||
							!!job?.results?.[path]?.recovery_warning ||
							!!currentCommittedWarning(path)),
				);
			if (
				leavingReview ||
				disposed ||
				completedApplyGeneration === undefined ||
				job?.apply_generation !== completedApplyGeneration ||
				hasRecoveryWarning()
			)
				return;
			// Only successful automatic completion from Jobs requests this job's
			// source. Validate at return time, never by doing filesystem I/O on polls.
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
					// Missing/moved, inaccessible, or legacy sources retain last Browse.
					source = undefined;
				}
			}
			// The user may leave Review or switch jobs while validation is in flight.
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
		isCurrentOperation: (candidateJobId, candidateGeneration) =>
			candidateJobId === jobId && candidateGeneration === routeGeneration,
		getRouteGeneration: () => activeGeneration(),
		api: {
			getBatchJob: (nextJobId) => apiClient.getBatchJob(nextJobId, true),
			organizeBatchJob: (nextJobId, request) => apiClient.organizeBatchJob(nextJobId, request),
			updateBatchJob: (nextJobId, request) => apiClient.updateBatchJob(nextJobId, request),
		},
	});

	// View-only committed warnings are sticky within their admitted operation.
	// A same-generation warningless/Failed snapshot is not a cleanup receipt.
	const committedWarningViews = new SvelteMap<string, { generation: number; warning: string }>();
	function rememberCommittedWarnings() {
		const generation = organizeController.retryOptions?.acceptedApplyGeneration;
		if (generation === undefined || job?.id !== jobId || job.apply_generation !== generation)
			return;
		for (const path of expectedOrganizeFilePaths) {
			if (job.excluded?.[path]) continue;
			// A running N+1 snapshot can still contain N's unprocessed result.
			// Only terminal REST reconciliation or validated live success proves publication.
			const terminal = ['completed', 'organized', 'reverted', 'failed', 'cancelled'].includes(
				job.status,
			);
			const warning =
				fileStatuses.get(path)?.recovery_warning ||
				(terminal ? job.results?.[path]?.recovery_warning : undefined);
			if (!warning) continue;
			const previous = committedWarningViews.get(path);
			if (previous?.generation !== generation || previous.warning !== warning) {
				committedWarningViews.set(path, { generation, warning });
			}
		}
	}
	function acceptJobSnapshot(nextJob: BatchJobResponse | null) {
		invalidateScrapersIfProfileChanged(nextJob);
		job = reconcileJobSnapshot(job, nextJob);
		// Capture positive evidence at validated state ingress, even if another
		// same-generation snapshot replaces it before a render/effect flush.
		rememberCommittedWarnings();
	}
	$effect(() => {
		const jobGeneration = job?.apply_generation;
		const paths = expectedOrganizeFilePaths;
		const generation = organizeController.retryOptions?.acceptedApplyGeneration;
		untrack(() => {
			for (const [path, previous] of committedWarningViews) {
				if (
					!paths.includes(path) ||
					(generation !== undefined && previous.generation !== generation) ||
					(jobGeneration !== undefined && jobGeneration > previous.generation)
				)
					committedWarningViews.delete(path);
			}
		});
	});
	function currentCommittedWarning(path: string): string | undefined {
		const observation = committedWarningViews.get(path);
		const generation = organizeController.retryOptions?.acceptedApplyGeneration;
		return generation !== undefined &&
			observation?.generation === generation &&
			job?.id === jobId &&
			job?.apply_generation === generation &&
			expectedOrganizeFilePaths.includes(path) &&
			!job?.excluded?.[path]
			? observation.warning
			: undefined;
	}

	const rescrapeController = createRescrapeController({
		getJobId: activeJobId,
		isCurrentOperation: (candidateJobId, candidateGeneration) =>
			candidateJobId === jobId && candidateGeneration === routeGeneration,
		getRouteGeneration: () => activeGeneration(),
		getCurrentResult: () => rescrapeTargetResult ?? currentResult,
		getJob: () => job,
		setJob: (nextJob, expectedJobId = nextJob.id, expectedGeneration = routeGeneration) => {
			if (expectedJobId === jobId && expectedGeneration === routeGeneration && nextJob.id === jobId)
				acceptJobSnapshot(nextJob);
		},
		getEditedMovies: () => editedMovies,
		getAvailableScrapers: () => availableScrapers,
		setAvailableScrapers: (scrapers) => {
			availableScrapers = scrapers;
		},
		getRescrapeResultId: () => rescrapeResultId,
		setRescrapeResultId: (resultId) => {
			rescrapeResultId = resultId;
		},
		getSelectedScrapers: () => rescrapeSelectedScrapers,
		setSelectedScrapers: (scrapers) => {
			rescrapeSelectedScrapers = scrapers;
		},
		getManualSearchMode: () => manualSearchMode,
		setManualSearchMode: (manual) => {
			manualSearchMode = manual;
		},
		getManualSearchInput: () => manualSearchInput,
		setManualSearchInput: (input) => {
			manualSearchInput = input;
		},
		setShowRescrapeModal: (show) => {
			showRescrapeModal = show;
		},
		getRescrapePreset: () => rescrapePreset,
		setRescrapePreset: (preset) => {
			rescrapePreset = preset;
		},
		getRescrapeScalarStrategy: () => rescrapeScalarStrategy,
		setRescrapeScalarStrategy: (strategy) => {
			rescrapeScalarStrategy = strategy;
		},
		getRescrapeArrayStrategy: () => rescrapeArrayStrategy,
		setRescrapeArrayStrategy: (strategy) => {
			rescrapeArrayStrategy = strategy;
		},
		getRescrapingStates: () => rescrapingStates,
		toastSuccess: (message, duration) => toastStore.success(message, duration),
		toastError: (message, duration) => toastStore.error(message, duration),
		api: {
			getScrapers: () => ensureScrapersForActiveProfile(),
			rescrapeBatchMovie: (nextJobId, resultId, req) =>
				apiClient.rescrapeBatchMovie(nextJobId, resultId, req),
		},
	});

	const posterCropController = createPosterCropController({
		getBrowser: () => browser,
		getJobId: activeJobId,
		isCurrentOperation: (candidateJobId, candidateGeneration) =>
			candidateJobId === jobId && candidateGeneration === routeGeneration,
		getRouteGeneration: () => activeGeneration(),
		getCurrentMovie: () => currentMovie,
		getCurrentResult: () => currentResult,
		getShowPosterCropModal: () => showPosterCropModal,
		setShowPosterCropModal: (show) => {
			showPosterCropModal = show;
		},
		setPosterCropLoadError: (errorMessage) => {
			posterCropLoadError = errorMessage;
		},
		getCropSourceURL: () => cropSourceURL,
		setCropSourceURL: (url) => {
			cropSourceURL = url;
		},
		getCropImageElement: () => cropImageElement,
		setCropImageElement: (imageElement) => {
			cropImageElement = imageElement;
		},
		getCropMetrics: () => cropMetrics,
		setCropMetrics: (metrics) => {
			cropMetrics = metrics;
		},
		getCropBox: () => cropBox,
		setCropBox: (nextBox) => {
			cropBox = nextBox;
		},
		getMaxPosterHeight: () => maxPosterHeight,
		setMaxPosterHeight: (h) => {
			maxPosterHeight = h;
		},
		getCropDragState: () => cropDragState,
		setCropDragState: (state) => {
			cropDragState = state;
		},
		getPosterCropStates: () => posterCropStates,
		prepareCropAsset: async (sourceURL) => {
			const response = await fetch(sourceURL, {
				method: 'GET',
				credentials: 'same-origin',
				cache: 'no-store',
				headers: BaseClient.getSessionID() ? { 'X-Session-ID': BaseClient.getSessionID()! } : {},
			});
			if (!response.ok) {
				throw new Error('poster source request failed');
			}
			const rawRevision = response.headers.get('X-Poster-Revision');
			const fingerprint = (response.headers.get('X-Poster-Fingerprint') ?? '').toLowerCase();
			const revision = rawRevision === null ? Number.NaN : Number(rawRevision);
			if (!Number.isSafeInteger(revision) || revision < 0 || !/^[0-9a-f]{64}$/.test(fingerprint)) {
				throw new Error('poster source identity is unavailable');
			}
			const body = await response.blob();
			return {
				displayURL: URL.createObjectURL(body),
				identity: { revision, fingerprint },
			};
		},
		releaseCropAsset: (displayURL) => {
			if (displayURL.startsWith('blob:')) URL.revokeObjectURL(displayURL);
		},
		applyPosterFromUrlAsync: (resultId, url) => mutations.applyPosterFromUrlAsync(resultId, url),
		mutatePosterCropAsync: (mutationJobId, resultId, crop, maxPosterHeightArg, identity) => {
			return mutations.applyPosterCropAsync(
				mutationJobId,
				resultId,
				crop,
				maxPosterHeightArg,
				identity,
			);
		},
		setCropApplying: (applying) => {
			cropApplying = applying;
		},
	});

	const reviewPageController = createReviewPageController({
		getJob: () => job,
		getCurrentMovie: () => currentMovie,
		getCurrentResult: () => currentResult,
		getEditedMovies: () => editedMovies,
		getDestinationPath: () => destinationPath,
		setDestinationPath: (path) => {
			destinationPath = path;
		},
		getTempDestinationPath: () => tempDestinationPath,
		setTempDestinationPath: (path) => {
			tempDestinationPath = path;
		},
		setShowDestinationBrowser: (show) => {
			showDestinationBrowser = show;
		},
		setShowImageViewer: (show) => {
			showImageViewer = show;
		},
		setImageViewerImages: (images) => {
			imageViewerImages = images;
		},
		setImageViewerIndex: (index) => {
			imageViewerIndex = index;
		},
		setImageViewerTitle: (title) => {
			imageViewerTitle = title;
		},
		excludeMovie: (mutationJobId, resultId) => {
			mutations.excludeMovieMutation.mutate({
				jobId: mutationJobId,
				generation: activeGeneration(),
				resultId,
			});
		},
		api: {
			getPreviewImageURL: (url) => apiClient.getPreviewImageURL(url),
		},
	});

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
		bulkRescrapeMovieIds = [];
		rescrapeTargetResult = null;
		const group = movieGroups.find((g) => g.movieId === movieId);
		if (!group) {
			toastStore.error(m.review_unable_to_open_rescrape());
			return;
		}
		invalidateScrapersIfProfileChanged(job);
		await rescrapeController.openRescrapeModal(group.primaryResult.result_id);
	}

	async function openRescrapeModalForFailed(result: FileResult) {
		const targetJobId = jobId;
		const targetGeneration = routeGeneration;
		bulkRescrapeMovieIds = [];
		if (!(await tryLoadScrapersForActiveProfile(targetJobId, targetGeneration))) return;
		rescrapeTargetResult = result;
		rescrapeMovieId = result.movie_id;
		rescrapeResultId = result.result_id;
		rescrapeSelectedScrapers = availableScrapers.filter((s) => s.enabled).map((s) => s.name);
		manualSearchMode = true;
		manualSearchInput = '';
		rescrapePreset = undefined;
		rescrapeScalarStrategy = 'prefer-nfo';
		rescrapeArrayStrategy = 'merge';
		showRescrapeModal = true;
	}

	$effect(() => {
		if (!showRescrapeModal) {
			rescrapeTargetResult = null;
		}
	});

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
			overrides.video_collision_decisions = JSON.parse(JSON.stringify(videoCollisionDecisions));
		}
		return overrides;
	}

	function defaultApplyPaths(): string[] {
		// A retry list is a server-side subset. The main Apply action must still
		// include every reviewable file; Retry Failed supplies only failed paths.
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
		if (organizing || pendingMovieSave !== null || reviewRefreshBlocked()) return;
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
		if (organizing || pendingMovieSave !== null || reviewRefreshBlocked()) return;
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
		if (recoveryStorageError || organizing || pendingMovieSave !== null || reviewRefreshBlocked())
			return;
		const targetJobId = jobId;
		const currentOptions = organizeController.retryOptions;
		const recovery = organizeController.hasApplyContext ? null : readApplyRecovery(targetJobId);
		const options = currentOptions ?? recovery;
		// A failed row or apply_plan does not contain the original copy/link mode.
		// Only an exact accepted-generation receipt and its original options authorize retry.
		if (!options) return;
		const paths = failedApplyPaths(recovery);
		if (paths.length === 0) return;
		if (options?.operation === 'update') {
			await updateAll(options.updateOptions, paths, options.acceptedApplyGeneration);
			return;
		}
		if (options?.operation === 'organize') {
			if (videoCollisionBlocked()) await reviewVideoCollisions();
			if (
				jobId !== targetJobId ||
				job?.apply_generation !== options.acceptedApplyGeneration ||
				videoCollisionBlocked()
			)
				return;
			const overrides = videoCollisionRequest().overrides;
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

	let existingNfo = $state<ExistingNFOResponse | null>(null);
	let nfoDifferences = $state<FieldDifference[] | undefined>(undefined);
	let existingNfoTimer: ReturnType<typeof setTimeout> | undefined;
	let existingNfoGen = 0;
	let lastRouteJobId = teardownJobId;

	$effect(() => {
		const currentJobId = jobId;
		if (lastRouteJobId === currentJobId) return;
		const previousJobId = lastRouteJobId;
		lastRouteJobId = currentJobId;
		leavingReview = false;
		committedWarningViews.clear();
		if (previousJobId) cancelJobDetailQuery(previousJobId);
		routeGeneration += 1;
		pendingMovieSave = null;
		pendingCreditMutations.clear();
		creditMutationErrors.clear();
		collisionRefreshToken += 1;
		creditGuidanceFilePath = null;
		creditGuidanceRequest += 1;
		collisionRefreshPending = false;
		collisionRefreshError = null;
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
		if (existingNfoTimer) clearTimeout(existingNfoTimer);
		existingNfoGen += 1;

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
			showImageViewer = false;
			imageViewerImages = [];
			imageViewerIndex = 0;
			imageViewerTitle = undefined;
			showAllSidebarScreenshots = false;
			showFullSourcePath = false;
			showImagePanelContent = true;
			showAllPreviewScreenshots = false;
			showPosterCropModal = false;
			showSourceViewerModal = false;
			showOutputPreviewModal = false;
			showImageManagerModal = false;
			posterCropLoadError = null;
			cropSourceURL = '';
			cropImageElement = null;
			cropMetrics = null;
			cropBox = null;
			maxPosterHeight = null;
			cropDragState = null;
			cropApplying = false;
			posterCropStates.clear();
			availableScrapers = [];
			scrapersProfileId = null;
			swappingProfile = false;
			suggestedProfileDestination = null;
			showRescrapeModal = false;
			rescrapeMovieId = '';
			rescrapeResultId = '';
			rescrapeSelectedScrapers = [];
			rescrapingStates.clear();
			manualSearchMode = false;
			manualSearchInput = '';
			rescrapeTargetResult = null;
			rescrapePreset = undefined;
			rescrapeScalarStrategy = 'prefer-nfo';
			rescrapeArrayStrategy = 'merge';
			bulkRescraping = false;
			bulkRescrapeProgress = [];
			bulkRescrapeMovieIds = [];
			existingNfo = null;
			nfoDifferences = undefined;
		});

		if (browser) {
			const savedCrops = localStorage.getItem(posterCropStatesStorageKey);
			if (savedCrops) {
				try {
					const parsed = JSON.parse(savedCrops) as Record<string, PosterCropState>;
					untrack(() => {
						for (const [key, value] of Object.entries(parsed)) posterCropStates.set(key, value);
					});
				} catch {
					localStorage.removeItem(posterCropStatesStorageKey);
				}
			}
		}
	});

	$effect(() => {
		const loadedJob = job;
		// A local pending, rejected, or acknowledged attempt must not adopt disk
		// authority belonging to another tab or clear it using a cached snapshot.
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
		const jid = jobId;
		const rid = currentResult?.result_id;
		const gen = ++existingNfoGen;
		if (existingNfoTimer) clearTimeout(existingNfoTimer);
		if (!jid || !rid) {
			existingNfo = null;
			nfoDifferences = undefined;
			return;
		}
		existingNfo = null;
		nfoDifferences = undefined;
		existingNfoTimer = setTimeout(async () => {
			try {
				const resp = await apiClient.getExistingNFO(jid, rid);
				if (gen !== existingNfoGen) return;
				existingNfo = resp;
				nfoDifferences = resp.nfo_differences;
			} catch {
				if (gen !== existingNfoGen) return;
				existingNfo = null;
				nfoDifferences = undefined;
			}
		}, 200);
		return () => {
			if (existingNfoTimer) clearTimeout(existingNfoTimer);
		};
	});

	$effect(() => {
		currentMovieIndex;
		showFullSourcePath = false;
	});

	$effect(() => {
		if (!browser) return;
		localStorage.setItem(
			SHOW_FIELD_SCRAPER_SOURCES_KEY,
			showFieldScraperSources ? 'true' : 'false',
		);
	});

	$effect(() => {
		if (!browser) return;
		if (!viewModeInitialized) return;
		localStorage.setItem(VIEW_MODE_KEY, viewMode);
	});

	$effect(() => {
		if (!browser) return;
		if (posterCropStates.size === 0) return;
		const entries: Record<string, PosterCropState> = {};
		posterCropStates.forEach((v, k) => {
			entries[k] = v;
		});
		localStorage.setItem(posterCropStatesStorageKey, JSON.stringify(entries));
	});

	/**
	 * Restore editedMovies + posterPreviewOverrides from sessionStorage.
	 *
	 * MUST be declared BEFORE the persistence $effects (below) so it runs
	 * first on mount — otherwise the persistence effect's removeItem-
	 * when-empty branch (which fires its initial-mount run before this
	 * restore completes) destroys the sessionStorage entry before this
	 * restore reads it (the original 683b4a1e bug: every reload wiped
	 * in-progress edits because persistence's initial-mount run raced
	 * ahead of restore). $effect effects run in declaration order on
	 * the initial flush, so declaring this first guarantees the restore
	 * populates editedMovies before persistence's removeItem branch
	 * observes (the now-stale) size===0.
	 */
	$effect(() => {
		if (!browser) return;
		// Clear job-scoped state before restoring so edits/overrides from a
		// PREVIOUS jobId cannot leak into the new job. This effect's only reactive
		// dependencies are the jobId-derived storage keys, so it re-runs exactly
		// on mount (maps already empty — clear is a no-op) and on jobId change
		// (clears the prior job's in-memory entries before merging the new job's
		// saved ones). Untracked so the clear does not trip the persistence
		// effects' removeItem-when-empty branch mid-restore. Prior-job edits are
		// already safe in sessionStorage under the prior job's key (the
		// persistence effects wrote them on every edit).
		untrack(() => {
			editedMovies.clear();
			posterPreviewOverrides.clear();
		});
		const savedEditedMovies = sessionStorage.getItem(editedMoviesStorageKey);
		if (savedEditedMovies) {
			try {
				const parsed = JSON.parse(savedEditedMovies) as Record<string, Movie>;
				untrack(() => {
					for (const [k, v] of Object.entries(parsed)) {
						editedMovies.set(k, v);
					}
				});
			} catch {
				sessionStorage.removeItem(editedMoviesStorageKey);
			}
		}
		const savedOverrides = sessionStorage.getItem(posterPreviewOverridesStorageKey);
		if (savedOverrides) {
			try {
				const parsed = JSON.parse(savedOverrides) as Record<string, PosterPreviewOverride>;
				untrack(() => {
					for (const [k, v] of Object.entries(parsed)) {
						posterPreviewOverrides.set(k, v);
					}
				});
			} catch {
				sessionStorage.removeItem(posterPreviewOverridesStorageKey);
			}
		}
	});

	$effect(() => {
		if (!browser) return;
		if (editedMovies.size === 0) {
			sessionStorage.removeItem(editedMoviesStorageKey);
			return;
		}
		const entries: Record<string, Movie> = {};
		editedMovies.forEach((v, k) => {
			entries[k] = v;
		});
		sessionStorage.setItem(editedMoviesStorageKey, JSON.stringify(entries));
	});

	$effect(() => {
		if (!browser) return;
		if (posterPreviewOverrides.size === 0) {
			sessionStorage.removeItem(posterPreviewOverridesStorageKey);
			return;
		}
		const entries: Record<string, PosterPreviewOverride> = {};
		posterPreviewOverrides.forEach((v, k) => {
			entries[k] = v;
		});
		sessionStorage.setItem(posterPreviewOverridesStorageKey, JSON.stringify(entries));
	});

	$effect(() => {
		const unsubscribe = websocketStore.subscribe((ws) => {
			organizeController.handleWebSocketMessage(ws.messages.at(-1));
		});

		return unsubscribe;
	});

	onMount(() => {
		if (browser) {
			showFieldScraperSources = localStorage.getItem(SHOW_FIELD_SCRAPER_SOURCES_KEY) === 'true';
			const savedViewMode = localStorage.getItem(VIEW_MODE_KEY);
			const urlViewMode = urlParamToViewMode(
				new URL(window.location.href).searchParams.get(VIEW_MODE_URL_PARAM),
			);
			if (urlViewMode) {
				// An explicit ?view= param wins over storage and config: the URL is
				// user-authored state (shared link, refresh), so 'detail' IS restored
				// here even though it is not restored from localStorage below.
				viewMode = urlViewMode;
			} else if (
				savedViewMode === 'grid-cover' ||
				savedViewMode === 'grid-poster' ||
				savedViewMode === 'grid'
			) {
				viewMode = savedViewMode === 'grid' ? 'grid-poster' : savedViewMode;
			} else {
				// 'detail' is intentionally NOT restored from storage here, even
				// though it is a valid view mode. 'detail' is a transient drill-in
				// state reached by clicking a grid card (+page.svelte), not a list-
				// view preference. Restoring it would make the review list open in
				// detail view after a user drilled into one movie and navigated
				// away — the configured default (cfgDefault below) should govern
				// the initial list view instead. Only the grid variants persist as
				// genuine view-mode preferences.
				const cfgDefault = config?.webui?.default_review_view ?? 'grid-poster';
				if (
					cfgDefault === 'grid-cover' ||
					cfgDefault === 'grid-poster' ||
					cfgDefault === 'detail'
				) {
					viewMode = cfgDefault;
				} else {
					console.warn(
						`Invalid webui.default_review_view value "${cfgDefault}", falling back to "grid-poster"`,
					);
					viewMode = 'grid-poster';
				}
			}
			viewModeInitialized = true;
			const savedCrops = localStorage.getItem(posterCropStatesStorageKey);
			if (savedCrops) {
				try {
					const parsed = JSON.parse(savedCrops) as Record<string, PosterCropState>;
					untrack(() => {
						for (const [k, v] of Object.entries(parsed)) {
							posterCropStates.set(k, v);
						}
					});
				} catch {
					localStorage.removeItem(posterCropStatesStorageKey);
				}
			}

			// editedMovies + posterPreviewOverrides restore moved to a $effect
			// declared before the persistence $effects above — restore-on-mount
			// now runs as an $effect (in declaration order, before persistence)
			// so the persistence effect's initial-mount removeItem-when-empty
			// branch no longer destroys the entries before restore reads them.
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

	function reviewRefreshBlocked(): boolean {
		if (!creditWritesBlocked) return false;
		toastStore.warning(creditMutationError ?? collisionRefreshError ?? m.common_loading());
		return true;
	}

	const beginCreditMutation: BeginCreditMutation = (key, movieContentId) => {
		if (
			disposed ||
			organizing ||
			pendingMovieSave !== null ||
			pendingCreditMutations.size > 0 ||
			collisionRefreshPending
		)
			return null;
		const targetJobId = jobId;
		const targetGeneration = routeGeneration;
		const token = Symbol(key);
		let finished = false;
		const isCurrent = () =>
			!disposed && jobId === targetJobId && routeGeneration === targetGeneration;
		pendingCreditMutations.add(token);
		return {
			isCurrent,
			async finish(error) {
				if (finished || !isCurrent() || !pendingCreditMutations.has(token)) return;
				finished = true;
				try {
					if (error != null) {
						creditMutationErrors.set(
							key,
							error instanceof Error && error.message
								? error.message
								: m.editor_movie_name_update_failed(),
						);
					} else {
						creditMutationErrors.delete(key);
						await refreshAfterCollision(movieContentId);
					}
				} finally {
					if (isCurrent()) pendingCreditMutations.delete(token);
				}
			},
		};
	};

	async function refreshAfterCollision(movieContentId: string): Promise<void> {
		const targetJobId = jobId;
		const targetGeneration = routeGeneration;
		const refreshToken = ++collisionRefreshToken;
		const targetMovieKey = movieContentId.trim().toLowerCase();
		const baselineJob = job;
		const targetFilePaths = Object.entries(baselineJob?.results ?? {})
			.filter(([, result]) =>
				[result.movie_id, result.movie?.id, result.movie?.code, result.movie?.content_id].some(
					(value) => typeof value === 'string' && value.trim().toLowerCase() === targetMovieKey,
				),
			)
			.map(([filePath]) => filePath);
		collisionRefreshError = null;
		collisionRefreshPending = true;

		try {
			const refreshed = await jobQuery.refetch({ cancelRefetch: true });
			if (
				jobId !== targetJobId ||
				routeGeneration !== targetGeneration ||
				refreshToken !== collisionRefreshToken
			)
				return;
			if (refreshed.error) {
				collisionRefreshError =
					refreshed.error instanceof Error ? refreshed.error.message : m.review_refresh_error();
				return;
			}
			if (!refreshed.data || refreshed.data.id !== targetJobId) {
				collisionRefreshError = m.review_refresh_error();
				return;
			}

			const nextJob = JSON.parse(JSON.stringify(refreshed.data)) as BatchJobResponse;
			if (
				targetFilePaths.length > 0 &&
				!targetFilePaths.some((filePath) => nextJob.results[filePath])
			) {
				collisionRefreshError = m.review_refresh_error();
				return;
			}
			if (baselineJob) {
				// Rebase the latest local edits, including input received while this
				// request was pending, so stale credit snapshots cannot hide the
				// catalog change that this refresh has just confirmed.
				for (const [filePath, overlay] of editedMovies) {
					const nextResult = nextJob.results[filePath];
					if (!nextResult || !acceptsResultSnapshot(job?.results[filePath], nextResult)) continue;
					const baselineMovie = baselineJob.results[filePath]?.movie;
					const freshMovie = nextJob.results[filePath]?.movie;
					if (baselineMovie && freshMovie) {
						editedMovies.set(filePath, rebaseOverlayOntoMovie(baselineMovie, overlay, freshMovie));
					}
				}
			}
			if (
				jobId !== targetJobId ||
				routeGeneration !== targetGeneration ||
				refreshToken !== collisionRefreshToken
			)
				return;
			collisionRefreshError = null;
			skipJobSync = true;
			acceptJobSnapshot(nextJob);
		} catch (error) {
			if (
				jobId !== targetJobId ||
				routeGeneration !== targetGeneration ||
				refreshToken !== collisionRefreshToken
			)
				return;
			collisionRefreshError = error instanceof Error ? error.message : m.review_refresh_error();
		} finally {
			if (refreshToken === collisionRefreshToken) collisionRefreshPending = false;
		}
	}
	return {
		get videoCollisionReport() {
			return videoDecisionsJobId === jobId ? videoCollisionReport : null;
		},
		get videoCollisionPending() {
			return videoCollisionPending && videoCollisionPendingJob === jobId;
		},
		get videoCollisionError() {
			return editedMovies.size > 0 ? m.review_video_save_first() : videoCollisionError;
		},
		get videoCollisionBlocked() {
			return videoCollisionBlocked();
		},
		get videoCollisionDecisions() {
			return videoCollisionDecisions;
		},
		reviewVideoCollisions,
		decideVideoCollision,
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
			if (pendingCreditMutations.size > 0) return;
			const targetJobId = jobId;
			const targetGeneration = routeGeneration;
			if (recoveryStorageError && clearApplyRecovery(targetJobId)) recoveryStorageError = null;
			await refreshAfterCollision('');
			// An explicit reload accepts the authoritative saved state after an
			// ambiguous write failure, without discarding local movie drafts.
			if (jobId === targetJobId && routeGeneration === targetGeneration && !collisionRefreshError) {
				creditMutationErrors.clear();
			}
		},
		refreshAfterCollision,
		beginCreditMutation,
		get creditMutationError() {
			return creditMutationError;
		},
		get creditWritesBlocked() {
			return creditWritesBlocked;
		},
		get config() {
			return config;
		},
		get completenessConfig() {
			return completenessConfig;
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
			return showFieldScraperSources;
		},
		set showFieldScraperSources(v) {
			showFieldScraperSources = v;
		},
		get viewMode() {
			return viewMode;
		},
		set viewMode(v) {
			viewMode = v;
		},
		get viewModeInitialized() {
			return viewModeInitialized;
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
		openCreditGuidance,
		get creditGuidance() {
			return creditGuidance;
		},
		get creditGuidanceFilePath() {
			return creditGuidanceFilePath;
		},
		get creditGuidanceRequest() {
			return creditGuidanceRequest;
		},
		get displayedFileStatuses() {
			if (fileStatuses.size === 0) return organizing ? fileStatuses : recoveredApplyStatuses;
			let displayed: Map<string, FileStatus> | undefined;
			for (const path of expectedOrganizeFilePaths) {
				const warning = currentCommittedWarning(path);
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
			return showImageViewer;
		},
		set showImageViewer(v) {
			showImageViewer = v;
		},
		get imageViewerImages() {
			return imageViewerImages;
		},
		set imageViewerImages(v) {
			imageViewerImages = v;
		},
		get imageViewerIndex() {
			return imageViewerIndex;
		},
		set imageViewerIndex(v) {
			imageViewerIndex = v;
		},
		get imageViewerTitle() {
			return imageViewerTitle;
		},
		set imageViewerTitle(v) {
			imageViewerTitle = v;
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
			return showPosterCropModal;
		},
		set showPosterCropModal(v) {
			showPosterCropModal = v;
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
			return posterCropLoadError;
		},
		set posterCropLoadError(v) {
			posterCropLoadError = v;
		},
		get cropSourceURL() {
			return cropSourceURL;
		},
		set cropSourceURL(v) {
			cropSourceURL = v;
		},
		get cropImageElement() {
			return cropImageElement;
		},
		set cropImageElement(v) {
			cropImageElement = v;
		},
		get cropMetrics() {
			return cropMetrics;
		},
		set cropMetrics(v) {
			cropMetrics = v;
		},
		get cropBox() {
			return cropBox;
		},
		set cropBox(v) {
			cropBox = v;
		},
		get maxPosterHeight() {
			return maxPosterHeight;
		},
		set maxPosterHeight(v) {
			maxPosterHeight = v;
		},
		get cropDragState() {
			return cropDragState;
		},
		set cropDragState(v) {
			cropDragState = v;
		},
		get posterPreviewOverrides() {
			return posterPreviewOverrides;
		},
		get posterCropStates() {
			return posterCropStates;
		},
		get availableScrapers() {
			return availableScrapers;
		},
		set availableScrapers(v) {
			availableScrapers = v;
		},
		get showRescrapeModal() {
			return showRescrapeModal;
		},
		set showRescrapeModal(v) {
			showRescrapeModal = v;
		},
		get rescrapeMovieId() {
			return rescrapeMovieId;
		},
		set rescrapeMovieId(v) {
			rescrapeMovieId = v;
		},
		get rescrapeResultId() {
			return rescrapeResultId;
		},
		set rescrapeResultId(v) {
			rescrapeResultId = v;
		},
		get rescrapeSelectedScrapers() {
			return rescrapeSelectedScrapers;
		},
		set rescrapeSelectedScrapers(v) {
			rescrapeSelectedScrapers = v;
		},
		get rescrapingStates() {
			return rescrapingStates;
		},
		get manualSearchMode() {
			return manualSearchMode;
		},
		set manualSearchMode(v) {
			manualSearchMode = v;
		},
		get manualSearchInput() {
			return manualSearchInput;
		},
		set manualSearchInput(v) {
			manualSearchInput = v;
		},
		get rescrapePreset() {
			return rescrapePreset;
		},
		set rescrapePreset(v) {
			rescrapePreset = v;
		},
		get rescrapeScalarStrategy() {
			return rescrapeScalarStrategy;
		},
		set rescrapeScalarStrategy(v) {
			rescrapeScalarStrategy = v;
		},
		get rescrapeArrayStrategy() {
			return rescrapeArrayStrategy;
		},
		set rescrapeArrayStrategy(v) {
			rescrapeArrayStrategy = v;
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
			return existingNfo;
		},
		get nfoDifferences() {
			return nfoDifferences;
		},
		get canResetPoster() {
			return canResetPoster;
		},
		get canResetCover() {
			return canResetCover;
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
			return mutations.posterCropMutation.isPending || cropApplying;
		},
		bulkExcludeMutation: mutations.bulkExcludeMutation,
		bulkRescrapeMutation: mutations.bulkRescrapeMutation,
		resolvePosterUrl,
		getEffectiveMovie,
		getEffectiveOperationMode,
		updateCurrentMovie,
		resetCurrentMovie,
		resetPoster,
		resetCover,
		useScreenshotAsPoster,
		useScreenshotAsCover,
		saveAllEdits,
		get isSavingEdits() {
			return (
				pendingMovieSave !== null || pendingCreditMutations.size > 0 || collisionRefreshPending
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
			return bulkRescraping;
		},
		get bulkRescrapeProgress() {
			return bulkRescrapeProgress;
		},
		get bulkRescrapeMovieIds() {
			return bulkRescrapeMovieIds;
		},
		dismissBulkRescrapeProgress() {
			bulkRescrapeProgress = [];
		},
		openBulkRescrapeModal,
		executeBulkRescrape,
		organizeController,
		rescrapeController,
		posterCropController,
		reviewPageController,
		applyRescrapePreset,
		openRescrapeModal,
		openRescrapeModalForFailed,
		executeRescrape,
		organizeAll,
		updateAll,
		retryFailed,
		get profiles() {
			return profiles;
		},
		get swappingProfile() {
			return swappingProfile;
		},
		get profileSwapDisabled() {
			return profileSwapDisabled;
		},
		get suggestedProfileDestination() {
			return suggestedProfileDestination;
		},
		swapProfile,
		useSuggestedProfileDestination,
		dismissSuggestedProfileDestination,
	};
}
