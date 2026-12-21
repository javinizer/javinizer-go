import { waitFor } from '@testing-library/svelte';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { apiClient } from '$lib/api/client';
import type { BatchJobResponse } from '$lib/api/types';
import { toastStore } from '$lib/stores/toast';
import {
	createReviewRetryHarness,
	retryRecoveryKey as recoveryKey,
} from './review-retry-test-harness';

vi.mock('$app/environment', () => ({ browser: true }));
vi.mock('$lib/query/queries', () => ({ createConfigQuery: () => ({ data: null }) }));
vi.mock('$lib/stores/websocket', () => ({
	websocketStore: { subscribe: () => () => {}, clearMessages: vi.fn() },
}));

const filePath = '/synthetic/movie.mp4';
const harness = createReviewRetryHarness({ destination: '/synthetic/destination' });
const job = (update: boolean): BatchJobResponse =>
	harness.fixture({ filePath, update, includeCode: false, includeApplyPlan: false });

beforeEach(harness.setup);
afterEach(() => harness.teardown(() => toastStore.clear()));

const cases = (['organize', 'update'] as const).flatMap((operation) =>
	(['missing', 'write-failed'] as const).flatMap((recovery) =>
		(['failed', 'pending'] as const).map((refresh) => ({ operation, recovery, refresh })),
	),
);
it.each(cases)(
	'blocks $operation retry with $recovery recovery and $refresh refresh, without edited overlays',
	async ({ operation, recovery, refresh }) => {
		const fixture = job(operation === 'update');
		const read = vi.spyOn(apiClient, 'getBatchJob').mockResolvedValue(fixture);
		const apply = vi
			.spyOn(apiClient, operation === 'organize' ? 'organizeBatchJob' : 'updateBatchJob')
			.mockResolvedValue({} as never);
		const save = vi.spyOn(apiClient, 'updateBatchMovie').mockResolvedValue({} as never);
		const warning = vi.spyOn(toastStore, 'warning');
		const { state } = await harness.mount();

		if (recovery === 'write-failed') {
			const originalSetItem = Storage.prototype.setItem;
			const storage = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (
				this: Storage,
				key,
				value,
			) {
				if (key === recoveryKey)
					throw new DOMException('Synthetic quota failure', 'QuotaExceededError');
				return originalSetItem.call(this, key, value);
			});
			apply.mockRejectedValueOnce(new Error('Synthetic initial Apply failure'));
			await (operation === 'organize' ? state.organizeAll() : state.updateAll());
			expect(storage.mock.calls.some(([key]) => key === recoveryKey)).toBe(true);
			expect(apply).toHaveBeenCalledOnce();
			apply.mockClear();
		}
		expect(sessionStorage.getItem(recoveryKey)).toBeNull();
		expect(state.editedMovies.size).toBe(0);
		state.fileStatuses.set(filePath, { status: 'failed', error: 'Synthetic failed file' });

		let finishRefresh!: (value: BatchJobResponse) => void;
		if (refresh === 'failed') read.mockRejectedValueOnce(new Error('Authoritative refresh failed'));
		else
			read.mockImplementationOnce(
				() =>
					new Promise((resolve) => {
						finishRefresh = resolve;
					}),
			);
		const refreshing = state.refreshAfterCollision('movie');
		if (refresh === 'failed') await refreshing;
		else await waitFor(() => expect(finishRefresh).toBeTypeOf('function'));

		// Repeated retry clicks must neither dispatch Apply nor mutate failed paths.
		await state.retryFailed();
		await state.retryFailed();
		expect(apply).not.toHaveBeenCalled();
		expect(save).not.toHaveBeenCalled();
		expect(warning).toHaveBeenCalledTimes(2);
		expect(state.organizing).toBe(false);
		expect(state.fileStatuses.get(filePath)?.status).toBe('failed');
		expect(sessionStorage.getItem(recoveryKey)).toBeNull();

		if (refresh === 'pending') {
			finishRefresh(fixture);
			await refreshing;
		} else await state.retryLoad();
		expect(state.refreshError).toBeNull();
		await state.retryFailed();
		// Neither missing recovery nor an unconfirmed launch owns an apply attempt.
		expect(apply).not.toHaveBeenCalled();
		expect(save).not.toHaveBeenCalled();
	},
);
