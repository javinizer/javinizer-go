import { beforeEach, afterEach, expect, it, vi } from 'vitest';
import { deferred } from '$lib/test-fixtures';
import {
	createOrganizeController,
	type OrganizeOperation,
	type OrganizeStatus,
} from './organize-controller';
import type { BatchJobResponse, Movie, UpdateRequest } from '$lib/api/types';

const path = '/synthetic/receipt.mp4';
const controllers: Array<ReturnType<typeof createOrganizeController>> = [];
const modes = ['move', 'copy', 'hardlink', 'softlink', 'update'] as const;
const flags: UpdateRequest = {
	force_overwrite: false,
	preserve_nfo: true,
	overwrite_existing_media: false,
	preset: 'conservative',
	scalar_strategy: 'prefer-nfo',
	array_strategy: 'merge',
	skip_nfo: true,
	skip_download: true,
};

const fixture = (generation = 0, status = 'completed'): BatchJobResponse =>
	({
		id: 'receipt-job',
		apply_generation: generation,
		status,
		update: false,
		total_files: 1,
		completed: status === 'failed' ? 0 : 1,
		failed: status === 'failed' ? 1 : 0,
		progress: 100,
		excluded: {},
		destination: '/synthetic/out',
		results: {
			[path]: {
				file_path: path,
				result_id: 'result',
				movie_id: 'movie',
				status: status === 'failed' ? 'failed' : 'completed',
				movie: { id: 'movie', code: 'movie', title: 'Synthetic movie', actresses: [], credits: [] },
				error_code: status === 'failed' ? 'credit_conflict' : undefined,
			},
		},
	}) as unknown as BatchJobResponse;

function harness() {
	let client = fixture();
	let server = fixture();
	let status: OrganizeStatus = 'idle';
	let operation: OrganizeOperation = 'move';
	let destination = '/synthetic/out';
	let operationMode = 'organize';
	let route = 0;
	let id = 'receipt-job';
	let expected: string[] = [];
	const statuses = new Map<string, { status: string; error?: string }>();
	const edits = new Map<string, Movie>();
	const save = vi.fn(async () => {});
	const post = vi.fn<(jobId: string, request?: unknown) => Promise<unknown>>();
	const clear = vi.fn();
	const failure = vi.fn();
	const success = vi.fn();
	const controller = createOrganizeController({
		getJobId: () => id,
		getIsUpdateMode: () => client.update,
		getJob: () => client,
		setJob: (job) => {
			client = structuredClone(job);
		},
		getDestinationPath: () => destination,
		getOrganizeOperation: () => operation,
		getOperationMode: () => operationMode,
		getEditedMovies: () => edits,
		saveAllEdits: save,
		getOrganizeStatus: () => status,
		setOrganizeStatus: (s) => {
			status = s;
		},
		setOrganizing: vi.fn(),
		setOrganizeProgress: vi.fn(),
		getFileStatuses: () => statuses,
		getExpectedOrganizeFilePaths: () => expected,
		setExpectedOrganizeFilePaths: (p) => {
			expected = p;
		},
		clearWebSocketMessages: vi.fn(),
		toastSuccess: vi.fn(),
		toastError: vi.fn(),
		toastInfo: vi.fn(),
		clearApplyRecovery: clear,
		recordApplyFailure: failure,
		recordApplySuccess: success,
		navigateBrowse: vi.fn(),
		getRouteGeneration: () => route,
		isCurrentOperation: (jobId, generation) => jobId === id && generation === route,
		api: {
			getBatchJob: async () => structuredClone(server),
			organizeBatchJob: post,
			updateBatchJob: post,
		},
		pollIntervalMs: 1,
		pollTimeoutMs: 20,
		completionDelayMs: 0,
		redirectDelayMs: 500,
	});
	controllers.push(controller);
	return {
		controller,
		post,
		clear,
		failure,
		success,
		statuses,
		edits,
		save,
		setServer: (g: number, s = 'failed') => {
			server = { ...fixture(g, s), id };
		},
		setOperation: (op: OrganizeOperation) => {
			operation = op;
		},
		setControls: (dest: string, mode: string) => {
			destination = dest;
			operationMode = mode;
		},
		setRoute: (next: string) => {
			route++;
			id = next;
			client = { ...fixture(), id: next };
			server = { ...fixture(), id: next };
		},
		get status() {
			return status;
		},
	};
}

async function launch(h: ReturnType<typeof harness>, mode: (typeof modes)[number]) {
	if (mode === 'update') await h.controller.updateAll(flags, [path]);
	else {
		h.setOperation(mode);
		await h.controller.organizeAll(true, true, undefined, [path]);
	}
}

beforeEach(() => vi.useFakeTimers());
afterEach(() => {
	controllers.splice(0).forEach((c) => c.cleanup());
	vi.useRealTimers();
	vi.restoreAllMocks();
});

it.each(
	[undefined, null, 0, -1, 1.5, '1', Number.NaN, Number.MAX_SAFE_INTEGER + 1].flatMap((receipt) =>
		(['copy', 'update'] as const).map((mode) => ({ receipt, mode })),
	),
)('refuses invalid/legacy receipt $receipt for $mode', async ({ receipt, mode }) => {
	const h = harness();
	h.post.mockResolvedValue({ message: 'accepted', apply_generation: receipt });
	h.setServer(1);
	await launch(h, mode);
	await vi.advanceTimersByTimeAsync(25);
	expect(h.controller.hasRetryContext).toBe(false);
	expect(h.failure).not.toHaveBeenCalled();
	h.statuses.set(path, { status: 'failed' });
	await h.controller.retryFailed();
	expect(h.post).toHaveBeenCalledOnce();
});

it.each(modes)(
	'exact accepted receipt preserves original %s options and destination/mode bindings',
	async (mode) => {
		const h = harness();
		h.post
			.mockResolvedValueOnce({ message: 'accepted', apply_generation: 1 })
			.mockResolvedValue({ message: 'accepted', apply_generation: 2 });
		h.setServer(1);
		await launch(h, mode);
		await vi.advanceTimersByTimeAsync(5);
		expect(h.controller.hasRetryContext).toBe(true);
		h.setOperation(mode === 'move' ? 'copy' : 'move');
		h.setControls('/synthetic/different-output', 'metadata-artwork');
		await h.controller.retryFailed();
		expect(h.post).toHaveBeenCalledTimes(2);
		expect(
			(h.post.mock.calls[0][1] as { expected_apply_generation?: number }).expected_apply_generation,
		).toBeUndefined();
		const retryReq = h.post.mock.calls[1][1] as Record<string, unknown> & {
			overrides?: { destination?: string; operation_mode?: string };
		};
		expect(retryReq).toHaveProperty('expected_apply_generation', 1);
		if (mode === 'update') {
			expect(retryReq).toMatchObject({ ...flags, retry_file_paths: [path] });
		} else {
			expect(retryReq).toMatchObject({
				copy_only: mode !== 'move',
				link_mode: mode === 'hardlink' ? 'hard' : mode === 'softlink' ? 'soft' : undefined,
				skip_nfo: true,
				skip_download: true,
				retry_file_paths: [path],
			});
			expect(retryReq.overrides?.destination ?? retryReq.destination).toBe('/synthetic/out');
			expect(retryReq.overrides?.operation_mode ?? retryReq.operation_mode).toBe('organize');
		}
	},
);

it.each(modes)(
	'generation ownership for %s: delayed, foreign N+1, and stale pre-request views',
	async (mode) => {
		const h1 = harness();
		const req1 = deferred<unknown>();
		h1.post.mockReturnValueOnce(req1.promise).mockResolvedValue({ apply_generation: 3 });
		const p1 = launch(h1, mode);
		h1.setServer(2);
		await vi.advanceTimersByTimeAsync(5);
		expect(h1.failure).not.toHaveBeenCalled();
		expect(h1.success).not.toHaveBeenCalled();
		req1.resolve({ apply_generation: 1 });
		await p1;
		await vi.advanceTimersByTimeAsync(25);
		expect(h1.controller.hasRetryContext).toBe(false);
		h1.statuses.set(path, { status: 'failed' });
		await h1.controller.retryFailed();
		expect(h1.post).toHaveBeenCalledOnce();

		const h2 = harness();
		const req2 = deferred<unknown>();
		h2.post.mockReturnValueOnce(req2.promise);
		const p2 = launch(h2, mode);
		h2.setServer(1);
		await vi.advanceTimersByTimeAsync(5);
		expect(h2.failure).not.toHaveBeenCalled();
		expect(h2.controller.hasRetryContext).toBe(false);
		req2.resolve({ apply_generation: 2 });
		await p2;
		expect(h2.controller.hasRetryContext).toBe(false);
		h2.setServer(2);
		await vi.advanceTimersByTimeAsync(5);
		expect(h2.controller.hasRetryContext).toBe(true);
		expect(h2.failure).toHaveBeenCalledOnce();

		const h3 = harness();
		h3.post.mockResolvedValue({ apply_generation: 7 });
		h3.setServer(7);
		await launch(h3, mode);
		await vi.advanceTimersByTimeAsync(5);
		expect(h3.controller.hasRetryContext).toBe(true);
		expect(h3.failure).toHaveBeenCalledOnce();
	},
);

it.each(
	(['new-job', 'receipt-job'] as const).flatMap((nextJob) =>
		(['success', 'rejection', 'network'] as const).map((outcome) => ({ nextJob, outcome })),
	),
)(
	'old $outcome callback after cleanup ($nextJob) cannot erase newer accepted context',
	async ({ nextJob, outcome }) => {
		const h = harness();
		const req = deferred<unknown>();
		const nextGen = nextJob === 'new-job' ? 1 : 2;
		const nextOp = nextJob === 'new-job' ? 'copy' : 'softlink';
		h.post.mockReturnValueOnce(req.promise).mockResolvedValue({ apply_generation: nextGen });
		const old = launch(h, 'move');
		h.controller.cleanup();
		h.setRoute(nextJob);
		h.setServer(nextGen);
		await launch(h, nextOp);
		await vi.advanceTimersByTimeAsync(5);
		expect(h.controller.hasRetryContext).toBe(true);
		const cleared = h.clear.mock.calls.length;
		if (outcome === 'success') req.resolve({ apply_generation: 1 });
		else
			req.reject(
				outcome === 'rejection'
					? Object.assign(new Error('Old 409'), { status: 409 })
					: new Error('Old network error'),
			);
		await old;
		expect(h.clear).toHaveBeenCalledTimes(cleared);
		expect(h.controller.hasRetryContext).toBe(true);
		expect(h.controller.retryOptions?.organizeOperation).toBe(nextOp);
	},
);

it.each(['copy', 'update'] as const)(
	'reconciles cancellation only for the acknowledged %s generation',
	async (mode) => {
		const h = harness();
		h.post.mockResolvedValue({ apply_generation: 1 });
		h.setServer(1, 'cancelled');
		await launch(h, mode);
		await vi.advanceTimersByTimeAsync(5);
		expect(h.status).toBe('failed');
		expect(h.controller.hasRetryContext).toBe(true);
		expect(h.success).toHaveBeenCalledWith(path);
		expect(h.failure).not.toHaveBeenCalled();
	},
);

it('a canceled Update save cannot dispatch or erase a newer same-route operation', async () => {
	const h = harness();
	const saveReq = deferred<void>();
	h.edits.set(path, fixture().results[path].movie!);
	h.save.mockReturnValueOnce(saveReq.promise);
	const oldUpdate = launch(h, 'update');
	expect(h.save).toHaveBeenCalledOnce();
	expect(h.post).not.toHaveBeenCalled();
	h.controller.cleanup();
	h.edits.clear();
	h.post.mockResolvedValue({ apply_generation: 2 });
	h.setServer(2);
	await launch(h, 'softlink');
	await vi.advanceTimersByTimeAsync(5);
	expect(h.controller.hasRetryContext).toBe(true);
	saveReq.resolve();
	await oldUpdate;
	expect(h.post).toHaveBeenCalledOnce();
	expect(h.controller.retryOptions?.organizeOperation).toBe('softlink');
	expect(h.controller.retryOptions?.acceptedApplyGeneration).toBe(2);
});
