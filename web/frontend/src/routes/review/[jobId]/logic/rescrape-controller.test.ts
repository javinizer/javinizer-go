import { describe, it, expect, vi } from 'vitest';
import {
	createReviewRescrapeStore,
	type ArrayStrategy,
	type ScalarStrategy,
} from '../stores/review-rescrape-store.svelte';
import type {
	BatchJobResponse,
	BatchRescrapeResponse,
	FileResult,
	Movie,
	Scraper,
} from '$lib/api/types';

const FILE_PATH = '/tmp/IPX-951.mp4';

function makeMovie(id: string): Movie {
	return { id, title: id } as Movie;
}

function makeResult(overrides: Partial<FileResult> = {}): FileResult {
	return {
		result_id: 'IPX-951',
		file_path: FILE_PATH,
		movie_id: 'IPX-951',
		status: 'completed',
		movie: makeMovie('IPX-951'),
		started_at: '2026-01-01T00:00:00Z',
		is_multi_part: false,
		part_number: 1,
		part_suffix: '',
		...overrides,
	};
}

function makeJob(result: FileResult): BatchJobResponse {
	return {
		id: 'job-1',
		status: 'completed',
		results: { [FILE_PATH]: result },
	} as unknown as BatchJobResponse;
}

interface DepsOverrides {
	currentResult?: FileResult;
	job?: BatchJobResponse;
	rescrapeResponse?: BatchRescrapeResponse;
}

function makeStore(overrides: DepsOverrides = {}) {
	const currentResult = overrides.currentResult ?? makeResult();
	let currentJob: BatchJobResponse | null = overrides.job ?? makeJob(currentResult);
	let editedMovies = new Map<string, Movie>();
	const calls = {
		setJob: [] as BatchJobResponse[],
		toastSuccess: [] as string[],
		toastError: [] as string[],
	};

	const deps = {
		getJobId: () => 'job-1',
		getCurrentResult: () => currentResult,
		getJob: () => currentJob,
		setJob: (job: BatchJobResponse, _expectedJobId?: string, _expectedGeneration?: number) => {
			calls.setJob.push(job);
			currentJob = job;
		},
		isCurrentOperation: (_id: string, _gen: number) => true,
		getRouteGeneration: () => 1,
		getEditedMovies: () => editedMovies,
		getAvailableScrapers: () => [{ name: 'stub', enabled: true } as Scraper],
		setAvailableScrapers: (_scrapers: Scraper[]) => {},
		toastSuccess: (message: string, _duration?: number) => {
			calls.toastSuccess.push(message);
		},
		toastError: (message: string, _duration?: number) => {
			calls.toastError.push(message);
		},
		api: {
			getScrapers: async () => [] as Scraper[],
			rescrapeBatchMovie: vi.fn().mockImplementation(async () => {
				if (!overrides.rescrapeResponse) {
					throw new Error('rescrapeResponse fixture required');
				}
				return overrides.rescrapeResponse;
			}),
		},
	};

	const store = createReviewRescrapeStore(deps);
	store.rescrapeResultId = 'IPX-951';
	store.rescrapeSelectedScrapers = ['stub'];
	store.rescrapeScalarStrategy = '' as ScalarStrategy;
	store.rescrapeArrayStrategy = '' as ArrayStrategy;

	return {
		store,
		deps,
		calls,
		setEditedMovies(next: Map<string, Movie>) {
			editedMovies = next;
		},
	};
}

describe('rescrape store translation-warning reconciliation', () => {
	it('replaces a stale warning with the warning produced by the rescrape', async () => {
		const stale = makeResult({
			translation_warning: 'Translation (Google Translate (free)): provider unavailable',
			translation_warning_code: 'unavailable',
		});
		const rescrapeResponse: BatchRescrapeResponse = {
			movie: makeMovie('IPX-951'),
			translation_warning:
				'Translation (Google Translate (free)): rate limited - retry later, switch provider, or configure paid mode/API key',
			translation_warning_code: 'rate_limited',
		};
		const { store, calls } = makeStore({
			currentResult: stale,
			job: makeJob(stale),
			rescrapeResponse,
		});

		await store.executeRescrape();

		expect(calls.toastError).toHaveLength(0);
		const updated = calls.setJob.at(-1)?.results[FILE_PATH];
		expect(updated?.translation_warning).toBe(rescrapeResponse.translation_warning);
		expect(updated?.translation_warning_code).toBe('rate_limited');
		expect(updated?.movie).toEqual(rescrapeResponse.movie);
		expect(updated?.status).toBe('completed');
	});

	it('surfaces a warning when the prior result was clean', async () => {
		const clean = makeResult();
		const rescrapeResponse: BatchRescrapeResponse = {
			movie: makeMovie('IPX-951'),
			translation_warning: 'Translation (openai): external service error',
			translation_warning_code: 'service_error',
		};
		const { store, calls } = makeStore({
			currentResult: clean,
			job: makeJob(clean),
			rescrapeResponse,
		});

		await store.executeRescrape();

		const updated = calls.setJob.at(-1)?.results[FILE_PATH];
		expect(updated?.translation_warning).toBe('Translation (openai): external service error');
		expect(updated?.translation_warning_code).toBe('service_error');
	});

	it('clears the stale warning when the rescrape was translation-clean', async () => {
		const stale = makeResult({
			translation_warning: 'Translation (Google Translate (free)): rate limited - retry later',
			translation_warning_code: 'rate_limited',
		});
		const rescrapeResponse: BatchRescrapeResponse = {
			movie: makeMovie('IPX-951'),
		};
		const { store, calls } = makeStore({
			currentResult: stale,
			job: makeJob(stale),
			rescrapeResponse,
		});

		await store.executeRescrape();

		const updated = calls.setJob.at(-1)?.results[FILE_PATH];
		expect(updated?.translation_warning).toBeUndefined();
		expect(updated?.translation_warning_code).toBeUndefined();
	});
});

describe('offline evidence operation and stale-response ownership', () => {
	const report = { outcome: 'evidence_available', admitted_at: 'stored', snapshot_digest: 'A' };

	it.each([undefined, false, true])(
		'sends only true operation evidence request (%s)',
		async (enabled) => {
			const { store, deps } = makeStore({ rescrapeResponse: { movie: makeMovie('IPX-951') } });
			await store.executeRescrape({
				manualSearchMode: false,
				manualSearchInput: '',
				showOfflineEvidence: enabled,
			});
			const request = deps.api.rescrapeBatchMovie.mock.calls[0][2];
			if (enabled) expect(request.show_offline_evidence).toBe(true);
			else expect(request).not.toHaveProperty('show_offline_evidence');
		},
	);

	it.each([false, true])(
		'fresh success replaces/clears old report presence=%s',
		async (present) => {
			const current = makeResult({ offline_evidence: report });
			const next = present ? { ...report, snapshot_digest: 'B' } : undefined;
			const { store, calls } = makeStore({
				currentResult: current,
				rescrapeResponse: { movie: makeMovie('IPX-951'), offline_evidence: next },
			});
			await store.executeRescrape();
			expect(calls.setJob.at(-1)?.results[FILE_PATH].offline_evidence).toEqual(next);
			expect(calls.setJob.at(-1)?.results[FILE_PATH].movie).not.toHaveProperty('offline_evidence');
		},
	);

	it('failed rescrape preserves the historical report', async () => {
		const { store, deps, calls } = makeStore({
			currentResult: makeResult({ offline_evidence: report }),
		});
		await store.executeRescrape();
		expect(calls.setJob).toHaveLength(0);
		expect(deps.getJob()?.results[FILE_PATH].offline_evidence).toEqual(report);
	});

	it.each([false, true])(
		'rejects delayed response before any side effect when newer evidence presence=%s',
		async (present) => {
			const { store, deps, calls, setEditedMovies } = makeStore({
				currentResult: makeResult({ revision: 1 }),
			});
			let deliver!: (value: BatchRescrapeResponse) => void;
			deps.api.rescrapeBatchMovie.mockImplementation(
				() =>
					new Promise<BatchRescrapeResponse>((resolve) => {
						deliver = resolve;
					}),
			);
			const edits = new Map([[FILE_PATH, makeMovie('Unsaved editor')]]);
			setEditedMovies(edits);
			store.showRescrapeModal = true;
			const pending = store.executeRescrape();
			const newer = makeJob(
				makeResult({ revision: 3, offline_evidence: present ? report : undefined }),
			);
			deps.setJob(newer);
			deliver({
				movie: makeMovie('Stale movie'),
				revision: 2,
				offline_evidence: present ? undefined : report,
			});
			await pending;
			expect(deps.getJob()).toBe(newer);
			expect(calls.setJob).toHaveLength(1);
			expect(edits.has(FILE_PATH)).toBe(true);
			expect(store.showRescrapeModal).toBe(true);
			expect(calls.toastSuccess).toHaveLength(0);
		},
	);

	it('rejects changed same-path result identity', async () => {
		const { store, deps, calls } = makeStore({ currentResult: makeResult({ revision: 1 }) });
		let deliver!: (value: BatchRescrapeResponse) => void;
		deps.api.rescrapeBatchMovie.mockImplementation(
			() =>
				new Promise<BatchRescrapeResponse>((resolve) => {
					deliver = resolve;
				}),
		);
		const pending = store.executeRescrape();
		const newer = makeJob(makeResult({ result_id: 'replacement', revision: 1 }));
		deps.setJob(newer);
		deliver({ movie: makeMovie('Wrong identity'), revision: 2 });
		await pending;
		expect(deps.getJob()).toBe(newer);
		expect(calls.toastSuccess).toHaveLength(0);
	});

	it('cannot cross a route A→B→A session boundary', async () => {
		const { store, deps, calls } = makeStore();
		let generation = 1;
		deps.getRouteGeneration = () => generation;
		deps.isCurrentOperation = (id: string, gen: number) => id === 'job-1' && gen === generation;
		let deliver!: (value: BatchRescrapeResponse) => void;
		deps.api.rescrapeBatchMovie.mockImplementation(
			() =>
				new Promise<BatchRescrapeResponse>((resolve) => {
					deliver = resolve;
				}),
		);
		const pending = store.executeRescrape();
		generation = 3;
		deliver({ movie: makeMovie('Old route'), revision: 2, offline_evidence: report });
		await pending;
		expect(calls.setJob).toHaveLength(0);
		expect(calls.toastSuccess).toHaveLength(0);
	});

	it('opens bulk and failed rescrape modals and executes bulk rescrape', async () => {
		const { store, deps, calls } = makeStore();
		const executeBulkRescrapeRequest = vi.fn().mockResolvedValue({
			results: [{ movie_id: 'IPX-951', status: 'completed' }],
		});
		const onBulkRescrapeComplete = vi.fn();
		const bulkStore = createReviewRescrapeStore({
			...deps,
			executeBulkRescrapeRequest,
			onBulkRescrapeComplete,
		});

		await bulkStore.openBulkRescrapeModal(['IPX-951']);
		expect(bulkStore.showRescrapeModal).toBe(true);
		expect(bulkStore.bulkRescrapeMovieIds).toEqual(['IPX-951']);
		expect(bulkStore.rescrapeSelectedScrapers).toEqual(['stub']);
		expect(bulkStore.manualSearchMode).toBe(false);

		await bulkStore.executeBulkRescrape({ showOfflineEvidence: true });
		expect(executeBulkRescrapeRequest).toHaveBeenCalledWith(
			expect.objectContaining({
				jobId: 'job-1',
				movieIds: ['IPX-951'],
				showOfflineEvidence: true,
				selectedScrapers: ['stub'],
			}),
		);
		expect(bulkStore.bulkRescraping).toBe(false);
		expect(bulkStore.bulkRescrapeProgress).toEqual([
			{ movie_id: 'IPX-951', status: 'completed', error: undefined },
		]);
		expect(onBulkRescrapeComplete).toHaveBeenCalledTimes(1);

		const failed = makeResult({ result_id: 'FAIL-1', movie_id: 'FAIL-1', status: 'failed' });
		await bulkStore.openRescrapeModalForFailed(failed);
		expect(bulkStore.showRescrapeModal).toBe(true);
		expect(bulkStore.manualSearchMode).toBe(true);
		expect(bulkStore.rescrapeTargetResult).toEqual(failed);
		expect(bulkStore.rescrapeResultId).toBe('FAIL-1');
		expect(bulkStore.bulkRescrapeMovieIds).toEqual([]);
		expect(calls.toastError).toHaveLength(0);
		expect(store.bulkRescraping).toBe(false);
	});

	it('reconciles multipart sibling revisions, movie_id, errors, overrides, and ignores navigation to another movie', async () => {
		const part1Path = '/tmp/IPX-951-pt1.mp4';
		const part2Path = '/tmp/IPX-951-pt2.mp4';
		const otherPath = '/tmp/OTHER-001.mp4';
		const part1 = makeResult({
			result_id: 'res-p1',
			file_path: part1Path,
			movie_id: 'OLD-951',
			status: 'failed',
			error: 'previous scrape error',
			error_code: 'credit_conflict',
			revision: 1,
			is_multi_part: true,
			part_number: 1,
		});
		const part2 = makeResult({
			result_id: 'res-p2',
			file_path: part2Path,
			movie_id: 'old-951',
			status: 'failed',
			error: 'previous scrape error',
			revision: 2,
			is_multi_part: true,
			part_number: 2,
		});
		const other = makeResult({
			result_id: 'res-other',
			file_path: otherPath,
			movie_id: 'OTHER-001',
			revision: 5,
		});
		let currentJob: BatchJobResponse = {
			id: 'job-1',
			status: 'completed',
			results: {
				[part1Path]: part1,
				[part2Path]: part2,
				[otherPath]: other,
			},
		} as unknown as BatchJobResponse;
		const editedMovies = new Map<string, Movie>([
			[part1Path, makeMovie('OLD-951')],
			[part2Path, makeMovie('OLD-951')],
			[otherPath, makeMovie('OTHER-001')],
		]);
		const onRescrapeComplete = vi.fn();
		const rescrapedMovie = makeMovie('IPX-951');
		const store = createReviewRescrapeStore({
			getJobId: () => 'job-1',
			getCurrentResult: () => other,
			getJob: () => currentJob,
			setJob: (job) => {
				currentJob = job;
			},
			isCurrentOperation: () => true,
			getRouteGeneration: () => 1,
			getEditedMovies: () => editedMovies,
			getAvailableScrapers: () => [{ name: 'stub', enabled: true } as Scraper],
			setAvailableScrapers: () => {},
			onRescrapeComplete,
			toastSuccess: vi.fn(),
			toastError: vi.fn(),
			api: {
				getScrapers: async () => [{ name: 'stub', enabled: true } as Scraper],
				rescrapeBatchMovie: vi.fn().mockResolvedValue({
					movie: rescrapedMovie,
					revision: 3,
					revisions: { 'res-p1': 3, 'res-p2': 4 },
				}),
			},
		});

		await store.openRescrapeModal('res-p1');
		await store.executeRescrape();

		expect(currentJob.results[part1Path].movie).toEqual(rescrapedMovie);
		expect(currentJob.results[part1Path].movie_id).toBe('IPX-951');
		expect(currentJob.results[part1Path].revision).toBe(3);
		expect(currentJob.results[part1Path].error).toBeUndefined();
		expect(currentJob.results[part1Path].error_code).toBeUndefined();
		expect(currentJob.results[part2Path].movie).toEqual(part2.movie);
		expect(currentJob.results[part2Path].movie_id).toBe('old-951');
		expect(currentJob.results[part2Path].status).toBe('failed');
		expect(currentJob.results[part2Path].revision).toBe(4);
		expect(currentJob.results[part2Path].error).toBe('previous scrape error');
		expect(currentJob.results[otherPath].movie_id).toBe('OTHER-001');
		expect(editedMovies.has(part1Path)).toBe(false);
		expect(editedMovies.has(part2Path)).toBe(true);
		expect(editedMovies.has(otherPath)).toBe(true);
		expect(onRescrapeComplete).toHaveBeenCalledWith('job-1', [part1Path]);
	});
});
