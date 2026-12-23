import { cleanup, waitFor } from '@testing-library/svelte';
import { deferred } from '$lib/test-fixtures';
import { createQueryClientTracker } from '../../../../../test/harness/dom';
import { makeSingleReviewJob } from '../../../../../test/harness/review';
import { mountReviewState } from '../../../../../test/harness/review-mount';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { apiClient } from '$lib/api/client';
import type { BatchJobResponse, VideoCollision, VideoCollisionReport } from '$lib/api/types';
import type { createOrganizeController } from '../logic/organize-controller';

type RefreshResult = { data?: BatchJobResponse; error?: Error };
const boundary = vi.hoisted(() => ({
	refetch: null as ((options: { cancelRefetch: boolean }) => Promise<RefreshResult>) | null,
	organizeDeps: null as Parameters<typeof createOrganizeController>[0] | null,
}));

vi.mock('$app/environment', () => ({ browser: true }));
vi.mock('$lib/query/queries', () => ({ createConfigQuery: () => ({ data: null }) }));
vi.mock('$lib/stores/websocket', () => ({
	websocketStore: { subscribe: () => () => {}, clearMessages: vi.fn() },
}));
vi.mock('@tanstack/svelte-query', async (importOriginal) => {
	const actual = await importOriginal<typeof import('@tanstack/svelte-query')>();
	return {
		...actual,
		createQuery: (...args: Parameters<typeof actual.createQuery>) => {
			const query = actual.createQuery(...args);
			if (args[0]().queryKey[0] !== 'batch-job') return query;
			return new Proxy(query, {
				get(target, property, receiver) {
					if (property === 'refetch' && boundary.refetch) return boundary.refetch;
					return Reflect.get(target, property, receiver);
				},
			});
		},
	};
});
vi.mock('../logic/organize-controller', async (importOriginal) => {
	const actual = await importOriginal<typeof import('../logic/organize-controller')>();
	return {
		...actual,
		createOrganizeController: (deps: Parameters<typeof createOrganizeController>[0]) => {
			boundary.organizeDeps = deps;
			return actual.createOrganizeController(deps);
		},
	};
});

const tracker = createQueryClientTracker();
const filePath = '/synthetic/movie.mp4';
const recoveryKey = 'javinizer.review.applyRecovery.a';

const fixture = (id = 'a', title = 'Initial movie'): BatchJobResponse =>
	makeSingleReviewJob(id, { title });

const mount = () => mountReviewState({ jobId: 'a', clients: tracker.clients });

beforeEach(() => {
	boundary.refetch = null;
	boundary.organizeDeps = null;
	localStorage.clear();
	sessionStorage.clear();
	vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async (id) => fixture(id));
	vi.spyOn(apiClient, 'previewOrganize').mockResolvedValue({} as never);
	vi.spyOn(apiClient, 'getExistingNFO').mockResolvedValue({} as never);
});

afterEach(() => {
	cleanup();
	tracker.clear();
	vi.restoreAllMocks();
	localStorage.clear();
	sessionStorage.clear();
});

it('ignores an accepted-Apply callback after its recovery owner was cleared', async () => {
	const { state } = await mount();
	const request = deferred<never>();
	vi.spyOn(apiClient, 'organizeBatchJob').mockReturnValueOnce(request.promise);
	const applying = state.organizeAll();
	await waitFor(() => expect(apiClient.organizeBatchJob).toHaveBeenCalledOnce());
	expect(sessionStorage.getItem(recoveryKey)).not.toBeNull();
	const deps = boundary.organizeDeps!;
	deps.clearApplyRecovery!();
	deps.setOrganizing(false);
	deps.setOrganizeStatus('idle');
	const newerRecord = JSON.stringify({
		jobId: 'a',
		operation: 'organize',
		preApplyGeneration: 8,
		acceptedApplyGeneration: 9,
		operationMode: 'organize',
		destination: '/synthetic/newer-output',
		skipNfo: false,
		skipDownload: true,
		organizeOperation: 'copy',
		eligibleFilePaths: [filePath],
		failed: { [filePath]: 'Newer owner failure' },
		succeeded: [],
	});
	sessionStorage.setItem(recoveryKey, newerRecord);
	const writes = vi.spyOn(Storage.prototype, 'setItem');
	const removals = vi.spyOn(Storage.prototype, 'removeItem');
	deps.recordApplyAccepted!(1);
	expect(sessionStorage.getItem(recoveryKey)).toBe(newerRecord);
	expect(writes).not.toHaveBeenCalled();
	expect(removals).not.toHaveBeenCalled();
	expect(state.job?.apply_generation).toBe(0);
	expect(state.organizing).toBe(false);
	request.resolve({ apply_generation: 1 } as never);
	await applying;
	expect(sessionStorage.getItem(recoveryKey)).toBe(newerRecord);
});

it('does not install a cloned refresh that starts a newer refresh while being serialized', async () => {
	const { state } = await mount();
	const newer = deferred<RefreshResult>();
	let currentRefresh!: Promise<void>;
	const stale = fixture('a', 'Stale refresh');
	const onClone = vi.fn(() => {
		currentRefresh = state.refreshAfterCollision('a');
		return stale;
	});
	const refetch = vi
		.fn()
		.mockResolvedValueOnce({ data: { ...stale, toJSON: onClone } })
		.mockReturnValueOnce(newer.promise);
	boundary.refetch = refetch;
	await state.refreshAfterCollision('a');
	expect(onClone).toHaveBeenCalledOnce();
	expect(refetch).toHaveBeenCalledTimes(2);
	expect(refetch).toHaveBeenNthCalledWith(2, { cancelRefetch: true });
	expect(state.currentMovie?.title).toBe('Initial movie');
	expect(state.refreshError).toBeNull();
	expect(state.creditWritesBlocked).toBe(true);
	expect(state.beginCreditMutation('credit:new', 'a')).toBeNull();
	newer.resolve({ data: fixture('a', 'Newest confirmed movie') });
	await currentRefresh;
	expect(state.currentMovie?.title).toBe('Newest confirmed movie');
	expect(state.creditWritesBlocked).toBe(false);
});

it('keeps the latest refresh blocked when a superseded same-job refetch throws', async () => {
	const { state } = await mount();
	const stale = deferred<RefreshResult>();
	const newer = deferred<RefreshResult>();
	boundary.refetch = vi.fn().mockReturnValueOnce(stale.promise).mockReturnValueOnce(newer.promise);
	const staleRefresh = state.refreshAfterCollision('a');
	const currentRefresh = state.refreshAfterCollision('a');
	stale.reject(new Error('Obsolete refresh exception'));
	await staleRefresh;
	expect(state.refreshError).toBeNull();
	expect(state.currentMovie?.title).toBe('Initial movie');
	expect(state.creditWritesBlocked).toBe(true);
	expect(state.beginCreditMutation('credit:new', 'a')).toBeNull();
	newer.resolve({ data: fixture('a', 'Newest confirmed movie') });
	await currentRefresh;
	expect(state.currentMovie?.title).toBe('Newest confirmed movie');
	expect(state.creditWritesBlocked).toBe(false);
});

it.each([false, true])(
	'ignores an old-route thrown refresh after navigation (returned to the same job: %s)',
	async (returnToSameJob) => {
		const { state, view } = await mount();
		const stale = deferred<RefreshResult>();
		boundary.refetch = vi.fn().mockReturnValueOnce(stale.promise);
		const staleRefresh = state.refreshAfterCollision('a');
		await view.rerender({ jobId: 'b' });
		await waitFor(() => expect(state.job?.id).toBe('b'));
		if (returnToSameJob) {
			await view.rerender({ jobId: 'a' });
			boundary.refetch = vi.fn().mockResolvedValueOnce({ data: fixture('a') });
			await state.retryLoad();
			await waitFor(() => expect(state.job?.id).toBe('a'));
		}
		const currentJobId = returnToSameJob ? 'a' : 'b';
		boundary.refetch = vi.fn().mockRejectedValueOnce(new Error('Current refresh exception'));
		await state.refreshAfterCollision(currentJobId);
		expect(state.refreshError).toBe('Current refresh exception');
		stale.reject(new Error('Obsolete route exception'));
		await staleRefresh;
		expect(state.job?.id).toBe(currentJobId);
		expect(state.refreshError).toBe('Current refresh exception');
		expect(state.creditWritesBlocked).toBe(true);
		boundary.refetch = vi.fn().mockResolvedValueOnce({ data: fixture(currentJobId, 'Recovered') });
		await state.retryLoad();
		expect(state.refreshError).toBeNull();
		expect(state.currentMovie?.title).toBe('Recovered');
		expect(state.creditWritesBlocked).toBe(false);
	},
);

const reviewedVideo: VideoCollision = {
	source: filePath,
	destination: '/synthetic/output/movie.mp4',
	kind: 'file',
	source_size: 5,
	destination_size: 7,
	review_token: 'reviewed-video',
};
const videoReport: VideoCollisionReport = {
	items: [reviewedVideo],
	new: 0,
	replaced: 0,
	skipped: 0,
	unresolved: 1,
	same_file: 0,
};

it('ignores stale destination review controls while organizing and preserves decisions for retry', async () => {
	const review = vi.spyOn(apiClient, 'reviewVideoCollisions').mockResolvedValue(videoReport);
	const { state } = await mount();
	await state.reviewVideoCollisions();
	await state.decideVideoCollision(reviewedVideo, 'skip');
	const decisions = JSON.parse(JSON.stringify(state.videoCollisionDecisions));
	const saved = sessionStorage.getItem('javinizer.review.videoCollisions.a');
	const writes = vi.spyOn(Storage.prototype, 'setItem');
	review.mockClear();
	boundary.organizeDeps!.setOrganizing(true);
	await state.reviewVideoCollisions();
	await state.decideVideoCollision(reviewedVideo, 'replace');
	await state.decideVideoCollision(reviewedVideo, 'fail');
	expect(review).not.toHaveBeenCalled();
	expect(writes).not.toHaveBeenCalled();
	expect(state.videoCollisionDecisions).toEqual(decisions);
	expect(sessionStorage.getItem('javinizer.review.videoCollisions.a')).toBe(saved);
	boundary.organizeDeps!.setOrganizing(false);
	await state.reviewVideoCollisions();
	expect(review).toHaveBeenCalledOnce();
	expect(state.videoCollisionDecisions).toEqual(decisions);
});

it('keeps previous destination review error visible while retrying until success', async () => {
	const review = vi
		.spyOn(apiClient, 'reviewVideoCollisions')
		.mockRejectedValueOnce(new Error('too many requests, please try again later'));
	const { state } = await mount();
	await state.reviewVideoCollisions();
	expect(state.videoCollisionError).toBe('too many requests, please try again later');
	const retry = deferred<VideoCollisionReport>();
	review.mockReturnValueOnce(retry.promise);
	const retrying = state.reviewVideoCollisions();
	expect(state.videoCollisionPending).toBe(true);
	expect(state.videoCollisionError).toBe('too many requests, please try again later');
	retry.resolve({ ...videoReport, unresolved: 0, new: 1 });
	await retrying;
	expect(state.videoCollisionError).toBeNull();
	expect(state.videoCollisionReport?.new).toBe(1);
});

it.each([
	{ outcome: 'resolve', newer: false, during: false },
	{ outcome: 'resolve', newer: false, during: true },
	{ outcome: 'reject', newer: false, during: false },
	{ outcome: 'reject', newer: false, during: true },
	{ outcome: 'resolve', newer: true, during: false },
	{ outcome: 'reject', newer: true, during: false },
])(
	'discards pre-Apply $outcome (still organizing: $during; newer review: $newer)',
	async ({ outcome, newer, during }) => {
		const review = vi.spyOn(apiClient, 'reviewVideoCollisions').mockResolvedValue(videoReport);
		const { state } = await mount();
		await state.reviewVideoCollisions();
		const old = deferred<VideoCollisionReport>();
		review.mockReturnValueOnce(old.promise);
		const pending = state.reviewVideoCollisions();
		expect(state.videoCollisionPending).toBe(true);
		boundary.organizeDeps!.setOrganizing(true);
		expect(state.videoCollisionPending).toBe(false);
		if (!during) boundary.organizeDeps!.setOrganizing(false);
		const fresh = deferred<VideoCollisionReport>();
		review.mockReturnValueOnce(fresh.promise);
		const refreshing = newer ? state.reviewVideoCollisions() : null;
		if (outcome === 'resolve') old.resolve({ ...videoReport, new: 99 });
		else old.reject(new Error('stale preflight failure'));
		await pending;
		expect(state.videoCollisionReport).toEqual(videoReport);
		expect(state.videoCollisionError).toBeNull();
		expect(state.videoCollisionPending).toBe(newer);
		if (during) boundary.organizeDeps!.setOrganizing(false);
		const current = refreshing ?? state.reviewVideoCollisions();
		fresh.resolve({ ...videoReport, new: 2 });
		await current;
		expect(state.videoCollisionReport?.new).toBe(2);
		expect(state.videoCollisionPending).toBe(false);
	},
);
