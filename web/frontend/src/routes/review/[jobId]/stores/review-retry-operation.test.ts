import { waitFor } from '@testing-library/svelte';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { apiClient } from '$lib/api/client';
import type { BatchJobResponse } from '$lib/api/types';
import { toastStore } from '$lib/stores/toast';
import { deferred } from '$lib/test-fixtures';
import {
	blockRecoveryStorage,
	createReviewRetryHarness,
	defaultRetryFilePath as filePath,
	linkModeFor,
	makeRecoveryRecord,
	organizeOperations as operations,
	retryRecoveryKey as key,
} from './review-retry-test-harness';

vi.mock('$app/environment', () => ({ browser: true }));
vi.mock('$lib/query/queries', () => ({ createConfigQuery: () => ({ data: null }) }));
vi.mock('$lib/stores/websocket', () => ({
	websocketStore: { subscribe: () => () => {}, clearMessages: vi.fn() },
}));

const { fixture, failedGeneration, settleAcceptedApply, mount, setup, teardown } =
	createReviewRetryHarness();

beforeEach(setup);
afterEach(() => teardown(() => toastStore.clear()));

it.each(
	operations.flatMap((operation) =>
		['missing', 'corrupt', 'quota'].map((storage) => ({ operation, storage })),
	),
)(
	'restored $operation with $storage recovery cannot silently dispatch default move',
	async ({ operation, storage }) => {
		let current = fixture();
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
		const apply = vi
			.spyOn(apiClient, 'organizeBatchJob')
			.mockImplementationOnce(async () => {
				current = failedGeneration(current, 1);
				throw new Error('Synthetic response lost');
			})
			.mockResolvedValue({} as never);
		const first = await mount();
		first.state.organizeOperation = operation;
		if (storage === 'quota') blockRecoveryStorage({ set: true });
		await first.state.organizeAll();
		expect(apply).toHaveBeenCalledOnce();
		await first.state.retryLoad();
		expect(first.state.job?.apply_generation).toBe(1);
		expect(first.state.canRetryFailed).toBe(false);
		expect(sessionStorage.getItem(key)).toBeNull();
		await first.state.retryFailed();
		expect(apply).toHaveBeenCalledOnce();
		expect(apply.mock.calls[0][1]).toMatchObject({
			copy_only: operation !== 'move',
			...(linkModeFor(operation) ? { link_mode: linkModeFor(operation) } : {}),
		});
		first.view.unmount();
		first.client.clear();
		if (storage === 'missing') sessionStorage.removeItem(key);
		if (storage === 'corrupt') sessionStorage.setItem(key, '{broken');
		const restored = await mount();
		expect(restored.state.editedMovies.size).toBe(0);
		apply.mockClear();
		await restored.state.retryFailed();
		expect(apply).not.toHaveBeenCalled();
	},
);

it.each(
	operations.flatMap((operation) =>
		['readable', 'quota'].map((storage) => ({ operation, storage })),
	),
)(
	'same-session $operation retry preserves original operation with $storage storage',
	async ({ operation, storage }) => {
		let current = fixture();
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
		const apply = vi
			.spyOn(apiClient, 'organizeBatchJob')
			.mockImplementationOnce(async () => {
				current = failedGeneration(current, 1);
				return { message: 'Apply accepted', apply_generation: 1 };
			})
			.mockResolvedValue({ message: 'Retry accepted', apply_generation: 2 });
		const { state } = await mount();
		state.organizeOperation = operation;
		if (storage === 'quota') blockRecoveryStorage({ set: true });
		await settleAcceptedApply(state, 1, () =>
			state.organizeAll(true, true, {
				operation_mode: 'metadata-artwork',
				destination: '',
				skip_nfo: true,
				skip_download: true,
			}),
		);
		expect(state.canRetryFailed).toBe(true);
		if (storage === 'readable')
			expect(JSON.parse(sessionStorage.getItem(key)!)).toMatchObject({
				acceptedApplyGeneration: 1,
			});
		else expect(sessionStorage.getItem(key)).toBeNull();
		state.organizeOperation = operation === 'move' ? 'copy' : 'move';
		state.destinationPath = '/synthetic/current-control-output';
		state.job!.operation_mode_override = 'metadata-artwork';
		await state.retryFailed();
		expect(apply).toHaveBeenCalledTimes(2);
		expect(apply.mock.calls[1][1]).toMatchObject({
			destination: '/synthetic/output',
			operation_mode: 'organize',
			copy_only: operation !== 'move',
			link_mode: linkModeFor(operation),
			skip_nfo: true,
			skip_download: true,
			retry_file_paths: [filePath],
			overrides: { operation_mode: 'metadata-artwork' },
		});
	},
);

it.each(operations)(
	'readable generation-matched %s recovery keeps operation and persists next generation',
	async (operation) => {
		let current = fixture();
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
		let launches = 0;
		const apply = vi.spyOn(apiClient, 'organizeBatchJob').mockImplementation(async () => {
			launches += 1;
			current = failedGeneration(current, launches);
			return { message: 'Apply accepted', apply_generation: launches };
		});
		const first = await mount();
		first.state.organizeOperation = operation;
		await settleAcceptedApply(first.state, 1, () => first.state.organizeAll(true, true));
		first.state.organizeOperation = operation === 'move' ? 'copy' : 'move';
		await settleAcceptedApply(first.state, 2, () => first.state.retryFailed());
		expect(JSON.parse(sessionStorage.getItem(key)!)).toMatchObject({
			preApplyGeneration: 1,
			acceptedApplyGeneration: 2,
			organizeOperation: operation,
			skipNfo: true,
			skipDownload: true,
		});
		first.view.unmount();
		first.client.clear();
		const restored = await mount();
		await waitFor(() => expect(restored.state.organizing).toBe(false));
		expect(restored.state.canRetryFailed).toBe(true);
		restored.state.organizeOperation = operation === 'move' ? 'copy' : 'move';
		await restored.state.retryFailed();
		expect(apply).toHaveBeenCalledTimes(3);
		expect(apply.mock.calls[2][1]).toMatchObject({
			copy_only: operation !== 'move',
			link_mode: linkModeFor(operation),
			skip_nfo: true,
			skip_download: true,
			retry_file_paths: [filePath],
		});
	},
);

it('blocks unverified status rows, old recovery generations, unreadable storage, excluded files, A-B-A routes, and external revocations', async () => {
	const failed1 = failedGeneration(fixture(), 1);
	vi.spyOn(apiClient, 'getBatchJob').mockResolvedValue(failed1);
	const apply = vi.spyOn(apiClient, 'organizeBatchJob').mockResolvedValue({} as never);
	const h1 = await mount();
	h1.state.fileStatuses.set(filePath, { status: 'failed', error: 'Credit gate' });
	await h1.state.retryFailed();
	expect(apply).not.toHaveBeenCalled();
	h1.view.unmount();

	const failed2 = failedGeneration(fixture(), 2);
	sessionStorage.setItem(key, JSON.stringify(makeRecoveryRecord({ acceptedApplyGeneration: 1 })));
	vi.mocked(apiClient.getBatchJob).mockResolvedValue(failed2);
	const h2 = await mount();
	await waitFor(() => expect(h2.state.organizing).toBe(false));
	expect(h2.state.canRetryFailed).toBe(false);
	await h2.state.retryFailed();
	expect(apply).not.toHaveBeenCalled();
	h2.view.unmount();

	const unreads = blockRecoveryStorage({ get: true, remove: true });
	vi.mocked(apiClient.getBatchJob).mockResolvedValue(failed1);
	const h3 = await mount();
	await h3.state.retryFailed();
	expect(apply).not.toHaveBeenCalled();
	unreads.forEach((s) => s.mockRestore());
	h3.view.unmount();
	sessionStorage.clear();

	let current = fixture();
	const other = failedGeneration(fixture(), 1);
	other.id = 'other-job';
	vi.mocked(apiClient.getBatchJob).mockImplementation(async (id) =>
		structuredClone(id === 'other-job' ? other : current),
	);
	apply.mockImplementationOnce(async () => {
		current = failedGeneration(current, 1);
		return { message: 'Apply accepted', apply_generation: 1 } as never;
	});
	const quotaSpies = blockRecoveryStorage({ set: true, prefix: true });
	const h4 = await mount();
	h4.state.organizeOperation = 'copy';
	await settleAcceptedApply(h4.state, 1, () => h4.state.organizeAll(true, true));
	h4.state.job!.excluded = { [filePath]: true };
	await h4.state.retryFailed();
	expect(apply).toHaveBeenCalledOnce();
	h4.state.job!.excluded = {};
	h4.state.fileStatuses.clear();
	apply.mockResolvedValueOnce({ message: 'Retry accepted', apply_generation: 2 } as never);
	await h4.state.retryFailed();
	expect(apply).toHaveBeenCalledTimes(2);
	expect(apply.mock.calls[1][1]).toMatchObject({ copy_only: true, retry_file_paths: [filePath] });

	apply.mockClear();
	await h4.view.rerender({ jobId: 'other-job' });
	await waitFor(() => expect(h4.state.job?.id).toBe('other-job'));
	h4.state.fileStatuses.set(filePath, { status: 'failed', error: 'Server failure' });
	await h4.state.retryFailed();
	expect(apply).not.toHaveBeenCalled();
	await h4.view.rerender({ jobId: 'retry-job' });
	await h4.state.retryLoad();
	h4.state.fileStatuses.set(filePath, { status: 'failed', error: 'Server failure' });
	await h4.state.retryFailed();
	expect(apply).not.toHaveBeenCalled();
	quotaSpies.forEach((s) => s.mockRestore());
	h4.view.unmount();

	let revCurrent = fixture();
	vi.mocked(apiClient.getBatchJob).mockImplementation(async () => structuredClone(revCurrent));
	apply.mockReset().mockImplementation(async () => {
		revCurrent = failedGeneration(revCurrent, 1);
		return { message: 'Apply accepted', apply_generation: 1 } as never;
	});
	const h5 = await mount();
	await settleAcceptedApply(h5.state, 1, () => h5.state.organizeAll());
	sessionStorage.removeItem(key);
	revCurrent = failedGeneration(revCurrent, 2);
	await h5.state.retryLoad();
	h5.state.fileStatuses.set(filePath, { status: 'failed', error: 'New attempt failed' });
	expect(h5.state.canRetryFailed).toBe(false);
	await h5.state.retryFailed();
	expect(apply).toHaveBeenCalledOnce();
});

it.each(['copy', 'hardlink', 'softlink'] as const)(
	'context precedence and stale-storage recovery boundaries for %s',
	async (operation) => {
		let current = fixture();
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
		let launches = 0;
		const apply = vi.spyOn(apiClient, 'organizeBatchJob').mockImplementation(async () => {
			launches += 1;
			current = failedGeneration(current, launches);
			return { message: 'Accepted', apply_generation: launches };
		});
		const { state, view, client } = await mount();
		state.organizeOperation = operation;
		await settleAcceptedApply(state, 1, () => state.organizeAll(true, true));
		const olderRecord = sessionStorage.getItem(key)!;
		sessionStorage.setItem(
			key,
			JSON.stringify(
				makeRecoveryRecord({ skipNfo: false, skipDownload: false, organizeOperation: 'move' }),
			),
		);
		state.organizeOperation = 'hardlink';
		await state.retryLoad();
		expect(state.organizeOperation).toBe('hardlink');
		await settleAcceptedApply(state, 2, () => state.retryFailed());
		expect(apply).toHaveBeenCalledTimes(2);
		expect(apply.mock.calls[1][1]).toMatchObject({
			copy_only: true,
			link_mode: linkModeFor(operation),
			skip_nfo: true,
			skip_download: true,
		});

		sessionStorage.setItem(key, olderRecord);
		const setSpies = blockRecoveryStorage({ set: true });
		state.organizeOperation = operation;
		await settleAcceptedApply(state, 3, () => state.organizeAll(true, true));
		await settleAcceptedApply(state, 4, () => state.retryFailed());
		expect(apply.mock.calls.at(-1)?.[1]).toMatchObject({
			copy_only: true,
			link_mode: linkModeFor(operation),
			skip_nfo: true,
			skip_download: true,
		});
		setSpies.forEach((s) => s.mockRestore());

		sessionStorage.setItem(key, olderRecord);
		const blocked = blockRecoveryStorage({ set: true, remove: true });
		const callsBefore = apply.mock.calls.length;
		await state.organizeAll(true, true);
		expect(apply).toHaveBeenCalledTimes(callsBefore);
		await state.retryFailed();
		expect(apply).toHaveBeenCalledTimes(callsBefore);
		blocked.forEach((s) => s.mockRestore());

		sessionStorage.setItem(key, olderRecord);
		apply.mockRejectedValueOnce(new Error('Lost response'));
		const setSpies2 = blockRecoveryStorage({ set: true });
		await state.organizeAll(true, true);
		expect(state.canRetryFailed).toBe(false);
		expect(sessionStorage.getItem(key)).toBeNull();
		setSpies2.forEach((s) => s.mockRestore());
		view.unmount();
		client.clear();
		const restored = await mount();
		await waitFor(() => expect(restored.state.organizing).toBe(false));
		apply.mockClear();
		await restored.state.retryFailed();
		expect(apply).not.toHaveBeenCalled();
	},
);

it.each([
	{ name: 'verified missing recovery', readDenied: false, removeDenied: true, allowed: true },
	{
		name: 'unreadable and unremovable recovery',
		readDenied: true,
		removeDenied: true,
		allowed: false,
	},
	{
		name: 'unreadable but removable recovery',
		readDenied: true,
		removeDenied: false,
		allowed: true,
	},
])(
	'storage boundary for $name does not guess prior authority',
	async ({ readDenied, removeDenied, allowed }) => {
		let current = fixture();
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
		const apply = vi
			.spyOn(apiClient, 'organizeBatchJob')
			.mockImplementationOnce(async () => {
				current = failedGeneration(current, 1);
				return { message: 'Apply accepted', apply_generation: 1 };
			})
			.mockResolvedValue({ message: 'Retry accepted', apply_generation: 2 });
		const { state } = await mount();
		blockRecoveryStorage({ get: readDenied, set: true, remove: removeDenied });
		state.organizeOperation = 'copy';
		if (allowed) {
			await settleAcceptedApply(state, 1, () => state.organizeAll(true, true));
			expect(state.canRetryFailed).toBe(true);
		} else {
			await state.organizeAll(true, true);
			expect(state.canRetryFailed).toBe(false);
		}
		expect(apply).toHaveBeenCalledTimes(allowed ? 1 : 0);
		await state.retryFailed();
		expect(apply).toHaveBeenCalledTimes(allowed ? 2 : 0);
	},
);

it('handles unrevokeable stale update settings, blocked-storage recovery banner, and pre-hydration validated records', async () => {
	let current = fixture({ update: true });
	vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
	const update = vi
		.spyOn(apiClient, 'updateBatchJob')
		.mockImplementationOnce(async () => {
			current = failedGeneration(current, 1, filePath, true);
			return { message: 'Original update accepted', apply_generation: 1 };
		})
		.mockResolvedValue({} as never);
	const h1 = await mount();
	await settleAcceptedApply(h1.state, 1, () =>
		h1.state.updateAll({ force_overwrite: true, preserve_nfo: false }),
	);
	const blocked = blockRecoveryStorage({ set: true, remove: true });
	await h1.state.updateAll({ force_overwrite: false, preserve_nfo: true });
	expect(update).toHaveBeenCalledOnce();
	expect(h1.state.canRetryFailed).toBe(false);
	await h1.state.retryFailed();
	expect(update).toHaveBeenCalledOnce();
	blocked.forEach((s) => s.mockRestore());
	h1.view.unmount();

	vi.mocked(apiClient.getBatchJob).mockResolvedValue(failedGeneration(fixture(), 1));
	const organize = vi.spyOn(apiClient, 'organizeBatchJob').mockResolvedValue({} as never);
	const h2 = await mount();
	sessionStorage.setItem(
		key,
		JSON.stringify(makeRecoveryRecord({ skipNfo: false, skipDownload: false })),
	);
	const [setSpy, remSpy] = blockRecoveryStorage({ set: true, remove: true });
	h2.state.organizeOperation = 'copy';
	await h2.state.organizeAll();
	expect(h2.state.refreshError).toMatch(/no new operation was started/i);
	await h2.state.retryLoad();
	expect(h2.state.refreshError).toMatch(/restore access/i);
	expect(organize).not.toHaveBeenCalled();
	remSpy.mockRestore();
	await h2.state.retryLoad();
	expect(h2.state.refreshError).toBeNull();
	expect(h2.state.canRetryFailed).toBe(false);
	setSpy.mockRestore();
	await h2.state.organizeAll();
	expect(organize).toHaveBeenCalledOnce();
	expect(organize.mock.calls[0][1].copy_only).toBe(true);
	h2.view.unmount();

	for (const operation of ['organize', 'update'] as const) {
		sessionStorage.clear();
		vi.mocked(apiClient.getBatchJob).mockResolvedValue(
			failedGeneration(fixture({ update: operation === 'update' }), 1),
		);
		const spy = vi
			.spyOn(apiClient, operation === 'update' ? 'updateBatchJob' : 'organizeBatchJob')
			.mockReset()
			.mockResolvedValue({ message: 'Retry accepted', apply_generation: 2 } as never);
		const h = await mount();
		sessionStorage.setItem(
			key,
			JSON.stringify(
				makeRecoveryRecord({
					operation,
					organizeOperation: 'copy',
					updateOptions: { preserve_nfo: true },
				}),
			),
		);
		await h.state.retryFailed();
		expect(spy).toHaveBeenCalledOnce();
		expect(spy.mock.calls[0][1]).toMatchObject({ retry_file_paths: [filePath] });
		h.view.unmount();
	}
});

it.each(
	(['organize', 'update'] as const).flatMap((operation) =>
		(['missing', 'write-failed'] as const).flatMap((recovery) =>
			(['failed', 'pending'] as const).map((refresh) => ({ operation, recovery, refresh })),
		),
	),
)(
	'blocks $operation retry with $recovery recovery and $refresh refresh',
	async ({ operation, recovery, refresh }) => {
		const job = fixture({
			update: operation === 'update',
			includeCode: false,
			includeApplyPlan: false,
		});
		const read = vi.spyOn(apiClient, 'getBatchJob').mockResolvedValue(job);
		const apply = vi
			.spyOn(apiClient, operation === 'organize' ? 'organizeBatchJob' : 'updateBatchJob')
			.mockResolvedValue({} as never);
		const save = vi.spyOn(apiClient, 'updateBatchMovie').mockResolvedValue({} as never);
		const warning = vi.spyOn(toastStore, 'warning');
		const { state } = await mount();
		if (recovery === 'write-failed') {
			const [setSpy] = blockRecoveryStorage({ set: true });
			apply.mockRejectedValueOnce(new Error('Initial failure'));
			await (operation === 'organize' ? state.organizeAll() : state.updateAll());
			expect(setSpy.mock.calls.some(([k]: unknown[]) => k === key)).toBe(true);
			apply.mockClear();
		}
		state.fileStatuses.set(filePath, { status: 'failed', error: 'Synthetic failed file' });
		const pending = deferred<BatchJobResponse>();
		if (refresh === 'failed') read.mockRejectedValueOnce(new Error('Refresh failed'));
		else read.mockReturnValueOnce(pending.promise);
		const refreshing = state.refreshAfterCollision('movie');
		if (refresh === 'failed') await refreshing;
		await state.retryFailed();
		await state.retryFailed();
		expect(apply).not.toHaveBeenCalled();
		expect(save).not.toHaveBeenCalled();
		expect(warning).toHaveBeenCalledTimes(2);
		if (refresh === 'pending') {
			pending.resolve(job);
			await refreshing;
		} else await state.retryLoad();
		expect(state.refreshError).toBeNull();
		await state.retryFailed();
		expect(apply).not.toHaveBeenCalled();
	},
);
