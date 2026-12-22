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
import { deferred, makeBatchJob, makeFileResult, makeMovie } from '$lib/test-fixtures';

const FILE_PATH = '/tmp/IPX-951.mp4';
const makeResult = (overrides: Partial<FileResult> = {}): FileResult =>
	makeFileResult({
		result_id: 'IPX-951',
		file_path: FILE_PATH,
		movie_id: 'IPX-951',
		movie: makeMovie({ id: 'IPX-951', title: 'IPX-951' }),
		part_number: 1,
		...overrides,
	});
const makeJob = (result: FileResult) => makeBatchJob({ results: { [FILE_PATH]: result } });

function makeStore(
	overrides: {
		currentResult?: FileResult;
		job?: BatchJobResponse;
		rescrapeResponse?: BatchRescrapeResponse;
	} = {},
) {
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
		setJob: (job: BatchJobResponse) => {
			calls.setJob.push(job);
			currentJob = job;
		},
		isCurrentOperation: (_id: string, _gen: number) => true,
		getRouteGeneration: () => 1,
		getEditedMovies: () => editedMovies,
		getAvailableScrapers: () => [{ name: 'stub', enabled: true } as Scraper],
		setAvailableScrapers: () => {},
		toastSuccess: (m: string) => calls.toastSuccess.push(m),
		toastError: (m: string) => calls.toastError.push(m),
		api: {
			getScrapers: async () => [] as Scraper[],
			rescrapeBatchMovie: vi.fn().mockImplementation(async () => {
				if (!overrides.rescrapeResponse) throw new Error('rescrapeResponse fixture required');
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
		setEditedMovies: (m: Map<string, Movie>) => {
			editedMovies = m;
		},
	};
}

describe('rescrape store reconciliation, offline evidence, and multipart handling', () => {
	const report = {
		outcome: 'evidence_available' as const,
		admitted_at: 'stored',
		snapshot_digest: 'A',
		observations: [],
	};

	it.each([
		[
			'replaces stale warning',
			{ translation_warning: 'old', translation_warning_code: 'unavailable' as const },
			{ translation_warning: 'rate limited', translation_warning_code: 'rate_limited' as const },
			'rate limited',
			'rate_limited',
		],
		[
			'surfaces new warning on clean result',
			{},
			{ translation_warning: 'service error', translation_warning_code: 'service_error' as const },
			'service error',
			'service_error',
		],
		[
			'clears stale warning on clean rescrape',
			{ translation_warning: 'old', translation_warning_code: 'rate_limited' as const },
			{},
			undefined,
			undefined,
		],
	])('translation warning: %s', async (_name, prior, reply, wantWarn, wantCode) => {
		const res = makeResult(prior);
		const { store, calls } = makeStore({
			currentResult: res,
			job: makeJob(res),
			rescrapeResponse: { movie: makeMovie({ id: 'IPX-951', title: 'IPX-951' }), ...reply },
		});
		await store.executeRescrape();
		expect(calls.toastError).toHaveLength(0);
		const updated = calls.setJob.at(-1)?.results[FILE_PATH];
		expect(updated?.translation_warning).toBe(wantWarn);
		expect(updated?.translation_warning_code).toBe(wantCode);
		expect(updated?.status).toBe('completed');
	});

	it.each([undefined, false, true])(
		'serializes only explicit evidence opt-in (%s)',
		async (enabled) => {
			const { store, deps } = makeStore({
				rescrapeResponse: { movie: makeMovie({ id: 'IPX-951' }) },
			});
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
		'fresh success replaces/clears evidence (present=%s) and failure preserves it',
		async (present) => {
			const next = present ? { ...report, snapshot_digest: 'B' } : undefined;
			const ok = makeStore({
				currentResult: makeResult({ offline_evidence: report }),
				rescrapeResponse: { movie: makeMovie({ id: 'IPX-951' }), offline_evidence: next },
			});
			await ok.store.executeRescrape();
			expect(ok.calls.setJob.at(-1)?.results[FILE_PATH].offline_evidence).toEqual(next);
			expect(ok.calls.setJob.at(-1)?.results[FILE_PATH].movie).not.toHaveProperty(
				'offline_evidence',
			);

			const fail = makeStore({ currentResult: makeResult({ offline_evidence: report }) });
			await fail.store.executeRescrape();
			expect(fail.calls.setJob).toHaveLength(0);
			expect(fail.deps.getJob()?.results[FILE_PATH].offline_evidence).toEqual(report);
		},
	);

	it.each([false, true])(
		'rejects delayed response when newer evidence presence=%s',
		async (present) => {
			const { store, deps, calls, setEditedMovies } = makeStore({
				currentResult: makeResult({ revision: 1 }),
			});
			const req = deferred<BatchRescrapeResponse>();
			deps.api.rescrapeBatchMovie.mockReturnValue(req.promise);
			const edits = new Map([[FILE_PATH, makeMovie({ id: 'Unsaved' })]]);
			setEditedMovies(edits);
			store.showRescrapeModal = true;
			const pending = store.executeRescrape();
			const newer = makeJob(
				makeResult({ revision: 3, offline_evidence: present ? report : undefined }),
			);
			deps.setJob(newer);
			req.resolve({
				movie: makeMovie({ id: 'Stale' }),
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

	it('rejects changed same-path identity and cross-route generation responses', async () => {
		const h1 = makeStore({ currentResult: makeResult({ revision: 1 }) });
		const req1 = deferred<BatchRescrapeResponse>();
		h1.deps.api.rescrapeBatchMovie.mockReturnValue(req1.promise);
		const p1 = h1.store.executeRescrape();
		const replacement = makeJob(makeResult({ result_id: 'replacement', revision: 1 }));
		h1.deps.setJob(replacement);
		req1.resolve({ movie: makeMovie({ id: 'Wrong' }), revision: 2 });
		await p1;
		expect(h1.deps.getJob()).toBe(replacement);
		expect(h1.calls.toastSuccess).toHaveLength(0);

		const h2 = makeStore();
		let generation = 1;
		h2.deps.getRouteGeneration = () => generation;
		h2.deps.isCurrentOperation = (id: string, gen: number) => id === 'job-1' && gen === generation;
		const req2 = deferred<BatchRescrapeResponse>();
		h2.deps.api.rescrapeBatchMovie.mockReturnValue(req2.promise);
		const p2 = h2.store.executeRescrape();
		generation = 3;
		req2.resolve({ movie: makeMovie({ id: 'Old' }), revision: 2, offline_evidence: report });
		await p2;
		expect(h2.calls.setJob).toHaveLength(0);
		expect(h2.calls.toastSuccess).toHaveLength(0);
	});

	it('opens bulk/failed modals, runs bulk rescrape, and reconciles multipart sibling revisions', async () => {
		const { deps, calls } = makeStore();
		const executeBulkRescrapeRequest = vi
			.fn()
			.mockResolvedValue({ results: [{ movie_id: 'IPX-951', status: 'completed' }] });
		const onBulkRescrapeComplete = vi.fn();
		const bulkStore = createReviewRescrapeStore({
			...deps,
			executeBulkRescrapeRequest,
			onBulkRescrapeComplete,
		});

		await bulkStore.openBulkRescrapeModal(['IPX-951']);
		expect(bulkStore.showRescrapeModal).toBe(true);
		expect(bulkStore.bulkRescrapeMovieIds).toEqual(['IPX-951']);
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
		expect(bulkStore.manualSearchMode).toBe(true);
		expect(bulkStore.rescrapeTargetResult).toEqual(failed);
		expect(calls.toastError).toHaveLength(0);

		const [p1Path, p2Path, otherPath] = [
			'/tmp/IPX-951-pt1.mp4',
			'/tmp/IPX-951-pt2.mp4',
			'/tmp/OTHER-001.mp4',
		];
		const part1 = makeResult({
			result_id: 'res-p1',
			file_path: p1Path,
			movie_id: 'OLD-951',
			status: 'failed',
			error: 'prev',
			error_code: 'credit_conflict',
			revision: 1,
			is_multi_part: true,
			part_number: 1,
		});
		const part2 = makeResult({
			result_id: 'res-p2',
			file_path: p2Path,
			movie_id: 'old-951',
			status: 'failed',
			error: 'prev',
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
		let job = makeBatchJob({ results: { [p1Path]: part1, [p2Path]: part2, [otherPath]: other } });
		const edited = new Map([
			[p1Path, makeMovie({ id: 'OLD-951' })],
			[p2Path, makeMovie({ id: 'OLD-951' })],
			[otherPath, makeMovie({ id: 'OTHER-001' })],
		]);
		const onRescrapeComplete = vi.fn();
		const rescraped = makeMovie({ id: 'IPX-951', title: 'IPX-951' });
		const mpStore = createReviewRescrapeStore({
			...deps,
			getCurrentResult: () => other,
			getJob: () => job,
			setJob: (j) => {
				job = j;
			},
			getEditedMovies: () => edited,
			onRescrapeComplete,
			api: {
				getScrapers: async () => [{ name: 'stub', enabled: true } as Scraper],
				rescrapeBatchMovie: vi.fn().mockResolvedValue({
					movie: rescraped,
					revision: 3,
					revisions: { 'res-p1': 3, 'res-p2': 4 },
				}),
			},
		});
		await mpStore.openRescrapeModal('res-p1');
		await mpStore.executeRescrape();
		expect(job.results[p1Path]).toMatchObject({
			movie: rescraped,
			movie_id: 'IPX-951',
			revision: 3,
			error: undefined,
			error_code: undefined,
		});
		expect(job.results[p2Path]).toMatchObject({
			movie_id: 'old-951',
			status: 'failed',
			revision: 4,
			error: 'prev',
		});
		expect(job.results[otherPath].movie_id).toBe('OTHER-001');
		expect([...edited.keys()]).toEqual([p2Path, otherPath]);
		expect(onRescrapeComplete).toHaveBeenCalledWith('job-1', [p1Path]);
	});
});
