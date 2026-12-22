import { untrack } from 'svelte';
import { SvelteMap, SvelteSet } from 'svelte/reactivity';
import type { BatchJobResponse, FileResult, Movie } from '$lib/api/types';
import { toastStore } from '$lib/stores/toast';
import { defineAccessors, defineGetters } from '$lib/stores/reactive';
import { getErrorMessage } from '$lib/utils';
import type { BeginCreditMutation } from '$lib/utils/credit-mutation';
import { getCreditGuidance } from '../logic/credit-guidance';
import type { FileStatus } from '../logic/organize-controller';
import { acceptsResultSnapshot } from './reconcile-job-snapshot';
import { rebaseOverlayOntoMovie } from './save-helpers';
import * as m from '$lib/paraglide/messages';

export interface ReviewCreditMovieGroup {
	movieId: string;
	results: FileResult[];
	primaryResult: FileResult;
}

export interface ReviewCreditSyncDeps {
	getJobId: () => string;
	getRouteGeneration: () => number;
	isDisposed: () => boolean;
	getJob: () => BatchJobResponse | null;
	getMovieGroups: () => ReviewCreditMovieGroup[];
	getFileStatuses: () => Map<string, FileStatus>;
	getRecoveredCreditStatuses: () => Map<string, FileStatus>;
	getExpectedOrganizeFilePaths: () => string[];
	getAcceptedApplyGeneration: () => number | undefined;
	getOrganizing: () => boolean;
	hasPendingMovieSave: () => boolean;
	getEditedMovies: () => Map<string, Movie>;
	refetchJob: () => Promise<{ data?: BatchJobResponse; error?: unknown }>;
	onAcceptRefreshedJob: (nextJob: BatchJobResponse) => void;
	onSelectMovieForGuidance: (movieIndex: number) => void;
}

export function createReviewCreditSync(deps: ReviewCreditSyncDeps) {
	let collisionRefreshError = $state<string | null>(null);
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

	const creditGuidance = $derived.by(() => {
		const live = deps.getFileStatuses();
		const source = live.size > 0 ? live : deps.getRecoveredCreditStatuses();
		const job = deps.getJob();
		const movieGroups = deps.getMovieGroups();
		return new Map(
			Array.from(source).flatMap(([path, status]) => {
				const guidance = getCreditGuidance(path, status, job, movieGroups);
				return guidance ? [[path, guidance] as const] : [];
			}),
		);
	});
	let creditGuidanceFilePath = $state<string | null>(null);
	let creditGuidanceRequest = $state(0);

	function openCreditGuidance(filePath: string): boolean {
		if (creditWritesBlocked || deps.hasPendingMovieSave() || deps.getOrganizing()) return false;
		const guidance = creditGuidance.get(filePath);
		if (!guidance || guidance.movieIndex === null) return false;
		deps.onSelectMovieForGuidance(guidance.movieIndex);
		creditGuidanceFilePath = filePath;
		creditGuidanceRequest += 1;
		return true;
	}

	const committedWarningViews = new SvelteMap<string, { generation: number; warning: string }>();

	function rememberCommittedWarnings() {
		const generation = deps.getAcceptedApplyGeneration();
		const job = deps.getJob();
		if (
			generation === undefined ||
			job?.id !== deps.getJobId() ||
			job.apply_generation !== generation
		)
			return;
		const fileStatuses = deps.getFileStatuses();
		for (const path of deps.getExpectedOrganizeFilePaths()) {
			if (job.excluded?.[path]) continue;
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

	$effect(() => {
		const jobGeneration = deps.getJob()?.apply_generation;
		const paths = deps.getExpectedOrganizeFilePaths();
		const generation = deps.getAcceptedApplyGeneration();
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
		const generation = deps.getAcceptedApplyGeneration();
		const job = deps.getJob();
		return generation !== undefined &&
			observation?.generation === generation &&
			job?.id === deps.getJobId() &&
			job?.apply_generation === generation &&
			deps.getExpectedOrganizeFilePaths().includes(path) &&
			!job?.excluded?.[path]
			? observation.warning
			: undefined;
	}

	function reviewRefreshBlocked(): boolean {
		if (!creditWritesBlocked) return false;
		toastStore.warning(creditMutationError ?? collisionRefreshError ?? m.common_loading());
		return true;
	}

	const beginCreditMutation: BeginCreditMutation = (key, movieContentId) => {
		if (
			deps.isDisposed() ||
			deps.getOrganizing() ||
			deps.hasPendingMovieSave() ||
			pendingCreditMutations.size > 0 ||
			collisionRefreshPending
		)
			return null;
		const targetJobId = deps.getJobId();
		const targetGeneration = deps.getRouteGeneration();
		const token = Symbol(key);
		let finished = false;
		const isCurrent = () =>
			!deps.isDisposed() &&
			deps.getJobId() === targetJobId &&
			deps.getRouteGeneration() === targetGeneration;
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
		const targetJobId = deps.getJobId();
		const targetGeneration = deps.getRouteGeneration();
		const refreshToken = ++collisionRefreshToken;
		const targetMovieKey = movieContentId.trim().toLowerCase();
		const baselineJob = deps.getJob();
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
			const refreshed = await deps.refetchJob();
			if (
				deps.getJobId() !== targetJobId ||
				deps.getRouteGeneration() !== targetGeneration ||
				refreshToken !== collisionRefreshToken
			)
				return;
			if (refreshed.error) {
				collisionRefreshError = getErrorMessage(refreshed.error, m.review_refresh_error());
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
				const editedMovies = deps.getEditedMovies();
				const currentJob = deps.getJob();
				for (const [filePath, overlay] of editedMovies) {
					const nextResult = nextJob.results[filePath];
					if (!nextResult || !acceptsResultSnapshot(currentJob?.results[filePath], nextResult))
						continue;
					const baselineMovie = baselineJob.results[filePath]?.movie;
					const freshMovie = nextJob.results[filePath]?.movie;
					if (baselineMovie && freshMovie) {
						editedMovies.set(filePath, rebaseOverlayOntoMovie(baselineMovie, overlay, freshMovie));
					}
				}
			}
			if (
				deps.getJobId() !== targetJobId ||
				deps.getRouteGeneration() !== targetGeneration ||
				refreshToken !== collisionRefreshToken
			)
				return;
			collisionRefreshError = null;
			deps.onAcceptRefreshedJob(nextJob);
		} catch (error) {
			if (
				deps.getJobId() !== targetJobId ||
				deps.getRouteGeneration() !== targetGeneration ||
				refreshToken !== collisionRefreshToken
			)
				return;
			collisionRefreshError = getErrorMessage(error, m.review_refresh_error());
		} finally {
			if (refreshToken === collisionRefreshToken) collisionRefreshPending = false;
		}
	}

	function resetForJob() {
		committedWarningViews.clear();
		pendingCreditMutations.clear();
		creditMutationErrors.clear();
		collisionRefreshToken += 1;
		creditGuidanceFilePath = null;
		creditGuidanceRequest += 1;
		collisionRefreshPending = false;
		collisionRefreshError = null;
	}

	const base = defineGetters(
		{
			clearCreditMutationErrors() {
				creditMutationErrors.clear();
			},
			clearCommittedWarnings() {
				committedWarningViews.clear();
			},
			openCreditGuidance,
			rememberCommittedWarnings,
			currentCommittedWarning,
			reviewRefreshBlocked,
			beginCreditMutation,
			refreshAfterCollision,
			resetForJob,
		},
		{
			collisionRefreshPending: () => collisionRefreshPending,
			pendingCreditMutationCount: () => pendingCreditMutations.size,
			creditMutationError: () => creditMutationError,
			creditWritesBlocked: () => creditWritesBlocked,
			creditGuidance: () => creditGuidance,
			creditGuidanceFilePath: () => creditGuidanceFilePath,
			creditGuidanceRequest: () => creditGuidanceRequest,
		},
	);
	return defineAccessors(base, {
		collisionRefreshError: [
			() => collisionRefreshError,
			(v: string | null) => (collisionRefreshError = v),
		],
	});
}
