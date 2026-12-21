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

it.each(['copy', 'hardlink', 'softlink'] as const)(
	'in-memory %s options win over an externally replaced matching-receipt move record',
	async (operation) => {
		let current = fixture();
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
		const apply = vi
			.spyOn(apiClient, 'organizeBatchJob')
			.mockImplementationOnce(async () => {
				current = failedGeneration(current, 1);
				return { message: 'Original operation accepted', apply_generation: 1 };
			})
			.mockResolvedValue({ message: 'Retry accepted', apply_generation: 2 });
		const { state } = await mount();
		state.organizeOperation = operation;
		await settleAcceptedApply(state, 1, () => state.organizeAll(true, true));
		expect(state.canRetryFailed).toBe(true);
		sessionStorage.setItem(
			key,
			JSON.stringify({
				jobId: 'retry-job',
				operation: 'organize',
				operationMode: 'organize',
				preApplyGeneration: 0,
				acceptedApplyGeneration: 1,
				destination: '/synthetic/output',
				skipNfo: false,
				skipDownload: false,
				organizeOperation: 'move',
				failed: { [filePath]: 'Older move failure' },
				succeeded: [],
				eligibleFilePaths: [filePath],
			}),
		);
		state.organizeOperation = 'hardlink';
		await state.retryLoad();
		expect(state.organizeOperation).toBe('hardlink');
		await state.retryFailed();
		expect(apply).toHaveBeenCalledTimes(2);
		expect(apply.mock.calls[1][1]).toMatchObject({
			copy_only: true,
			link_mode: operation === 'hardlink' ? 'hard' : operation === 'softlink' ? 'soft' : undefined,
			skip_nfo: true,
			skip_download: true,
			retry_file_paths: [filePath],
		});
	},
);

it.each(operations)(
	'known %s Retry persists new generation authority for the next reload',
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
		expect(apply).toHaveBeenCalledTimes(2);
		expect(first.state.job?.apply_generation).toBe(2);
		const record = JSON.parse(sessionStorage.getItem(key)!);
		expect(record).toMatchObject({
			preApplyGeneration: 1,
			acceptedApplyGeneration: 2,
			destination: '/synthetic/output',
			operationMode: 'organize',
			organizeOperation: operation,
			skipNfo: true,
			skipDownload: true,
		});
		first.view.unmount();
		first.client.clear();
		const restored = await mount();
		await waitFor(() => expect(restored.state.organizing).toBe(false));
		expect(restored.state.canRetryFailed).toBe(true);
		await restored.state.retryFailed();
		expect(apply).toHaveBeenCalledTimes(3);
		expect(apply.mock.calls[2][1]).toMatchObject({
			copy_only: operation !== 'move',
			link_mode: operation === 'hardlink' ? 'hard' : operation === 'softlink' ? 'soft' : undefined,
			skip_nfo: true,
			skip_download: true,
			retry_file_paths: [filePath],
		});
	},
);
