import { waitFor } from '@testing-library/svelte';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { apiClient } from '$lib/api/client';
import {
	createReviewRetryHarness,
	defaultRetryFilePath as filePath,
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
afterEach(() => teardown());
const operations = ['move', 'copy', 'hardlink', 'softlink'] as const;
const cases = operations.flatMap((operation) =>
	['missing', 'corrupt', 'quota'].map((storage) => ({ operation, storage })),
);
it.each(cases)(
	'restored $operation with $storage recovery cannot silently dispatch default move',
	async ({ operation, storage }) => {
		let current = fixture();
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
		const apply = vi
			.spyOn(apiClient, 'organizeBatchJob')
			.mockImplementationOnce(async () => {
				current.status = 'failed';
				current.apply_generation = 1;
				current.failed = 1;
				current.completed = 0;
				current.results[filePath].status = 'failed';
				current.results[filePath].error_code = 'credit_conflict';
				throw new Error('Synthetic response lost after original operation failed credit gate');
			})
			.mockResolvedValue({} as never);
		const first = await mount();
		first.state.organizeOperation = operation;
		if (storage === 'quota') {
			const setItem = Storage.prototype.setItem;
			vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (this: Storage, k, v) {
				if (k === key) throw new DOMException('Quota full', 'QuotaExceededError');
				return setItem.call(this, k, v);
			});
		}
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
			...(operation === 'hardlink' || operation === 'softlink'
				? { link_mode: operation === 'hardlink' ? 'hard' : 'soft' }
				: {}),
		});
		first.view.unmount();
		first.client.clear();
		if (storage === 'missing') sessionStorage.removeItem(key);
		if (storage === 'corrupt') sessionStorage.setItem(key, '{broken');
		const restored = await mount();
		expect(restored.state.editedMovies.size).toBe(0);
		apply.mockClear();
		await restored.state.retryFailed();
		// The server fixture intentionally carries no original copy/link operation.
		// A restored retry has no authority to choose move, even if that happened to be the old choice.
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
		if (storage === 'quota') {
			const setItem = Storage.prototype.setItem;
			vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (this: Storage, k, v) {
				if (k === key) throw new DOMException('Quota full', 'QuotaExceededError');
				return setItem.call(this, k, v);
			});
		}
		await settleAcceptedApply(state, 1, () =>
			state.organizeAll(true, true, {
				operation_mode: 'metadata-artwork',
				destination: '',
				skip_nfo: true,
				skip_download: true,
			}),
		);
		expect(state.canRetryFailed).toBe(true);
		if (storage === 'readable') {
			expect(JSON.parse(sessionStorage.getItem(key)!)).toMatchObject({
				acceptedApplyGeneration: 1,
			});
		} else {
			expect(sessionStorage.getItem(key)).toBeNull();
		}
		state.organizeOperation = operation === 'move' ? 'copy' : 'move';
		state.destinationPath = '/synthetic/current-control-output';
		state.job!.operation_mode_override = 'metadata-artwork';
		await state.retryFailed();
		expect(apply).toHaveBeenCalledTimes(2);
		expect(apply.mock.calls[1][1]).toMatchObject({
			destination: '/synthetic/output',
			operation_mode: 'organize',
			copy_only: operation !== 'move',
			link_mode: operation === 'hardlink' ? 'hard' : operation === 'softlink' ? 'soft' : undefined,
			skip_nfo: true,
			skip_download: true,
			retry_file_paths: [filePath],
			overrides: { operation_mode: 'metadata-artwork' },
		});
	},
);

it('status rows alone cannot invent a known retry operation', async () => {
	const current = fixture();
	current.status = 'failed';
	current.failed = 1;
	current.completed = 0;
	current.results[filePath].status = 'failed';
	current.results[filePath].error_code = 'credit_conflict';
	vi.spyOn(apiClient, 'getBatchJob').mockResolvedValue(current);
	const apply = vi.spyOn(apiClient, 'organizeBatchJob').mockResolvedValue({} as never);
	const { state } = await mount();
	state.fileStatuses.set(filePath, { status: 'failed', error: 'Credit gate' });
	await state.retryFailed();
	expect(apply).not.toHaveBeenCalled();
});

it('an old recovery generation cannot authorize the newer server attempt', async () => {
	const current = fixture();
	current.status = 'failed';
	current.apply_generation = 2;
	current.failed = 1;
	current.completed = 0;
	current.results[filePath].status = 'failed';
	current.results[filePath].error_code = 'credit_conflict';
	// This record describes generation 1's move. Generation 2 was started elsewhere,
	// and its copy/link operation is absent from the server response.
	sessionStorage.setItem(
		key,
		JSON.stringify({
			jobId: 'retry-job',
			operation: 'organize',
			operationMode: 'organize',
			preApplyGeneration: 0,
			acceptedApplyGeneration: 1,
			destination: '/synthetic/output',
			skipNfo: true,
			skipDownload: true,
			failed: { [filePath]: 'Old failure' },
			succeeded: [],
			organizeOperation: 'move',
			eligibleFilePaths: [filePath],
		}),
	);
	vi.spyOn(apiClient, 'getBatchJob').mockResolvedValue(current);
	const apply = vi.spyOn(apiClient, 'organizeBatchJob').mockResolvedValue({} as never);
	const { state } = await mount();
	await waitFor(() => expect(state.organizing).toBe(false));
	expect(JSON.parse(sessionStorage.getItem(key)!)).toHaveProperty('acceptedApplyGeneration', 1);
	expect(state.canRetryFailed).toBe(false);
	await state.retryFailed();
	expect(apply).not.toHaveBeenCalled();
});

it('route changes and A-B-A do not inherit a lost-storage retry context', async () => {
	let a = fixture();
	const b = fixture();
	b.id = 'other-job';
	b.status = 'failed';
	b.apply_generation = 1;
	b.results[filePath].status = 'failed';
	b.results[filePath].error_code = 'credit_conflict';
	vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async (id) =>
		structuredClone(id === 'other-job' ? b : a),
	);
	const apply = vi
		.spyOn(apiClient, 'organizeBatchJob')
		.mockImplementationOnce(async () => {
			a = failedGeneration(a, 1);
			return { message: 'Apply accepted', apply_generation: 1 };
		})
		.mockResolvedValue({} as never);
	const { state, view } = await mount();
	const setItem = Storage.prototype.setItem;
	vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (this: Storage, k, v) {
		if (k.startsWith('javinizer.review.applyRecovery.'))
			throw new DOMException('Quota full', 'QuotaExceededError');
		return setItem.call(this, k, v);
	});
	state.organizeOperation = 'copy';
	await settleAcceptedApply(state, 1, () => state.organizeAll());
	expect(state.canRetryFailed).toBe(true);
	expect(sessionStorage.getItem(key)).toBeNull();
	apply.mockClear();
	await view.rerender({ jobId: 'other-job' });
	await waitFor(() => expect(state.job?.id).toBe('other-job'));
	state.fileStatuses.set(filePath, { status: 'failed', error: 'Server failure' });
	await state.retryFailed();
	expect(apply).not.toHaveBeenCalled();
	await view.rerender({ jobId: 'retry-job' });
	await state.retryLoad();
	await waitFor(() => expect(state.job?.id).toBe('retry-job'));
	state.fileStatuses.set(filePath, { status: 'failed', error: 'Server failure' });
	await state.retryFailed();
	expect(apply).not.toHaveBeenCalled();
});

it.each(operations)(
	'readable generation-matched %s recovery keeps the operation after reload',
	async (operation) => {
		const current = fixture();
		current.status = 'failed';
		current.apply_generation = 1;
		current.failed = 1;
		current.completed = 0;
		current.results[filePath].status = 'failed';
		current.results[filePath].error_code = 'credit_conflict';
		sessionStorage.setItem(
			key,
			JSON.stringify({
				jobId: 'retry-job',
				operation: 'organize',
				operationMode: 'organize',
				preApplyGeneration: 0,
				acceptedApplyGeneration: 1,
				destination: '/synthetic/output',
				skipNfo: true,
				skipDownload: true,
				failed: { [filePath]: 'Credit failure' },
				succeeded: [],
				organizeOperation: operation,
				eligibleFilePaths: [filePath],
			}),
		);
		vi.spyOn(apiClient, 'getBatchJob').mockResolvedValue(current);
		const apply = vi.spyOn(apiClient, 'organizeBatchJob').mockResolvedValue({} as never);
		const { state } = await mount();
		await waitFor(() => expect(state.organizing).toBe(false));
		state.organizeOperation = operation === 'move' ? 'copy' : 'move';
		await state.retryFailed();
		expect(apply).toHaveBeenCalledOnce();
		expect(apply.mock.calls[0][1]).toMatchObject({
			copy_only: operation !== 'move',
			link_mode: operation === 'hardlink' ? 'hard' : operation === 'softlink' ? 'soft' : undefined,
			retry_file_paths: [filePath],
		});
	},
);

it('unreadable recovery storage leaves a restored failure safely blocked', async () => {
	const current = fixture();
	current.status = 'failed';
	current.apply_generation = 1;
	current.failed = 1;
	current.completed = 0;
	current.results[filePath].status = 'failed';
	current.results[filePath].error_code = 'credit_conflict';
	const getItem = Storage.prototype.getItem;
	vi.spyOn(Storage.prototype, 'getItem').mockImplementation(function (this: Storage, k) {
		if (k === key) throw new DOMException('Storage blocked', 'SecurityError');
		return getItem.call(this, k);
	});
	const removeItem = Storage.prototype.removeItem;
	vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(function (this: Storage, k) {
		if (k === key) throw new DOMException('Storage blocked', 'SecurityError');
		return removeItem.call(this, k);
	});
	vi.spyOn(apiClient, 'getBatchJob').mockResolvedValue(current);
	const apply = vi.spyOn(apiClient, 'organizeBatchJob').mockResolvedValue({} as never);
	const { state } = await mount();
	await state.retryFailed();
	expect(apply).not.toHaveBeenCalled();
});

it('revokes same-session context when a newer external attempt replaces it', async () => {
	let current = fixture();
	vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
	const apply = vi.spyOn(apiClient, 'organizeBatchJob').mockImplementation(async () => {
		current = failedGeneration(current, 1);
		return { message: 'Apply accepted', apply_generation: 1 };
	});
	const { state } = await mount();
	state.organizeOperation = 'copy';
	await settleAcceptedApply(state, 1, () => state.organizeAll());
	expect(state.canRetryFailed).toBe(true);
	sessionStorage.removeItem(key);
	current = failedGeneration(current, 2);
	await state.retryLoad();
	state.fileStatuses.set(filePath, { status: 'failed', error: 'New attempt failed' });
	expect(state.canRetryFailed).toBe(false);
	await state.retryFailed();
	expect(apply).toHaveBeenCalledOnce();
});

it('does not retry a known operation when all failed files are excluded', async () => {
	let current = fixture();
	vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
	const apply = vi.spyOn(apiClient, 'organizeBatchJob').mockImplementation(async () => {
		current = failedGeneration(current, 1);
		return { message: 'Apply accepted', apply_generation: 1 };
	});
	const { state } = await mount();
	await settleAcceptedApply(state, 1, () => state.organizeAll());
	expect(state.canRetryFailed).toBe(true);
	state.job!.excluded = { [filePath]: true };
	await state.retryFailed();
	expect(apply).toHaveBeenCalledOnce();
});

it('retries authoritative failed paths with acknowledged options despite quota failure', async () => {
	let current = fixture();
	vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
	const setItem = Storage.prototype.setItem;
	vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (this: Storage, k, v) {
		if (k === key) throw new DOMException('Quota full', 'QuotaExceededError');
		return setItem.call(this, k, v);
	});
	const apply = vi
		.spyOn(apiClient, 'organizeBatchJob')
		.mockImplementationOnce(async () => {
			current = failedGeneration(current, 1);
			return { message: 'Apply accepted', apply_generation: 1 };
		})
		.mockResolvedValue({ message: 'Retry accepted', apply_generation: 2 });
	const { state } = await mount();
	state.organizeOperation = 'hardlink';
	await settleAcceptedApply(state, 1, () => state.organizeAll(true, true));
	// Retry can recover the paths from authoritative rows even without local row state.
	state.fileStatuses.clear();
	expect(state.fileStatuses.size).toBe(0);
	expect(state.canRetryFailed).toBe(true);
	state.organizeOperation = 'move';
	await state.retryFailed();
	expect(apply).toHaveBeenCalledTimes(2);
	expect(apply.mock.calls[1][1]).toMatchObject({
		copy_only: true,
		link_mode: 'hard',
		skip_nfo: true,
		skip_download: true,
		retry_file_paths: [filePath],
	});
});
