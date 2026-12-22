import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { createOrganizeController } from './organize-controller';
import type {
	BatchJobResponse,
	FileResult,
	Movie,
	ProgressMessage,
	UpdateRequest,
	ReviewApplyOverrides,
} from '$lib/api/types';
import { deferred, makeBatchJob, makeFileResult } from '$lib/test-fixtures';

interface DepsOverrides {
	jobId?: string;
	job?: BatchJobResponse | null;
	isUpdateMode?: boolean;
	organizeBatchJob?: (...args: any[]) => Promise<any>;
	updateBatchJob?: (jobId: string, request?: UpdateRequest) => Promise<void>;
	clearApplyRecovery?: () => void;
}

const makeJob = (status: string, extra: Partial<BatchJobResponse> = {}): BatchJobResponse =>
	makeBatchJob({
		status,
		total_files: 1,
		completed: 1,
		destination: '/out',
		apply_generation: 0,
		...extra,
	});

const wsMsg = (overrides: Partial<ProgressMessage> = {}): ProgressMessage => ({
	job_id: 'job-1',
	file_index: 0,
	file_path: '',
	status: 'pending',
	progress: 0,
	message: '',
	...overrides,
});

function makeDeps(overrides: DepsOverrides = {}) {
	let currentJob: BatchJobResponse | null =
		overrides.job === undefined ? makeJob('organizing') : overrides.job;
	const fileStatuses = new Map<
		string,
		{ status: string; error?: string; recovery_warning?: string }
	>();
	let expectedPaths: string[] = [];
	const calls = {
		setJob: [] as BatchJobResponse[],
		setOrganizeStatus: [] as string[],
		setOrganizeProgress: [] as number[],
		toastSuccess: [] as string[],
		toastInfo: [] as string[],
		toastError: [] as string[],
		navigateBrowse: 0,
	};
	const deps = {
		getJobId: () => overrides.jobId ?? 'job-1',
		getIsUpdateMode: () => overrides.isUpdateMode ?? false,
		getJob: () => currentJob,
		setJob: (job: BatchJobResponse) => {
			calls.setJob.push(job);
			currentJob = job;
		},
		getDestinationPath: () => '/out',
		getOrganizeOperation: () => 'move' as const,
		getOperationMode: () => 'organize',
		getEditedMovies: () => new Map<string, Movie>(),
		saveAllEdits: () => Promise.resolve(),
		getOrganizeStatus: () => 'organizing' as const,
		setOrganizeStatus: (s: string) => calls.setOrganizeStatus.push(s),
		setOrganizing: () => {},
		clearApplyRecovery: overrides.clearApplyRecovery ?? (() => {}),
		setOrganizeProgress: (p: number) => calls.setOrganizeProgress.push(p),
		getFileStatuses: () => fileStatuses,
		getExpectedOrganizeFilePaths: () => expectedPaths,
		setExpectedOrganizeFilePaths: (paths: string[]) => {
			expectedPaths = paths;
		},
		clearWebSocketMessages: () => {},
		toastSuccess: (m: string) => calls.toastSuccess.push(m),
		toastError: (m: string) => calls.toastError.push(m),
		toastInfo: (m: string) => calls.toastInfo.push(m),
		recordApplySuccess: vi.fn(),
		navigateBrowse: () => {
			calls.navigateBrowse++;
		},
		api: {
			getBatchJob: async () => currentJob ?? makeJob('organizing'),
			organizeBatchJob:
				overrides.organizeBatchJob ??
				vi.fn(async () => ({ apply_generation: (currentJob?.apply_generation ?? 0) + 1 })),
			updateBatchJob: overrides.updateBatchJob ?? (async () => undefined),
		},
		pollIntervalMs: 5,
		pollTimeoutMs: 60_000,
		completionDelayMs: 0,
		redirectDelayMs: 0,
	};
	return { deps, calls, fileStatuses };
}

describe('organize-controller polling, generations, and recovery', () => {
	beforeEach(() => vi.useFakeTimers());
	afterEach(() => vi.useRealTimers());

	it.each(['completed', 'organized', 'reverted'])(
		'finalizes organize when polled status is %s',
		async (status) => {
			const job = makeJob(status);
			const { deps, calls } = makeDeps({ job });
			const controller = createOrganizeController(deps);
			const req = controller.organizeAll();
			job.apply_generation = 1;
			await req;
			await vi.advanceTimersByTimeAsync(15);
			expect(calls.setOrganizeProgress).toContain(100);
			expect(calls.setOrganizeStatus).toContain('completed');
			expect(calls.toastSuccess.some((m) => /successfully/.test(m))).toBe(true);
		},
	);

	it('does not finalize on running status, pre-apply snapshot, or unrelated generations; waits for receipt; clears on 409', async () => {
		const r1 = makeDeps({ job: makeJob('running') });
		const c1 = createOrganizeController(r1.deps);
		await c1.organizeAll();
		await vi.advanceTimersByTimeAsync(10);
		expect(r1.calls.setOrganizeStatus).not.toContain('completed');
		expect(r1.calls.toastSuccess).toHaveLength(0);
		c1.cleanup();

		for (const [nextGen, receipt] of [
			[2, undefined],
			[3, { apply_generation: 3 }],
			[4, undefined],
		] as const) {
			const post = deferred<any>();
			const job = makeJob(nextGen === 2 ? 'completed' : 'organized', { apply_generation: 2 });
			const { deps, calls } = makeDeps({ job, organizeBatchJob: vi.fn(() => post.promise) });
			const ctrl = createOrganizeController(deps);
			const req = ctrl.organizeAll();
			job.apply_generation = nextGen;
			await vi.advanceTimersByTimeAsync(30);
			expect(calls.setOrganizeStatus).not.toContain('completed');
			post.resolve(receipt);
			await req;
			await vi.advanceTimersByTimeAsync(10);
			if (receipt) expect(calls.setOrganizeStatus).toContain('completed');
			else expect(calls.toastSuccess).toHaveLength(0);
			ctrl.cleanup();
		}

		const job4 = makeJob('organized', { apply_generation: 4 });
		const r4 = makeDeps({ job: job4 });
		const c4 = createOrganizeController(r4.deps);
		c4.resumePolling({
			jobId: 'job-1',
			operation: 'organize',
			preApplyGeneration: 2,
			acceptedApplyGeneration: 3,
			operationMode: 'organize',
			destination: '/out',
			skipNfo: false,
			skipDownload: false,
			failed: {},
			succeeded: [],
			organizeOperation: 'move',
			eligibleFilePaths: [],
		});
		await vi.advanceTimersByTimeAsync(10);
		expect(r4.calls.setOrganizeStatus).not.toContain('completed');
		c4.cleanup();

		const clearApplyRecovery = vi.fn();
		const r409 = makeDeps({
			clearApplyRecovery,
			organizeBatchJob: vi.fn().mockRejectedValue({ status: 409 }),
		});
		const c409 = createOrganizeController(r409.deps);
		await c409.organizeAll();
		expect(clearApplyRecovery).toHaveBeenCalledOnce();
		expect(r409.calls.setOrganizeStatus).toContain('failed');
		c409.cleanup();
	});

	it.each([
		['skipped', 'skipped'],
		['replaced', 'replaced'],
		['installed', 'success'],
		['same-file', 'success'],
	] as const)(
		'reconciles resumed failed row from REST-only %s retry completion',
		async (outcome, expectedStatus) => {
			const source = '/src/retried.mp4';
			const job = makeJob('organizing', {
				apply_generation: 2,
				results: {
					[source]: makeFileResult({
						file_path: source,
						result_id: 'retry-result',
						movie_id: 'MOV-1',
						status: 'failed',
						error: 'late video collision',
					}),
				},
			});
			const clearApplyRecovery = vi.fn();
			const { deps, calls, fileStatuses } = makeDeps({ job, clearApplyRecovery });
			const ctrl = createOrganizeController(deps);
			ctrl.resumePolling({
				jobId: 'job-1',
				operation: 'organize',
				preApplyGeneration: 1,
				acceptedApplyGeneration: 2,
				destination: '/out',
				operationMode: 'organize',
				skipNfo: true,
				skipDownload: true,
				organizeOperation: 'copy',
				failed: { [source]: 'late video collision' },
				succeeded: [],
				eligibleFilePaths: [source],
			});
			expect(fileStatuses.get(source)?.status).toBe('failed');
			job.status = 'completed';
			job.results[source].status = 'completed';
			job.results[source].video_outcome = outcome;
			delete job.results[source].error;
			await vi.advanceTimersByTimeAsync(15);
			expect(fileStatuses.get(source)).toEqual({ status: expectedStatus });
			expect(deps.recordApplySuccess).toHaveBeenCalledWith(source);
			expect(clearApplyRecovery).toHaveBeenCalled();
			if (outcome === 'skipped') {
				expect(calls.toastInfo).toEqual([expect.stringContaining('1 file(s) skipped')]);
				expect(calls.toastSuccess).toHaveLength(0);
			} else {
				expect(calls.toastInfo).toHaveLength(0);
				expect(calls.toastSuccess).toEqual([expect.stringContaining('completed successfully')]);
			}
			await ctrl.retryFailed();
			expect(deps.api.organizeBatchJob).not.toHaveBeenCalled();
			const remaining = '/src/still-failed.mp4';
			fileStatuses.set(remaining, { status: 'failed', error: 'another failure' });
			await ctrl.retryFailed();
			expect(deps.api.organizeBatchJob).toHaveBeenCalledExactlyOnceWith(
				'job-1',
				expect.objectContaining({ retry_file_paths: [remaining] }),
			);
			ctrl.cleanup();
		},
	);

	it('freezes review receipts, skips succeeded/skipped paths on retry, and enforces retry context lifecycle', async () => {
		const [source, skipped, donePath, retryPath] = [
			'/src/failed.mp4',
			'/src/skipped.mp4',
			'/src/done.mp4',
			'/src/retry.mp4',
		];
		const overrides: ReviewApplyOverrides = {
			video_collision_policy: 'fail',
			video_collision_decisions: {
				[source]: {
					source,
					destination: '/out/video.mp4',
					policy: 'replace',
					review_token: 'server-snapshot',
				},
			},
		};
		const requests: Array<{ overrides?: ReviewApplyOverrides; retry_file_paths?: string[] }> = [];
		const job = makeJob('organizing');
		const { deps, fileStatuses } = makeDeps({
			job,
			organizeBatchJob: vi.fn((_id, req) => {
				requests.push(req);
				return Promise.resolve({ apply_generation: requests.length });
			}),
		});
		const ctrl = createOrganizeController(deps);
		expect(ctrl.hasRetryContext).toBe(false);
		fileStatuses.set(source, { status: 'failed' });
		await ctrl.retryFailed();
		expect(requests).toHaveLength(0);

		await ctrl.organizeAll(false, false, overrides, [source, donePath]);
		job.apply_generation = 1;
		await vi.advanceTimersByTimeAsync(10);
		expect(ctrl.hasRetryContext).toBe(true);
		overrides.video_collision_decisions![source].review_token = 'client-mutated';
		ctrl.handleWebSocketMessage(
			wsMsg({ file_path: donePath, status: 'organized', progress: 100, apply_generation: 1 }),
		);
		fileStatuses.set(source, { status: 'failed' });
		fileStatuses.set(skipped, { status: 'skipped' });
		fileStatuses.set(retryPath, { status: 'failed', error: 'retry me' });
		await ctrl.retryFailed();
		expect(requests).toHaveLength(2);
		expect(requests[1].overrides?.video_collision_decisions?.[source].review_token).toBe(
			'server-snapshot',
		);
		expect(requests[1].retry_file_paths).toEqual([source, retryPath]);

		ctrl.cleanup();
		expect(ctrl.hasRetryContext).toBe(false);
		await ctrl.retryFailed();
		expect(requests).toHaveLength(2);
	});

	it.each(['skipped', 'replaced', 'installed', 'same-file'] as const)(
		'does not clear failed row from unrelated generation with outcome %s',
		async (outcome) => {
			const source = '/src/failed.mp4';
			const job = makeJob('organizing', {
				results: {
					[source]: makeFileResult({ file_path: source, result_id: 'r1', movie_id: 'MOV-1' }),
				},
			});
			const { deps, calls, fileStatuses } = makeDeps({ job });
			const ctrl = createOrganizeController(deps);
			await ctrl.organizeAll();
			fileStatuses.set(source, { status: 'failed', error: 'current apply failure' });
			job.apply_generation = 2;
			job.status = 'completed';
			job.results[source].video_outcome = outcome;
			await vi.advanceTimersByTimeAsync(15);
			expect(fileStatuses.get(source)).toEqual({
				status: 'failed',
				error: 'current apply failure',
			});
			expect(deps.recordApplySuccess).not.toHaveBeenCalled();
			expect(calls.setOrganizeStatus).not.toContain('completed');
			ctrl.cleanup();
		},
	);

	it('preserves recorded/WS apply failures and reconciles missed REST failures', async () => {
		const source = '/src/failed.mp4';
		const j1 = makeJob('organizing', {
			results: { [source]: makeFileResult({ file_path: source, movie_id: 'MOV-1' }) },
		});
		const r1 = makeDeps({ job: j1 });
		const c1 = createOrganizeController(r1.deps);
		const req1 = c1.organizeAll();
		j1.apply_generation = 1;
		await req1;
		await vi.advanceTimersByTimeAsync(10);
		c1.handleWebSocketMessage(
			wsMsg({
				file_path: source,
				status: 'failed',
				error: 'apply write-back skipped',
				apply_generation: 1,
			}),
		);
		j1.status = 'completed';
		await vi.advanceTimersByTimeAsync(15);
		expect(r1.fileStatuses.get(source)).toEqual({
			status: 'failed',
			error: 'apply write-back skipped',
		});
		expect(r1.deps.recordApplySuccess).not.toHaveBeenCalled();
		expect(r1.calls.toastSuccess).toHaveLength(0);
		c1.cleanup();

		const j2 = makeJob('completed', {
			apply_generation: 1,
			results: { [source]: makeFileResult({ file_path: source, movie_id: 'MOV-1' }) },
		});
		const r2 = makeDeps({ job: j2 });
		const c2 = createOrganizeController(r2.deps);
		const req2 = c2.organizeAll();
		r2.fileStatuses.set(source, { status: 'failed', error: 'apply write-back skipped' });
		j2.apply_generation = 2;
		await req2;
		await vi.advanceTimersByTimeAsync(15);
		expect(r2.fileStatuses.get(source)).toEqual({
			status: 'failed',
			error: 'apply write-back skipped',
		});
		expect(r2.calls.toastSuccess).toHaveLength(0);
		c2.cleanup();

		const j3 = makeJob('completed', {
			results: { [source]: makeFileResult({ file_path: source, movie_id: 'MOV-1' }) },
		});
		const r3 = makeDeps({ job: j3 });
		const c3 = createOrganizeController(r3.deps);
		const req3 = c3.organizeAll();
		j3.apply_generation = 1;
		(j3.results[source] as FileResult).status = 'failed';
		(j3.results[source] as FileResult).error = 'disk full';
		await req3;
		await vi.advanceTimersByTimeAsync(15);
		expect(r3.fileStatuses.get(source)).toEqual({ status: 'failed', error: 'disk full' });
		expect(r3.calls.setOrganizeStatus).toContain('completed');
		expect(r3.calls.toastSuccess).toHaveLength(0);
		c3.cleanup();
	});

	it('gates WebSocket progress to bound aggregate frames and passes update payloads', async () => {
		const unbound = makeDeps();
		const cu = createOrganizeController(unbound.deps);
		for (const m of [
			wsMsg({ status: 'pending', progress: 100 }),
			wsMsg({ file_path: '/src/a.mp4', status: 'organized', progress: 100 }),
			wsMsg({ status: 'organization_completed', progress: 100 }),
		]) {
			cu.handleWebSocketMessage(m);
		}
		expect(unbound.calls.setOrganizeProgress).toHaveLength(0);
		expect(unbound.calls.setOrganizeStatus).not.toContain('completed');
		cu.cleanup();

		const job = makeJob('organizing');
		const bound = makeDeps({ job });
		const cb = createOrganizeController(bound.deps);
		const req = cb.organizeAll();
		job.apply_generation = 1;
		await req;
		await vi.advanceTimersByTimeAsync(10);
		cb.handleWebSocketMessage(wsMsg({ status: 'pending', progress: 25, apply_generation: 1 }));
		cb.handleWebSocketMessage(
			wsMsg({ file_path: '/src/b.mp4', status: 'pending', progress: 0, apply_generation: 1 }),
		);
		cb.handleWebSocketMessage(wsMsg({ status: 'pending', progress: 42, apply_generation: 1 }));
		expect(bound.calls.setOrganizeProgress).toEqual([0, 25, 42]);
		cb.cleanup();

		const requests: UpdateRequest[] = [];
		const upd = makeDeps({
			isUpdateMode: true,
			updateBatchJob: async (_id, r) => {
				if (r) requests.push(r);
			},
		});
		const cup = createOrganizeController(upd.deps);
		await cup.updateAll({ overwrite_existing_media: true });
		await cup.updateAll({ overwrite_existing_media: true }, ['/src/failed.mp4']);
		expect(requests).toEqual([
			{ overwrite_existing_media: true },
			{ overwrite_existing_media: true, retry_file_paths: ['/src/failed.mp4'] },
		]);
		cup.cleanup();
	});

	it.each(['live', 'reloaded'] as const)(
		'preserves %s committed recovery warning without retry or auto-nav',
		async (mode) => {
			const path = '/synthetic/committed.mp4';
			const warning = 'Output committed; backup cleanup pending. Do not re-apply.';
			const job = makeJob(mode === 'live' ? 'organizing' : 'organized', {
				results: {
					[path]: makeFileResult({
						file_path: path,
						movie_id: 'TEST-001',
						recovery_warning: warning,
					}),
				},
			});
			const { deps, calls, fileStatuses } = makeDeps({ job });
			const ctrl = createOrganizeController(deps);
			const req = ctrl.organizeAll();
			job.apply_generation = 1;
			await req;
			if (mode === 'live') {
				await vi.advanceTimersByTimeAsync(5);
				ctrl.handleWebSocketMessage(
					wsMsg({
						file_path: path,
						status: 'organized',
						apply_generation: 1,
						recovery_warning: warning,
					}),
				);
				expect(fileStatuses.get(path)).toEqual({ status: 'success', recovery_warning: warning });
				job.status = 'organized';
			}
			await vi.advanceTimersByTimeAsync(30);
			expect(fileStatuses.get(path)).toEqual({ status: 'success', recovery_warning: warning });
			expect(calls.toastInfo).toContain(warning);
			expect(calls.toastSuccess).toEqual([]);
			expect(calls.navigateBrowse).toBe(0);
			const prevCalls = vi.mocked(deps.api.organizeBatchJob).mock.calls.length;
			await ctrl.retryFailed();
			expect(vi.mocked(deps.api.organizeBatchJob).mock.calls.length).toBe(prevCalls);
			ctrl.cleanup();
		},
	);

	it.each(['completed', 'failed'])(
		'retains active warning across warningless %s REST, clearing on new apply',
		async (staleStatus) => {
			const path = '/synthetic/committed.mp4';
			const warning = 'Output committed; result writeback and cleanup pending.';
			const job = makeJob('organizing', {
				results: { [path]: makeFileResult({ file_path: path, movie_id: 'TEST-001' }) },
			});
			const { deps, calls, fileStatuses } = makeDeps({ job });
			const ctrl = createOrganizeController(deps);
			const req = ctrl.organizeAll();
			job.apply_generation = 1;
			await req;
			await vi.advanceTimersByTimeAsync(5);
			const event = wsMsg({ file_path: path, status: 'organized', apply_generation: 1 });
			ctrl.handleWebSocketMessage({ ...event, recovery_warning: warning });
			ctrl.handleWebSocketMessage(event);
			expect(fileStatuses.get(path)).toEqual({ status: 'success', recovery_warning: warning });
			job.results[path].status = staleStatus;
			job.status = 'organized';
			await vi.advanceTimersByTimeAsync(30);
			expect(fileStatuses.get(path)).toEqual({ status: 'success', recovery_warning: warning });
			expect(calls.toastInfo).toContain(warning);
			expect(calls.toastSuccess).toEqual([]);
			expect(calls.navigateBrowse).toBe(0);

			job.results[path].status = 'completed';
			job.status = 'organizing';
			const fresh = ctrl.organizeAll();
			job.apply_generation = 2;
			await fresh;
			await vi.advanceTimersByTimeAsync(5);
			ctrl.handleWebSocketMessage({ ...event, recovery_warning: warning });
			ctrl.handleWebSocketMessage({ ...event, apply_generation: 2 });
			expect(fileStatuses.get(path)).toEqual({ status: 'success' });
			job.status = 'organized';
			await vi.advanceTimersByTimeAsync(30);
			expect(fileStatuses.get(path)).toEqual({ status: 'success' });
			expect(calls.navigateBrowse).toBe(1);
			ctrl.cleanup();
		},
	);
});
