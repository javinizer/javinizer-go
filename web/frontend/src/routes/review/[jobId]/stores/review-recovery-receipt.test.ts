import { waitFor } from '@testing-library/svelte';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { apiClient } from '$lib/api/client';
import { createMemoryStorage } from '$lib/test-setup';
import { deferred } from '$lib/test-fixtures';
import {
	allApplyModes as modes,
	blockRecoveryStorage,
	createReviewRetryHarness,
	defaultRetryFilePath as filePath,
	linkModeFor,
	makeRecoveryRecord,
	organizeOperations,
	retryRecoveryKey as key,
} from './review-retry-test-harness';

vi.mock('$app/environment', () => ({ browser: true }));
vi.mock('$lib/query/queries', () => ({ createConfigQuery: () => ({ data: null }) }));
vi.mock('$lib/stores/websocket', () => ({
	websocketStore: { subscribe: () => () => {}, clearMessages: vi.fn() },
}));

const { fixture, failedGeneration, mount, setup, teardown } = createReviewRetryHarness();

beforeEach(setup);
afterEach(() => teardown());

const failed = (update = false, gen = 1) => failedGeneration(fixture({ update }), gen);
const updateRecovery = (options: unknown, accepted: unknown = 1) =>
	makeRecoveryRecord({
		operation: 'update',
		destination: '',
		skipNfo: false,
		skipDownload: false,
		acceptedApplyGeneration: accepted,
		updateOptions: options,
	});

it.each([
	undefined,
	null,
	[],
	'invalid',
	{ force_overwrite: 'true' },
	{ preserve_nfo: 'false' },
	{ preset: 'unknown' },
	{ scalar_strategy: 'unknown' },
	{ array_strategy: 'unknown' },
	{ operation_mode: 'unknown' },
	{ destination: 4 },
	{ retry_file_paths: [4] },
	{ retry_file_paths: false },
	{ overrides: { skip_nfo: 'false' } },
])('receipt cannot authorize malformed Update snapshot %j', async (options) => {
	sessionStorage.setItem(key, JSON.stringify(updateRecovery(options)));
	vi.spyOn(apiClient, 'getBatchJob').mockResolvedValue(failed(true));
	const apply = vi.spyOn(apiClient, 'updateBatchJob').mockResolvedValue({ message: 'unexpected' });
	const { state } = await mount();
	await waitFor(() => expect(state.organizing).toBe(false), { timeout: 2500 });
	await state.retryFailed();
	expect(apply).not.toHaveBeenCalled();
	expect(state.canRetryFailed).toBe(false);
});

it('explicit empty Update snapshot with exact receipt authorizes retry; invalid receipts do not', async () => {
	sessionStorage.setItem(key, JSON.stringify(updateRecovery({})));
	vi.spyOn(apiClient, 'getBatchJob').mockResolvedValue(failed(true));
	const apply = vi
		.spyOn(apiClient, 'updateBatchJob')
		.mockResolvedValue({ message: 'accepted', apply_generation: 2 } as never);
	const h = await mount();
	await waitFor(() => expect(h.state.organizing).toBe(false), { timeout: 2500 });
	await h.state.retryFailed();
	expect(apply).toHaveBeenCalledOnce();
	expect(apply.mock.calls[0][1]).toEqual({
		retry_file_paths: [filePath],
		expected_apply_generation: 1,
	});
	h.view.unmount();

	for (const receipt of [undefined, 0, -1, 1.5, '1', 2, Number.MAX_SAFE_INTEGER + 1]) {
		apply.mockClear();
		sessionStorage.setItem(
			key,
			JSON.stringify({
				...updateRecovery({ preserve_nfo: true, force_overwrite: false }),
				acceptedApplyGeneration: receipt,
			}),
		);
		const bad = await mount();
		await waitFor(() => expect(bad.state.organizing).toBe(false), { timeout: 2500 });
		await bad.state.retryFailed();
		expect(apply).not.toHaveBeenCalled();
		bad.view.unmount();
	}
});

it.each(organizeOperations)(
	'valid %s receipt and full original options survive reload',
	async (operation) => {
		let current = fixture();
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
		const apply = vi
			.spyOn(apiClient, 'organizeBatchJob')
			.mockImplementationOnce(async () => {
				current = failed();
				return { message: 'accepted', apply_generation: 1 } as never;
			})
			.mockResolvedValue({ message: 'accepted', apply_generation: 2 } as never);
		const first = await mount();
		first.state.organizeOperation = operation;
		await first.state.organizeAll(true, true);
		await first.state.retryLoad();
		first.view.unmount();
		first.client.clear();
		const { state } = await mount();
		await waitFor(() => expect(state.organizing).toBe(false), { timeout: 2500 });
		state.organizeOperation = operation === 'move' ? 'copy' : 'move';
		await state.retryFailed();
		expect(apply).toHaveBeenCalledTimes(2);
		expect(apply.mock.calls[1][1]).toMatchObject({
			copy_only: operation !== 'move',
			link_mode: linkModeFor(operation),
			skip_nfo: true,
			skip_download: true,
			retry_file_paths: [filePath],
		});
	},
);

it.each([
	{ force_overwrite: true, preserve_nfo: false },
	{ force_overwrite: false, preserve_nfo: true },
])('valid Update receipt retains request-only flags %j after reload', async (flags) => {
	let current = fixture({ update: true });
	vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
	const options = {
		...flags,
		overwrite_existing_media: true,
		preset: 'gap-fill' as const,
		scalar_strategy: 'fill-missing-only' as const,
		array_strategy: 'replace' as const,
		skip_nfo: true,
		skip_download: false,
	};
	const apply = vi
		.spyOn(apiClient, 'updateBatchJob')
		.mockImplementationOnce(async () => {
			current = failed(true);
			return { message: 'accepted', apply_generation: 1 } as never;
		})
		.mockResolvedValue({ message: 'accepted', apply_generation: 2 } as never);
	const first = await mount();
	await first.state.updateAll(options);
	await first.state.retryLoad();
	first.view.unmount();
	first.client.clear();
	const { state } = await mount();
	await waitFor(() => expect(state.organizing).toBe(false), { timeout: 2500 });
	await state.retryFailed();
	expect(apply).toHaveBeenCalledTimes(2);
	expect(apply.mock.calls[1][1]).toEqual({
		...options,
		retry_file_paths: [filePath],
		expected_apply_generation: 1,
	});
});

it.each(['update', 'organize'] as const)(
	'%s receipt persists sent snapshot, not caller edits while pending',
	async (mode) => {
		let current = fixture({ update: mode === 'update' });
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
		const req = deferred<{ message: string; apply_generation: number }>();
		const apply = vi
			.spyOn(apiClient, mode === 'update' ? 'updateBatchJob' : 'organizeBatchJob')
			.mockReturnValueOnce(req.promise as never)
			.mockResolvedValue({ message: 'accepted', apply_generation: 2 } as never);
		const first = await mount();
		const updateOptions = {
			preserve_nfo: true,
			force_overwrite: false,
			overwrite_existing_media: false,
		};
		const organizeOverrides = {
			operation_mode: 'metadata-artwork' as 'metadata-artwork' | 'organize',
			destination: '/synthetic/output',
			skip_nfo: true,
			skip_download: true,
		};
		const pending =
			mode === 'update'
				? first.state.updateAll(updateOptions)
				: first.state.organizeAll(true, true, organizeOverrides);
		updateOptions.preserve_nfo = false;
		updateOptions.force_overwrite = true;
		organizeOverrides.operation_mode = 'organize';
		organizeOverrides.destination = '/synthetic/different-output';
		current = failed(mode === 'update');
		req.resolve({ message: 'accepted', apply_generation: 1 });
		await pending;
		await first.state.retryLoad();
		first.view.unmount();
		first.client.clear();
		const { state } = await mount();
		await waitFor(() => expect(state.organizing).toBe(false), { timeout: 2500 });
		await state.retryFailed();
		expect(apply).toHaveBeenCalledTimes(2);
		expect(apply.mock.calls[1][1]).toMatchObject(
			mode === 'update'
				? { preserve_nfo: true, force_overwrite: false, overwrite_existing_media: false }
				: {
						overrides: {
							operation_mode: 'metadata-artwork',
							destination: '/synthetic/output',
							skip_nfo: true,
							skip_download: true,
						},
					},
		);
	},
);

it.each(['rejection', 'network', 'receipt'] as const)(
	'delayed local %s does not erase competing tab recovery record',
	async (outcome) => {
		let current = fixture();
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
		const req = deferred<{ message: string; apply_generation: number }>();
		const apply = vi.spyOn(apiClient, 'organizeBatchJob').mockReturnValueOnce(req.promise as never);
		const { state } = await mount();
		state.organizeOperation = 'copy';
		const pending = state.organizeAll(true, true);
		const other = JSON.stringify({
			...updateRecovery({ force_overwrite: false, preserve_nfo: true }, 2),
			preApplyGeneration: 1,
		});
		sessionStorage.setItem(key, other);
		current = failed(true, 2);
		if (outcome === 'receipt') req.resolve({ message: 'accepted', apply_generation: 1 });
		else
			req.reject(
				outcome === 'rejection'
					? Object.assign(new Error('Rejected'), { status: 409 })
					: new TypeError('Network failed'),
			);
		await pending;
		expect(sessionStorage.getItem(key)).toBe(other);
		await state.retryLoad();
		await state.retryFailed();
		expect(apply).toHaveBeenCalledOnce();
		expect(state.canRetryFailed).toBe(false);
	},
);

it.each(modes.flatMap((mode) => [false, true].map((reload) => ({ mode, reload }))))(
	'$mode retry sends owned receipt when another client advances (reload=$reload)',
	async ({ mode, reload }) => {
		let current = fixture({ update: mode === 'update' });
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
		const apply = vi
			.spyOn(apiClient, mode === 'update' ? 'updateBatchJob' : 'organizeBatchJob')
			.mockImplementationOnce(async () => {
				current = failed(mode === 'update');
				return { message: 'accepted', apply_generation: 1 } as never;
			})
			.mockImplementation(async (_id: string, request?: unknown) => {
				expect(request).toHaveProperty('expected_apply_generation', 1);
				throw Object.assign(new Error('Generation conflict'), {
					status: 409,
					code: 'APPLY_GENERATION_MISMATCH',
				});
			});
		const first = await mount();
		if (mode === 'update')
			await first.state.updateAll({ preserve_nfo: true, force_overwrite: false });
		else {
			first.state.organizeOperation = mode;
			await first.state.organizeAll(true, true);
		}
		expect(
			(apply.mock.calls[0][1] as { expected_apply_generation?: number }).expected_apply_generation,
		).toBeUndefined();
		await first.state.retryLoad();
		let state = first.state;
		if (reload) {
			first.view.unmount();
			first.client.clear();
			state = (await mount()).state;
			await waitFor(() => expect(state.organizing).toBe(false), { timeout: 2500 });
		} else {
			state.organizing = false;
			state.organizeStatus = 'failed';
		}
		expect(state.canRetryFailed).toBe(true);
		current = failed(mode !== 'update', 2);
		await state.retryFailed();
		expect(apply).toHaveBeenCalledTimes(2);
		expect(state.canRetryFailed).toBe(false);
		await state.retryFailed();
		expect(apply).toHaveBeenCalledTimes(2);
	},
);

it.each(['organize', 'update'] as const)(
	'isolates tab storage from legacy localStorage and duplicated tab receipts (%s)',
	async (operation) => {
		const legacy = JSON.stringify({
			...updateRecovery({ preserve_nfo: true, force_overwrite: false }),
			operation,
			organizeOperation: 'copy',
		});
		localStorage.setItem(key, legacy);
		const reads = vi.spyOn(Storage.prototype, 'getItem');
		const writes = vi.spyOn(Storage.prototype, 'setItem');
		const removals = vi.spyOn(Storage.prototype, 'removeItem');
		vi.spyOn(apiClient, 'getBatchJob').mockResolvedValue(failed(operation === 'update'));
		const organize = vi
			.spyOn(apiClient, 'organizeBatchJob')
			.mockResolvedValue({ message: 'unexpected' });
		const update = vi
			.spyOn(apiClient, 'updateBatchJob')
			.mockResolvedValue({ message: 'unexpected' });
		const h0 = await mount();
		await h0.state.retryFailed();
		expect(h0.state.canRetryFailed).toBe(false);
		expect(organize).not.toHaveBeenCalled();
		expect(update).not.toHaveBeenCalled();
		for (const spy of [reads, writes, removals]) {
			expect(
				spy.mock.calls.filter(
					(args, i) => args[0] === key && spy.mock.contexts[i] === localStorage,
				),
			).toEqual([]);
		}
		expect(localStorage.getItem(key)).toBe(legacy);
		h0.view.unmount();
		reads.mockRestore();
		writes.mockRestore();
		removals.mockRestore();

		let current = fixture({ update: operation === 'update' });
		const getJob = vi
			.mocked(apiClient.getBatchJob)
			.mockImplementation(async () => structuredClone(current));
		const launch = vi.fn(async (_id: string, request?: unknown) => {
			const expected = (request as { expected_apply_generation?: number })
				?.expected_apply_generation;
			if (expected !== undefined && expected !== current.apply_generation) {
				throw Object.assign(new Error('Conflict'), {
					status: 409,
					code: 'APPLY_GENERATION_MISMATCH',
				});
			}
			const generation = current.apply_generation! + 1;
			current = failed(operation === 'update', generation);
			return { message: 'accepted', apply_generation: generation };
		});
		vi.spyOn(
			apiClient,
			operation === 'update' ? 'updateBatchJob' : 'organizeBatchJob',
		).mockImplementation(launch as never);
		const first = await mount();
		if (operation === 'update')
			await first.state.updateAll({ preserve_nfo: true, force_overwrite: false });
		else {
			first.state.organizeOperation = 'copy';
			await first.state.organizeAll(true, true);
		}
		await first.state.retryLoad();
		const staleView = structuredClone(current);
		const clonedStorage = createMemoryStorage();
		clonedStorage.setItem(key, sessionStorage.getItem(key)!);
		first.state.organizing = false;
		first.state.organizeStatus = 'failed';
		await first.state.retryFailed();
		expect(current.apply_generation).toBe(2);
		const originalStorage = sessionStorage;
		const latestRecord = originalStorage.getItem(key);
		first.view.unmount();
		first.client.clear();
		getJob.mockResolvedValue(staleView);
		vi.stubGlobal('sessionStorage', clonedStorage);
		try {
			const clone = await mount();
			await waitFor(() => expect(clone.state.organizing).toBe(false));
			await clone.state.retryFailed();
			expect(launch).toHaveBeenCalledTimes(3);
			expect(launch.mock.calls[2][1]).toHaveProperty('expected_apply_generation', 1);
			expect(clone.state.canRetryFailed).toBe(false);
			expect(originalStorage.getItem(key)).toBe(latestRecord);
			clone.view.unmount();
			clone.client.clear();
		} finally {
			vi.unstubAllGlobals();
		}
	},
);

it.each(['receipt', 'rejection'] as const)(
	'delayed %s touches only its own tab storage',
	async (outcome) => {
		let current = fixture();
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
		const req = deferred<{ message: string; apply_generation: number }>();
		vi.spyOn(apiClient, 'organizeBatchJob').mockReturnValueOnce(req.promise as never);
		const { state } = await mount();
		state.organizeOperation = 'copy';
		const pending = state.organizeAll(true, true);
		const foreign = JSON.stringify(updateRecovery({ preserve_nfo: true }, 2));
		localStorage.setItem(key, foreign);
		if (outcome === 'receipt') {
			current = failed();
			req.resolve({ message: 'accepted', apply_generation: 1 });
		} else req.reject(new Error('Rejected'));
		await pending;
		expect(localStorage.getItem(key)).toBe(foreign);
		if (outcome === 'receipt')
			expect(JSON.parse(sessionStorage.getItem(key)!)).toMatchObject({
				acceptedApplyGeneration: 1,
				organizeOperation: 'copy',
			});
		else expect(sessionStorage.getItem(key)).toBeNull();
	},
);

it.each(
	modes.flatMap((mode) =>
		([400, 403, 404, 409, 'APPLY_NOT_STARTED'] as const).map((status) => ({ mode, status })),
	),
)('definitive $status rejects $mode ownership before foreign N+1', async ({ mode, status }) => {
	let current = fixture({ update: mode === 'update' });
	vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
	const rejection = Object.assign(
		new Error('Not started'),
		typeof status === 'number' ? { status } : { code: status },
	);
	const apply = vi
		.spyOn(apiClient, mode === 'update' ? 'updateBatchJob' : 'organizeBatchJob')
		.mockRejectedValueOnce(rejection)
		.mockResolvedValue({ message: 'unexpected' } as never);
	const { state } = await mount();
	if (mode === 'update')
		await state.updateAll({ force_overwrite: true, preserve_nfo: false, skip_nfo: false });
	else {
		state.organizeOperation = mode;
		await state.organizeAll(true, true);
	}
	current = failed(mode === 'update');
	await state.retryLoad();
	await state.retryFailed();
	expect(apply).toHaveBeenCalledOnce();
	expect(state.canRetryFailed).toBe(false);
});

it.each(
	modes.flatMap((mode) =>
		(['network', 'timeout', '500', '502'] as const).flatMap((kind) =>
			[false, true].map((reload) => ({ mode, kind, reload })),
		),
	),
)(
	'ambiguous $kind $mode launch cannot own foreign N+1 (reload=$reload)',
	async ({ mode, kind, reload }) => {
		let current = fixture({ update: mode === 'update' });
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
		const rejection =
			kind === 'network'
				? new TypeError('Network error')
				: kind === 'timeout'
					? new DOMException('Timed out', 'AbortError')
					: Object.assign(new Error('Proxy error'), { status: Number(kind) });
		const apply = vi
			.spyOn(apiClient, mode === 'update' ? 'updateBatchJob' : 'organizeBatchJob')
			.mockRejectedValueOnce(rejection)
			.mockResolvedValue({ message: 'unexpected' } as never);
		const first = await mount();
		if (mode === 'update')
			await first.state.updateAll({
				preserve_nfo: true,
				force_overwrite: false,
				skip_download: true,
			});
		else {
			first.state.organizeOperation = mode;
			await first.state.organizeAll(true, true);
		}
		current = failed(mode === 'update');
		let state = first.state;
		if (reload) {
			first.view.unmount();
			first.client.clear();
			state = (await mount()).state;
			await waitFor(() => expect(state.organizing).toBe(false), { timeout: 2500 });
		} else await state.retryLoad();
		await state.retryFailed();
		expect(apply).toHaveBeenCalledOnce();
		expect(state.canRetryFailed).toBe(false);
	},
);

it.each(['skip', 'replace'] as const)(
	'retries only late-collision failures using fresh %s review decisions',
	async (policy) => {
		let current = fixture();
		const succeeded = '/synthetic/already-succeeded.mp4';
		current.results[succeeded] = {
			...structuredClone(current.results[filePath]),
			file_path: succeeded,
			result_id: 'succeeded',
		};
		current.total_files = 2;
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
		const item = {
			source: filePath,
			destination: '/synthetic/output/movie.mp4',
			kind: 'file',
			source_size: 5,
			destination_size: 7,
			review_token: 'fresh-generation-one',
		};
		const review = vi
			.spyOn(apiClient, 'reviewVideoCollisions')
			.mockImplementation(async (_id, request) => {
				const dec = request.overrides?.video_collision_decisions?.[filePath];
				const resolved = dec?.review_token === item.review_token && dec.policy === policy;
				return {
					items: [item],
					new: 0,
					replaced: resolved && policy === 'replace' ? 1 : 0,
					skipped: resolved && policy === 'skip' ? 1 : 0,
					unresolved: resolved ? 0 : 1,
					same_file: 0,
				};
			});
		let attempts = 0;
		const apply = vi
			.spyOn(apiClient, 'organizeBatchJob')
			.mockImplementation(async (_id, request) => {
				attempts++;
				if (attempts === 1) {
					current = failedGeneration(current, 1);
					delete current.results[filePath].error_code;
					current.results[filePath].video_collision = {
						code: 'VIDEO_COLLISION_REFRESHED',
						collision: item,
					};
					current.results[succeeded].video_outcome = 'installed';
					return { message: 'started', apply_generation: 1 };
				}
				expect(request).toMatchObject({
					copy_only: true,
					destination: '/synthetic/output',
					retry_file_paths: [filePath],
					expected_apply_generation: 1,
					overrides: {
						video_collision_decisions: {
							[filePath]: {
								source: filePath,
								destination: item.destination,
								policy,
								review_token: item.review_token,
							},
						},
					},
				});
				current.apply_generation = 2;
				current.status = 'organized';
				current.failed = 0;
				current.results[filePath].status = 'completed';
				current.results[filePath].video_outcome = policy === 'skip' ? 'skipped' : 'replaced';
				return { message: 'started', apply_generation: 2 };
			});
		const { state } = await mount();
		state.organizeOperation = 'copy';
		await state.organizeAll(true, true);
		await waitFor(() => expect(state.organizing).toBe(false), { timeout: 5000 });
		await state.reviewVideoCollisions();
		await state.decideVideoCollision(item, policy);
		expect(state.videoCollisionBlocked).toBe(false);
		state.organizeOperation = 'move';
		state.destinationPath = '/must-not-change';
		await state.retryFailed();
		expect(apply).toHaveBeenCalledTimes(2);
		expect(review.mock.calls.at(-1)?.[1].retry_file_paths).toEqual([filePath]);
		await waitFor(() => expect(state.organizing).toBe(false), { timeout: 5000 });
		expect(state.fileStatuses.get(filePath)?.status).toBe(
			policy === 'skip' ? 'skipped' : 'replaced',
		);
	},
);

it.each(
	[
		{ force_overwrite: true, preserve_nfo: false },
		{ force_overwrite: false, preserve_nfo: true },
		{ force_overwrite: false, preserve_nfo: false },
	].flatMap((flags) =>
		(['missing', 'corrupt', 'unreadable'] as const).map((storage) => ({ flags, storage })),
	),
)(
	'restored Update $flags with $storage recovery cannot invent original flags',
	async ({ flags, storage }) => {
		let current = fixture({ update: true });
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
		const apply = vi
			.spyOn(apiClient, 'updateBatchJob')
			.mockImplementationOnce(async () => {
				current = failed(true);
				throw new Error('Response lost');
			})
			.mockResolvedValue({ message: 'unexpected' });
		const first = await mount();
		await first.state.updateAll(flags);
		first.view.unmount();
		first.client.clear();
		if (storage === 'missing') sessionStorage.removeItem(key);
		if (storage === 'corrupt') sessionStorage.setItem(key, '{bad');
		if (storage === 'unreadable') blockRecoveryStorage({ get: true });
		const { state } = await mount();
		expect(state.editedMovies.size).toBe(0);
		await state.retryFailed();
		expect(apply).toHaveBeenCalledOnce();
		expect(state.canRetryFailed).toBe(false);
	},
);
