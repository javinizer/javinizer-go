import { cleanup, render, waitFor } from '@testing-library/svelte';
import type { QueryClient } from '@tanstack/svelte-query';
import { tick } from 'svelte';
import { expect, vi } from 'vitest';
import { apiClient } from '$lib/api/client';
import type { BatchJobResponse } from '$lib/api/types';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import { createTestQueryClient } from '$lib/test-setup';
import Harness from '../../../../../test/harness/ReviewStateHarness.svelte';
import type { createReviewState } from './review-state.svelte';

export const retryJobId = 'retry-job';
export const defaultRetryFilePath = '/synthetic/source.mp4';
export const defaultRetryDestination = '/synthetic/output';
export const retryRecoveryKey = `javinizer.review.applyRecovery.${retryJobId}`;
export const organizeOperations = ['move', 'copy', 'hardlink', 'softlink'] as const;
export const allApplyModes = ['move', 'copy', 'hardlink', 'softlink', 'update'] as const;
export const linkModeFor = (op: string) =>
	op === 'hardlink' ? 'hard' : op === 'softlink' ? 'soft' : undefined;

export interface RetryFixtureOptions {
	filePath?: string;
	update?: boolean;
	destination?: string;
	includeCode?: boolean;
	includeApplyPlan?: boolean;
}

export function createRetryFixture(options: RetryFixtureOptions = {}): BatchJobResponse {
	const filePath = options.filePath ?? defaultRetryFilePath;
	const includeCode = options.includeCode ?? true;
	const includeApplyPlan = options.includeApplyPlan ?? true;
	const movie = includeCode
		? { id: 'movie', code: 'movie', title: 'Synthetic movie', actresses: [], credits: [] }
		: { id: 'movie', title: 'Synthetic movie', actresses: [], credits: [] };

	return {
		id: retryJobId,
		update: options.update ?? false,
		status: 'completed',
		...(options.destination !== undefined
			? { destination: options.destination }
			: includeApplyPlan
				? { destination: defaultRetryDestination }
				: {}),
		...(includeApplyPlan ? { apply_generation: 0 } : {}),
		results: {
			[filePath]: {
				file_path: filePath,
				result_id: 'result',
				movie_id: 'movie',
				status: 'completed',
				movie,
				revision: 1,
			},
		},
		total_files: 1,
		completed: 1,
		failed: 0,
		progress: 100,
		excluded: {},
		...(includeApplyPlan
			? {
					apply_plan: {
						destination: options.destination ?? defaultRetryDestination,
						operation_mode: 'organize',
						nfo_output: 'write',
						media_policy: 'skip',
					},
				}
			: {}),
	} as unknown as BatchJobResponse;
}

export function createFailedGeneration(
	current: BatchJobResponse,
	generation: number,
	filePath = defaultRetryFilePath,
	update?: boolean,
): BatchJobResponse {
	const failed = structuredClone(current);
	if (update !== undefined) failed.update = update;
	failed.status = 'failed';
	failed.apply_generation = generation;
	failed.failed = 1;
	failed.completed = 0;
	failed.results[filePath].status = 'failed';
	failed.results[filePath].error_code = 'credit_conflict';
	return failed;
}

export function makeRecoveryRecord(overrides: Record<string, unknown> = {}) {
	return {
		jobId: retryJobId,
		operation: 'organize',
		operationMode: 'organize',
		preApplyGeneration: 0,
		acceptedApplyGeneration: 1,
		destination: defaultRetryDestination,
		skipNfo: true,
		skipDownload: true,
		organizeOperation: 'move',
		failed: { [defaultRetryFilePath]: 'Credit conflict' },
		succeeded: [],
		eligibleFilePaths: [defaultRetryFilePath],
		...overrides,
	};
}

export function blockRecoveryStorage(
	opts: { get?: boolean; set?: boolean; remove?: boolean; prefix?: boolean } = {},
) {
	const match = (k: string) =>
		opts.prefix ? k.startsWith('javinizer.review.applyRecovery.') : k === retryRecoveryKey;
	const spies: ReturnType<typeof vi.spyOn>[] = [];
	if (opts.get) {
		const orig = Storage.prototype.getItem;
		spies.push(
			vi.spyOn(Storage.prototype, 'getItem').mockImplementation(function (this: Storage, k) {
				if (match(k)) throw new DOMException('Read denied', 'SecurityError');
				return orig.call(this, k);
			}),
		);
	}
	if (opts.set) {
		const orig = Storage.prototype.setItem;
		spies.push(
			vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (this: Storage, k, v) {
				if (match(k)) throw new DOMException('Quota full', 'QuotaExceededError');
				return orig.call(this, k, v);
			}),
		);
	}
	if (opts.remove) {
		const orig = Storage.prototype.removeItem;
		spies.push(
			vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(function (this: Storage, k) {
				if (match(k)) throw new DOMException('Remove denied', 'SecurityError');
				return orig.call(this, k);
			}),
		);
	}
	return spies;
}

export async function settleAcceptedApply(
	state: ReturnType<typeof createReviewState>,
	generation: number,
	apply: () => Promise<void>,
	filePath = defaultRetryFilePath,
) {
	vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
	try {
		await apply();
		await vi.advanceTimersByTimeAsync(1500);
		await tick();
		expect(state.job?.apply_generation).toBe(generation);
		expect(state.organizing).toBe(false);
		expect(state.fileStatuses.get(filePath)?.status).toBe('failed');
	} finally {
		vi.useRealTimers();
	}
}

export function createReviewRetryHarness(options: { destination?: string } = {}) {
	const clients: QueryClient[] = [];
	const destination = options.destination ?? defaultRetryDestination;

	async function mount(jobId = retryJobId) {
		const client = createTestQueryClient({
			defaultOptions: {
				queries: { retry: false, gcTime: 0 },
				mutations: { retry: false, gcTime: 0 },
			},
		});
		clients.push(client);
		let state!: ReturnType<typeof createReviewState>;
		const view = render(
			Harness,
			{
				jobId,
				capture: (value) => {
					state = value;
				},
			},
			{ wrapper: QueryClientWrapper, wrapperProps: { client } },
		);
		await waitFor(() => expect(state.job?.id).toBe(jobId));
		state.destinationPath = destination;
		return { state, view, client };
	}

	function setup() {
		localStorage.clear();
		sessionStorage.clear();
		vi.spyOn(apiClient, 'previewOrganize').mockResolvedValue({} as never);
		vi.spyOn(apiClient, 'getExistingNFO').mockResolvedValue({} as never);
	}

	function teardown(extraCleanup?: () => void) {
		cleanup();
		vi.useRealTimers();
		clients.splice(0).forEach((client) => client.clear());
		vi.restoreAllMocks();
		localStorage.clear();
		sessionStorage.clear();
		extraCleanup?.();
	}

	return {
		clients,
		fixture: createRetryFixture,
		failedGeneration: createFailedGeneration,
		settleAcceptedApply,
		mount,
		setup,
		teardown,
	};
}
