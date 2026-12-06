import { SvelteMap } from 'svelte/reactivity';
import type {
	BatchJobResponse,
	BatchRescrapeResponse,
	FileResult,
	Movie,
	Scraper,
} from '$lib/api/types';
import { acceptsResultSnapshot } from './reconcile-job-snapshot';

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

	async function openRescrapeModal(resultId: string) {
		const targetJobId = deps.getJobId();
		const targetGeneration = deps.getRouteGeneration?.() ?? 0;
		if (deps.getAvailableScrapers().length === 0) {
			try {
				deps.setAvailableScrapers(await deps.api.getScrapers());
			} catch {
				deps.toastError('Failed to load scrapers');
				return;
			}
		}
		if (deps.isCurrentOperation && !deps.isCurrentOperation(targetJobId, targetGeneration)) return;

		rescrapeResultId = resultId;
		rescrapeSelectedScrapers = deps
			.getAvailableScrapers()
			.filter((scraper) => scraper.enabled)
			.map((scraper) => scraper.name);
		manualSearchMode = false;
		manualSearchInput = '';
		showRescrapeModal = true;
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

		const currentResult = rescrapeTargetResult ?? deps.getCurrentResult();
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

		const resultId = rescrapeResultId;
		const operationJobId = deps.getJobId();
		const operationGeneration = deps.getRouteGeneration?.() ?? 0;
		setRescrapingState(resultId, true);

		try {
			const response = await deps.api.rescrapeBatchMovie(operationJobId, resultId, {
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
			if (deps.getJob() && currentResult.file_path) {
				const filePath = currentResult.file_path;
				const currentJob = deps.getJob()!;
				const newResults = { ...currentJob.results };
				newResults[filePath] = {
					...newResults[filePath],
					status: 'completed',
					movie: updatedMovie,
					offline_evidence: response.offline_evidence,
					field_sources: response.field_sources ?? newResults[filePath]?.field_sources,
					actress_sources: response.actress_sources ?? newResults[filePath]?.actress_sources,
					translation_warning: response.translation_warning,
					translation_warning_code: response.translation_warning_code,
					...(response.revision !== undefined ? { revision: response.revision } : {}),
				};
				deps.setJob({ ...currentJob, results: newResults }, operationJobId, operationGeneration);
			}

			const editedMovies = deps.getEditedMovies();
			if (editedMovies.has(currentResult.file_path)) {
				editedMovies.delete(currentResult.file_path);
			}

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
				setRescrapingState(resultId, false);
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
		set rescrapeTargetResult(v: FileResult | null) {
			rescrapeTargetResult = v;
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
		set bulkRescraping(v: boolean) {
			bulkRescraping = v;
		},
		get bulkRescrapeProgress() {
			return bulkRescrapeProgress;
		},
		set bulkRescrapeProgress(v: { movie_id: string; status: string; error?: string }[]) {
			bulkRescrapeProgress = v;
		},
		get bulkRescrapeMovieIds() {
			return bulkRescrapeMovieIds;
		},
		set bulkRescrapeMovieIds(v: string[]) {
			bulkRescrapeMovieIds = v;
		},
		dismissBulkRescrapeProgress() {
			bulkRescrapeProgress = [];
		},
		applyRescrapePreset,
		openRescrapeModal,
		executeRescrape,
		resetForJob,
	};
}
