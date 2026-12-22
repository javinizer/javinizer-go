import { render, waitFor, cleanup } from '@testing-library/svelte';
import { onlineManager } from '@tanstack/svelte-query';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import { apiClient } from '$lib/api/client';
import { toastStore } from '$lib/stores/toast';
import { createTestQueryClient } from '$lib/test-setup';
import { deferred, makeBatchJob, makeFileResult, makeMovie } from '$lib/test-fixtures';
import type { BatchJobResponse } from '$lib/api/types';
import type { createReviewState } from './review-state.svelte';
import Harness from '../../../../../test/harness/ReviewStateHarness.svelte';

vi.mock('$lib/query/queries', () => ({ createConfigQuery: () => ({ data: null }) }));
vi.mock('$lib/stores/websocket', () => ({
	websocketStore: { subscribe: () => () => {}, clearMessages: vi.fn() },
}));

async function mount(jobId = 'job-a', setDestination = false) {
	const client = createTestQueryClient({
		defaultOptions: {
			queries: { retry: false, gcTime: 0 },
			mutations: { retry: false, gcTime: 0 },
		},
	});
	let state!: ReturnType<typeof createReviewState>;
	const view = render(
		Harness,
		{
			jobId,
			capture: (s: ReturnType<typeof createReviewState>) => {
				state = s;
			},
		},
		{ wrapper: QueryClientWrapper, wrapperProps: { client } },
	);
	await waitFor(() => expect(state.job?.id).toBe(jobId));
	if (setDestination) state.destinationPath = '/synthetic/destination';
	return { client, state, view };
}

const job = (id: string): BatchJobResponse =>
	makeBatchJob({
		id,
		results: {
			[`/${id}.mp4`]: makeFileResult({
				file_path: `/${id}.mp4`,
				result_id: id,
				movie_id: id,
				revision: 1,
				movie: makeMovie({ id, title: `Title ${id}`, actresses: [], credits: [] }),
			}),
		},
	});

const applyFor = (op: 'organize' | 'update', state: ReturnType<typeof createReviewState>) =>
	op === 'organize' ? state.organizeAll() : state.updateAll();

afterEach(() => {
	cleanup();
	onlineManager.setOnline(true);
	toastStore.clear();
	vi.restoreAllMocks();
});
beforeEach(() => {
	vi.spyOn(toastStore, 'success');
	vi.spyOn(apiClient, 'previewOrganize').mockResolvedValue({} as never);
	vi.spyOn(apiClient, 'getExistingNFO').mockResolvedValue({} as never);
});

it('isolates job A refresh errors from job B, rebases credits during live typing, and blocks saves until retry recovers', async () => {
	const baseline = job('job-a');
	baseline.results['/job-a.mp4'].movie!.credits = [
		{ id: 41, actress_id: 7, override_name: '', user_override: false },
	];
	baseline.results['/job-a.mp4'].movie!.actresses = [{ id: 7, first_name: 'Canonical' }];
	const read = vi
		.spyOn(apiClient, 'getBatchJob')
		.mockImplementation(async (id) => (id === 'job-a' ? structuredClone(baseline) : job(id)));
	const save = vi.spyOn(apiClient, 'updateBatchMovie').mockResolvedValue({} as never);
	const { state, view } = await mount('job-a');

	state.updateCurrentMovie({ ...state.currentMovie!, title: 'First unsaved title' });
	const refreshReq = deferred<BatchJobResponse>();
	read.mockReturnValueOnce(refreshReq.promise);
	const refreshing = state.refreshAfterCollision('job-a');
	state.updateCurrentMovie({ ...state.currentMovie!, title: 'Latest unsaved title' });
	const fresh = structuredClone(baseline);
	fresh.results['/job-a.mp4'].movie!.credits![0].override_name = 'Saved movie-only name';
	fresh.results['/job-a.mp4'].movie!.credits![0].user_override = true;
	refreshReq.resolve(fresh);
	await refreshing;
	expect(state.currentMovie?.title).toBe('Latest unsaved title');
	expect(state.currentMovie?.credits?.[0].override_name).toBe('Saved movie-only name');

	read.mockRejectedValueOnce(new Error('refresh failed'));
	await state.refreshAfterCollision('job-a');
	await state.saveAllEdits();
	expect(save).not.toHaveBeenCalled();

	const retryReq = deferred<BatchJobResponse>();
	read.mockReturnValueOnce(retryReq.promise);
	const retrying = state.retryLoad();
	await state.saveAllEdits();
	expect(save).not.toHaveBeenCalled();
	retryReq.reject(new Error('retry failed'));
	await retrying;
	expect(state.refreshError).toBe('retry failed');
	await state.saveAllEdits();
	expect(save).not.toHaveBeenCalled();
	await state.retryLoad();
	expect(state.refreshError).toBeNull();
	expect(state.currentMovie?.title).toBe('Latest unsaved title');
	await state.saveAllEdits();
	expect(save).toHaveBeenCalledOnce();

	read.mockRejectedValueOnce(new Error('old job refresh failed'));
	await state.refreshAfterCollision('job-a');
	expect(state.refreshError).toBe('old job refresh failed');
	await view.rerender({ jobId: 'job-b' });
	await waitFor(() => expect(state.job?.id).toBe('job-b'));
	state.updateCurrentMovie({ ...state.currentMovie!, title: 'User job B title' });
	await state.saveAllEdits();
	expect({ error: state.refreshError, saves: save.mock.calls.length }).toEqual({
		error: null,
		saves: 2,
	});
});

it.each(['success', 'failure'] as const)(
	'ignores late job A refresh and save-refresh %s without disturbing job B',
	async (outcome) => {
		const read = vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async (id) => job(id));
		const save = vi.spyOn(apiClient, 'updateBatchMovie').mockResolvedValue({} as never);
		const { client, state, view } = await mount('job-a');

		const oldReq = deferred<BatchJobResponse>();
		read.mockReturnValueOnce(oldReq.promise);
		const refreshA = state.refreshAfterCollision('job-a');
		await view.rerender({ jobId: 'job-b' });
		await waitFor(() => expect(state.job?.id).toBe('job-b'));
		state.updateCurrentMovie({ ...state.currentMovie!, title: 'User B title' });
		await state.saveAllEdits();
		expect(save).toHaveBeenCalledOnce();
		save.mockClear();

		state.updateCurrentMovie({ ...state.currentMovie!, title: 'Next B title' });
		const newReq = deferred<BatchJobResponse>();
		read.mockReturnValueOnce(newReq.promise);
		const refreshB = state.refreshAfterCollision('job-b');
		if (outcome === 'success') oldReq.resolve(job('job-a'));
		else oldReq.reject(new Error('late A refresh failed'));
		await refreshA;
		await state.saveAllEdits();
		expect(save).not.toHaveBeenCalled();
		expect(state.refreshError).toBeNull();
		newReq.resolve(job('job-b'));
		await refreshB;
		await state.saveAllEdits();
		expect(save).toHaveBeenCalledOnce();

		await view.rerender({ jobId: 'job-a' });
		await waitFor(() => expect(state.job?.id).toBe('job-a'));
		const saveReq = deferred<void>();
		save.mockReturnValueOnce(saveReq.promise as never);
		state.updateCurrentMovie({ ...state.currentMovie!, title: 'A saved title' });
		const saving = state.saveAllEdits();
		await view.rerender({ jobId: 'job-b' });
		await waitFor(() => expect(state.job?.id).toBe('job-b'));
		if (outcome === 'success') {
			read.mockRejectedValueOnce(new Error('B refresh failed'));
			await state.refreshAfterCollision('job-b');
		} else {
			const invalidate = client.invalidateQueries.bind(client);
			vi.spyOn(client, 'invalidateQueries').mockImplementation((filters, ...args) =>
				filters?.queryKey?.[1] === 'job-a'
					? Promise.reject(new Error('late A refresh failed'))
					: invalidate(filters, ...args),
			);
		}
		saveReq.resolve();
		await saving;
		expect(state.refreshError).toBe(outcome === 'success' ? 'B refresh failed' : null);
		expect(state.job?.id).toBe('job-b');
	},
);

it('rejects Save All on conflict and does not treat fulfilled invalidation as refetch recovery', async () => {
	const read = vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async (id) => job(id));
	const saveReq = deferred<void>();
	const save = vi
		.spyOn(apiClient, 'updateBatchMovie')
		.mockReturnValueOnce(saveReq.promise as never);
	const { state } = await mount('job-a');
	state.updateCurrentMovie({ ...state.currentMovie!, title: 'First title' });
	const saving = state.saveAllEdits();
	read.mockRejectedValue(new Error('authoritative refetch failed'));
	await state.refreshAfterCollision('job-a');
	saveReq.resolve();
	await saving;
	expect(state.refreshError).toBe('authoritative refetch failed');
	state.updateCurrentMovie({ ...state.currentMovie!, title: 'Next title' });
	await state.saveAllEdits();
	expect(save).toHaveBeenCalledOnce();

	read.mockImplementation(async (id) => job(id));
	await state.retryLoad();
	save.mockRejectedValueOnce(new Error('CAS conflict'));
	state.updateCurrentMovie({ ...state.currentMovie!, title: 'Unsaved title' });
	await expect(state.saveAllEdits()).rejects.toMatchObject({ code: 'APPLY_NOT_STARTED' });
	expect(state.refreshError).toBeNull();
	expect(state.editedMovies.get('/job-a.mp4')?.title).toBe('Unsaved title');
});

it.each(['organize', 'update'] as const)(
	'blocks %s on failed refresh, post-save refresh failure, CAS conflict, partial batch rejection, and offline pause',
	async (operation) => {
		const applyName = operation === 'organize' ? 'organizeBatchJob' : 'updateBatchJob';
		const read = vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async (id) => job(id));
		const apply = vi.spyOn(apiClient, applyName).mockResolvedValue({} as never);
		const { state: s1, view: v1 } = await mount('job-a', true);
		s1.updateCurrentMovie({ ...s1.currentMovie!, title: 'Unsaved title' });
		read.mockRejectedValueOnce(new Error('refresh failed'));
		await s1.refreshAfterCollision('job-a');
		await applyFor(operation, s1);
		expect(apply).not.toHaveBeenCalled();

		read.mockImplementation(async (id) => job(id));
		await s1.retryLoad();
		const saveReq = deferred<void>();
		const save = vi
			.spyOn(apiClient, 'updateBatchMovie')
			.mockReturnValueOnce(saveReq.promise as never);
		const applying = applyFor(operation, s1);
		read.mockRejectedValue(new Error('authoritative refetch failed'));
		await s1.refreshAfterCollision('job-a');
		saveReq.resolve();
		await applying;
		expect(s1.refreshError).toBe('authoritative refetch failed');
		expect(apply).not.toHaveBeenCalled();
		expect(s1.organizing).toBe(false);
		v1.unmount();

		const baseline = job('job-a');
		const fresh = structuredClone(baseline);
		fresh.results['/job-a.mp4'].revision = 2;
		fresh.results['/job-a.mp4'].movie!.director = 'Concurrent director';
		read.mockReset().mockResolvedValue(baseline);
		save
			.mockReset()
			.mockRejectedValueOnce(new Error('CAS conflict'))
			.mockResolvedValue({} as never);
		const { state: s2, view: v2 } = await mount('job-a', true);
		s2.updateCurrentMovie({ ...s2.currentMovie!, title: 'Unsaved title' });
		read.mockResolvedValue(fresh);
		await applyFor(operation, s2);
		expect(read).toHaveBeenCalledTimes(2);
		expect(s2.refreshError).toBeNull();
		expect(apply).not.toHaveBeenCalled();
		expect(s2.editedMovies.get('/job-a.mp4')).toMatchObject({
			title: 'Unsaved title',
			director: 'Concurrent director',
		});
		expect(toastStore.success).not.toHaveBeenCalled();
		await applyFor(operation, s2);
		expect(save).toHaveBeenCalledTimes(2);
		expect(save.mock.calls[1][3]).toBe(2);
		expect(toastStore.success).toHaveBeenCalledOnce();
		expect(apply).toHaveBeenCalledOnce();
		expect(s2.editedMovies.size).toBe(0);
		v2.unmount();

		apply.mockClear();
		vi.mocked(toastStore.success).mockClear();
		const multi = job('job-a');
		Object.assign(multi.results, job('job-b').results);
		Object.assign(multi, { total_files: 2, completed: 2 });
		read.mockResolvedValue(multi);
		save.mockImplementation(async (_id, resultId) => {
			if (resultId === 'job-b') throw new Error('CAS conflict');
			return {} as never;
		});
		const { state: s3, view: v3 } = await mount('job-a', true);
		s3.editedMovies.set('/job-a.mp4', { ...multi.results['/job-a.mp4'].movie!, title: 'Saved A' });
		s3.editedMovies.set('/job-b.mp4', {
			...multi.results['/job-b.mp4'].movie!,
			title: 'Rejected B',
		});
		await applyFor(operation, s3);
		expect(apply).not.toHaveBeenCalled();
		expect(s3.editedMovies.has('/job-a.mp4')).toBe(false);
		expect(s3.editedMovies.get('/job-b.mp4')?.title).toBe('Rejected B');
		v3.unmount();

		read.mockReset().mockImplementation(async (id) => job(id));
		const pauseSave = deferred<void>();
		save.mockReset().mockReturnValueOnce(pauseSave.promise as never);
		const { client: c4, state: s4 } = await mount('job-a', true);
		s4.updateCurrentMovie({ ...s4.currentMovie!, title: 'Saved title' });
		const offApply = applyFor(operation, s4);
		await waitFor(() => expect(save).toHaveBeenCalledOnce());
		const before = c4.getQueryState(['batch-job', 'job-a'])!.dataUpdateCount;
		onlineManager.setOnline(false);
		pauseSave.resolve();
		await offApply;
		expect(c4.getQueryState(['batch-job', 'job-a'])).toMatchObject({
			status: 'success',
			fetchStatus: 'paused',
			dataUpdateCount: before,
			error: null,
		});
		expect(read).toHaveBeenCalledOnce();
		expect(s4.refreshError).toBeTruthy();
		expect(apply).not.toHaveBeenCalled();
		onlineManager.setOnline(true);
		await s4.retryLoad();
		expect(s4.refreshError).toBeNull();
		await applyFor(operation, s4);
		expect(apply).toHaveBeenCalledOnce();
	},
);

it.each([false, true])(
	'same-route query ingress cannot downgrade newer evidence presence=%s',
	async (present) => {
		const initial = job('job-a');
		const path = '/job-a.mp4';
		vi.spyOn(apiClient, 'getBatchJob').mockResolvedValue(initial);
		const { client, state } = await mount('job-a');
		const report = { outcome: 'evidence_available', admitted_at: 'stored', snapshot_digest: 'A' };
		const latest = structuredClone(initial);
		latest.results[path].revision = 3;
		latest.results[path].offline_evidence = present ? report : undefined;
		client.setQueryData(['batch-job', 'job-a'], latest);
		await waitFor(() => expect(state.job?.results[path].revision).toBe(3));
		const stale = structuredClone(initial);
		stale.results[path].revision = 2;
		stale.results[path].offline_evidence = present ? undefined : report;
		client.setQueryData(['batch-job', 'job-a'], stale);
		await waitFor(() =>
			expect(
				client.getQueryData<BatchJobResponse>(['batch-job', 'job-a'])?.results[path].revision,
			).toBe(2),
		);
		await new Promise((r) => setTimeout(r, 0));
		expect(state.job?.results[path]).toEqual(latest.results[path]);
		client.clear();
	},
);
