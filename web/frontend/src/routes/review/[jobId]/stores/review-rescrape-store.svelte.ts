import * as m from '$lib/paraglide/messages';
import { SvelteMap } from 'svelte/reactivity';
import type {
	BatchJobResponse,
	BatchRescrapeResponse,
	BulkRescrapeResponse,
	FileResult,
	Movie,
	Scraper,
} from '$lib/api/types';
import { acceptsResultSnapshot } from './reconcile-job-snapshot';
import { siblingResultFilePaths } from './poster-crop-sync';

export type ScalarStrategy =
	| ''
	| 'prefer-nfo'
	| 'prefer-scraper'
	| 'preserve-existing'
	| 'fill-missing-only'
	| 'merge-arrays';

export type ArrayStrategy = '' | 'merge' | 'replace';

export interface ReviewRescrapeStoreDeps {
	getJobId: () => string;
	getCurrentResult: () => FileResult | undefined;
	getJob: () => BatchJobResponse | null;
	setJob: (job: BatchJobResponse, expectedJobId?: string, expectedGeneration?: number) => void;
	isCurrentOperation?: (jobId: string, generation: number) => boolean;
	getRouteGeneration?: () => number;
	getEditedMovies: () => Map<string, Movie>;
	getAvailableScrapers: () => Scraper[];
	setAvailableScrapers: (scrapers: Scraper[]) => void;
	prepareScrapers?: () => void;
	executeBulkRescrapeRequest?: (params: {
		jobId: string;
		generation: number;
		movieIds: string[];
		showOfflineEvidence: boolean;
		selectedScrapers: string[];
		preset: string | undefined;
		scalarStrategy: string | undefined;
		arrayStrategy: string | undefined;
	}) => Promise<BulkRescrapeResponse>;
	onBulkRescrapeComplete?: (result: BulkRescrapeResponse, targetJobId: string) => void;
	onRescrapeComplete?: (targetJobId: string, affectedFilePaths: string[]) => void;
	toastSuccess: (message: string, duration?: number) => void;
	toastError: (message: string, duration?: number) => void;
	api: {
		getScrapers: () => Promise<Scraper[]>;
		rescrapeBatchMovie: (
			jobId: string,
			movieId: string,
			req: {
				show_offline_evidence?: boolean;
				force?: boolean;
				selected_scrapers?: string[];
				manual_search_input?: string;
				preset?: 'conservative' | 'gap-fill' | 'aggressive';
				scalar_strategy?: Exclude<ScalarStrategy, ''>;
				array_strategy?: Exclude<ArrayStrategy, ''>;
			},
		) => Promise<BatchRescrapeResponse>;
	};
}

export function createReviewRescrapeStore(deps: ReviewRescrapeStoreDeps) {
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

	function setRescrapingState(movieId: string, value: boolean) {
		if (value) {
			rescrapingStates.set(movieId, true);
		} else {
			rescrapingStates.delete(movieId);
		}
	}

	function applyRescrapePreset(preset: 'conservative' | 'gap-fill' | 'aggressive') {
		rescrapePreset = preset;
		switch (preset) {
			case 'conservative':
				rescrapeScalarStrategy = 'preserve-existing';
				rescrapeArrayStrategy = 'merge';
				break;
			case 'gap-fill':
				rescrapeScalarStrategy = 'fill-missing-only';
				rescrapeArrayStrategy = 'merge';
				break;
			case 'aggressive':
				rescrapeScalarStrategy = 'prefer-scraper';
				rescrapeArrayStrategy = 'replace';
				break;
		}
	}

	async function ensureScrapersLoaded(
		targetJobId: string,
		targetGeneration: number,
		errorMessage: string,
	): Promise<boolean> {
		deps.prepareScrapers?.();
		if (deps.getAvailableScrapers().length === 0) {
			try {
				deps.setAvailableScrapers(await deps.api.getScrapers());
			} catch {
				if (!deps.isCurrentOperation || deps.isCurrentOperation(targetJobId, targetGeneration)) {
					deps.toastError(errorMessage);
				}
				return false;
			}
		}
		return !deps.isCurrentOperation || deps.isCurrentOperation(targetJobId, targetGeneration);
	}

	function prepareModal(options: {
		movieId?: string;
		resultId?: string;
		targetResult: FileResult | null;
		bulkMovieIds: string[];
		manualSearch: boolean;
		resetStrategies: boolean;
	}) {
		bulkRescrapeMovieIds = options.bulkMovieIds;
		rescrapeTargetResult = options.targetResult;
		if (options.movieId !== undefined) rescrapeMovieId = options.movieId;
		if (options.resultId !== undefined) rescrapeResultId = options.resultId;
		rescrapeSelectedScrapers = deps
			.getAvailableScrapers()
			.filter((scraper) => scraper.enabled)
			.map((scraper) => scraper.name);
		manualSearchMode = options.manualSearch;
		manualSearchInput = '';
		if (options.resetStrategies) {
			rescrapePreset = undefined;
			rescrapeScalarStrategy = 'prefer-nfo';
			rescrapeArrayStrategy = 'merge';
		}
		showRescrapeModal = true;
	}

	async function openRescrapeModal(resultId: string) {
		const targetJobId = deps.getJobId();
		const targetGeneration = deps.getRouteGeneration?.() ?? 0;
		bulkRescrapeMovieIds = [];
		const matchedResult =
			Object.values(deps.getJob()?.results ?? {}).find((r) => r.result_id === resultId) ?? null;
		rescrapeTargetResult = matchedResult;
		if (!(await ensureScrapersLoaded(targetJobId, targetGeneration, 'Failed to load scrapers'))) {
			return;
		}
		const refreshedMatch =
			Object.values(deps.getJob()?.results ?? {}).find((r) => r.result_id === resultId) ??
			matchedResult;
		prepareModal({
			movieId: refreshedMatch?.movie_id ?? '',
			resultId,
			targetResult: refreshedMatch,
			bulkMovieIds: [],
			manualSearch: false,
			resetStrategies: false,
		});
	}

	async function openBulkRescrapeModal(movieIds: string[]) {
		if (movieIds.length === 0) return;
		const targetJobId = deps.getJobId();
		const targetGeneration = deps.getRouteGeneration?.() ?? 0;
		if (
			!(await ensureScrapersLoaded(
				targetJobId,
				targetGeneration,
				m.review_failed_to_load_scrapers(),
			))
		) {
			return;
		}
		prepareModal({
			movieId: '',
			targetResult: null,
			bulkMovieIds: movieIds,
			manualSearch: false,
			resetStrategies: true,
		});
	}

	async function openRescrapeModalForFailed(result: FileResult) {
		const targetJobId = deps.getJobId();
		const targetGeneration = deps.getRouteGeneration?.() ?? 0;
		bulkRescrapeMovieIds = [];
		if (
			!(await ensureScrapersLoaded(
				targetJobId,
				targetGeneration,
				m.review_failed_to_load_scrapers(),
			))
		) {
			return;
		}
		prepareModal({
			movieId: result.movie_id,
			resultId: result.result_id,
			targetResult: result,
			bulkMovieIds: [],
			manualSearch: true,
			resetStrategies: true,
		});
	}

	async function executeBulkRescrape(mode?: { showOfflineEvidence?: boolean }) {
		if (bulkRescrapeMovieIds.length === 0) return;
		const selectedScrapers = rescrapeSelectedScrapers;
		if (selectedScrapers.length === 0) {
			deps.toastError(m.review_select_at_least_one_scraper());
			return;
		}
		if (!deps.executeBulkRescrapeRequest) return;

		bulkRescraping = true;
		bulkRescrapeProgress = bulkRescrapeMovieIds.map((id) => ({
			movie_id: id,
			status: 'pending',
		}));
		showRescrapeModal = false;

		const targetJobId = deps.getJobId();
		const targetGeneration = deps.getRouteGeneration?.() ?? 0;
		try {
			const result = await deps.executeBulkRescrapeRequest({
				jobId: targetJobId,
				generation: targetGeneration,
				movieIds: bulkRescrapeMovieIds,
				showOfflineEvidence: mode?.showOfflineEvidence === true,
				selectedScrapers,
				preset: rescrapePreset,
				scalarStrategy: rescrapeScalarStrategy || undefined,
				arrayStrategy: rescrapeArrayStrategy || undefined,
			});

			if (deps.isCurrentOperation && !deps.isCurrentOperation(targetJobId, targetGeneration)) {
				return;
			}
			bulkRescrapeProgress = result.results.map((r) => ({
				movie_id: r.movie_id,
				status: r.status,
				error: r.error,
			}));
			deps.onBulkRescrapeComplete?.(result, targetJobId);
		} catch (error) {
			if (deps.isCurrentOperation && !deps.isCurrentOperation(targetJobId, targetGeneration)) {
				return;
			}
			const errorMessage = error instanceof Error ? error.message : String(error);
			deps.toastError(m.review_bulk_rescrape_failed({ error: errorMessage }));
		} finally {
			if (!deps.isCurrentOperation || deps.isCurrentOperation(targetJobId, targetGeneration)) {
				bulkRescraping = false;
			}
		}
	}

	async function executeRescrape(mode?: {
		manualSearchMode: boolean;
		manualSearchInput: string;
		showOfflineEvidence?: boolean;
	}) {
		const selectedScrapers = rescrapeSelectedScrapers;
		if (selectedScrapers.length === 0) {
			deps.toastError('Please select at least one scraper');
			return;
		}

		const resultId = rescrapeResultId;
		const matchedById = resultId
			? Object.values(deps.getJob()?.results ?? {}).find((r) => r.result_id === resultId)
			: undefined;
		const currentResult = matchedById ?? rescrapeTargetResult ?? deps.getCurrentResult();
		if (!currentResult) {
			deps.toastError('No current movie to update');
			return;
		}

		const effectiveManualSearchMode = mode?.manualSearchMode ?? manualSearchMode;
		const effectiveManualSearchInput = mode?.manualSearchInput ?? manualSearchInput;

		if (effectiveManualSearchMode) {
			const input = effectiveManualSearchInput.trim();
			if (!input) {
				deps.toastError('Please enter a content ID, DVD ID, or URL');
				return;
			}
		}

		const effectiveResultId = resultId || currentResult.result_id;
		const operationJobId = deps.getJobId();
		const operationGeneration = deps.getRouteGeneration?.() ?? 0;
		setRescrapingState(effectiveResultId, true);

		try {
			const response = await deps.api.rescrapeBatchMovie(operationJobId, effectiveResultId, {
				force: true,
				...(mode?.showOfflineEvidence ? { show_offline_evidence: true } : {}),
				selected_scrapers: selectedScrapers,
				manual_search_input: effectiveManualSearchMode
					? effectiveManualSearchInput.trim()
					: undefined,
				preset: rescrapePreset as 'conservative' | 'gap-fill' | 'aggressive' | undefined,
				scalar_strategy:
					rescrapeScalarStrategy === ''
						? undefined
						: (rescrapeScalarStrategy as Exclude<ScalarStrategy, ''>),
				array_strategy:
					rescrapeArrayStrategy === ''
						? undefined
						: (rescrapeArrayStrategy as Exclude<ArrayStrategy, ''>),
			});

			if (deps.isCurrentOperation && !deps.isCurrentOperation(operationJobId, operationGeneration))
				return;

			const liveJob = deps.getJob();
			const liveResult = liveJob?.results[currentResult.file_path];
			if (
				liveJob?.id !== operationJobId ||
				!liveResult ||
				!acceptsResultSnapshot(liveResult, { ...currentResult, revision: response.revision })
			)
				return;

			const updatedMovie = response.movie;
			const affectedPathsSet = new Set<string>(
				siblingResultFilePaths(liveJob.results, currentResult.result_id),
			);
			if (currentResult.file_path) {
				affectedPathsSet.add(currentResult.file_path);
			}
			const resultToPath = new Map<string, string>(
				Object.entries(liveJob.results).map(([fp, r]) => [r.result_id, fp]),
			);
			if (response.revisions) {
				for (const rid of Object.keys(response.revisions)) {
					const fp = resultToPath.get(rid);
					if (fp) affectedPathsSet.add(fp);
				}
			}
			const affectedPaths = Array.from(affectedPathsSet);

			const newResults = { ...liveJob.results };
			for (const fp of affectedPaths) {
				const prev = newResults[fp];
				if (!prev) continue;
				const nextResult: FileResult = {
					...prev,
					status: 'completed',
					movie: updatedMovie,
					movie_id: updatedMovie?.id || prev.movie_id,
					error: undefined,
					error_code: undefined,
					recovery_warning: undefined,
					offline_evidence: response.offline_evidence,
					field_sources: response.field_sources ?? prev.field_sources,
					actress_sources: response.actress_sources ?? prev.actress_sources,
					translation_warning: response.translation_warning,
					translation_warning_code: response.translation_warning_code,
				};
				newResults[fp] = nextResult;
			}

			if (response.revisions && Object.keys(response.revisions).length > 0) {
				for (const [rid, revision] of Object.entries(response.revisions)) {
					const fp = resultToPath.get(rid);
					if (fp && newResults[fp]) {
						newResults[fp] = { ...newResults[fp], revision };
					}
				}
			} else if (
				response.revision !== undefined &&
				currentResult.file_path &&
				newResults[currentResult.file_path]
			) {
				newResults[currentResult.file_path] = {
					...newResults[currentResult.file_path],
					revision: response.revision,
				};
			}

			deps.setJob({ ...liveJob, results: newResults }, operationJobId, operationGeneration);

			const editedMovies = deps.getEditedMovies();
			for (const fp of affectedPaths) {
				if (editedMovies.has(fp)) {
					editedMovies.delete(fp);
				}
			}
			deps.onRescrapeComplete?.(operationJobId, affectedPaths);

			deps.toastSuccess(
				effectiveManualSearchMode
					? `Successfully scraped metadata for ${effectiveManualSearchInput.trim()}`
					: 'Successfully rescraped',
			);
			showRescrapeModal = false;
			rescrapeTargetResult = null;
		} catch (error) {
			if (deps.isCurrentOperation && !deps.isCurrentOperation(operationJobId, operationGeneration))
				return;
			const errorMessage = error instanceof Error ? error.message : JSON.stringify(error);
			deps.toastError(
				(effectiveManualSearchMode ? 'Manual search failed: ' : 'Rescrape failed: ') + errorMessage,
			);
		} finally {
			if (
				!deps.isCurrentOperation ||
				deps.isCurrentOperation(operationJobId, operationGeneration)
			) {
				setRescrapingState(effectiveResultId, false);
			}
		}
	}

	function resetForJob() {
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
	}

	return {
		get showRescrapeModal() {
			return showRescrapeModal;
		},
		set showRescrapeModal(v: boolean) {
			showRescrapeModal = v;
			if (!v) rescrapeTargetResult = null;
		},
		get rescrapeMovieId() {
			return rescrapeMovieId;
		},
		set rescrapeMovieId(v: string) {
			rescrapeMovieId = v;
		},
		get rescrapeResultId() {
			return rescrapeResultId;
		},
		set rescrapeResultId(v: string) {
			rescrapeResultId = v;
		},
		get rescrapeSelectedScrapers() {
			return rescrapeSelectedScrapers;
		},
		set rescrapeSelectedScrapers(v: string[]) {
			rescrapeSelectedScrapers = v;
		},
		get rescrapingStates() {
			return rescrapingStates;
		},
		get manualSearchMode() {
			return manualSearchMode;
		},
		set manualSearchMode(v: boolean) {
			manualSearchMode = v;
		},
		get manualSearchInput() {
			return manualSearchInput;
		},
		set manualSearchInput(v: string) {
			manualSearchInput = v;
		},
		get rescrapeTargetResult() {
			return rescrapeTargetResult;
		},
		get rescrapePreset() {
			return rescrapePreset;
		},
		set rescrapePreset(v: string | undefined) {
			rescrapePreset = v;
		},
		get rescrapeScalarStrategy() {
			return rescrapeScalarStrategy;
		},
		set rescrapeScalarStrategy(v: ScalarStrategy) {
			rescrapeScalarStrategy = v;
		},
		get rescrapeArrayStrategy() {
			return rescrapeArrayStrategy;
		},
		set rescrapeArrayStrategy(v: ArrayStrategy) {
			rescrapeArrayStrategy = v;
		},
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
		applyRescrapePreset,
		openRescrapeModal,
		openBulkRescrapeModal,
		openRescrapeModalForFailed,
		executeRescrape,
		executeBulkRescrape,
		resetForJob,
	};
}
