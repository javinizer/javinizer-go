import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createTestQueryClient } from '$lib/test-setup';
import { deferred } from '$lib/test-fixtures';
import { cleanup, fireEvent, render, waitFor, within } from '@testing-library/svelte';
import type { QueryClient } from '@tanstack/svelte-query';
import { get } from 'svelte/store';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import { apiClient } from '$lib/api/client';
import { toastStore } from '$lib/stores/toast';
import type {
	OperationItem,
	OperationListResponse,
	RevertFileError,
	RevertResultResponse,
} from '$lib/api/types';
import { mergeRevertFeedback, reconcileRevertFeedback } from './revert-feedback';
import JobPage from './+page.svelte';

vi.mock('svelte/transition', () => ({
	fade: () => ({ duration: 0 }),
	fly: () => ({ duration: 0 }),
	scale: () => ({ duration: 0 }),
}));
vi.mock('$app/stores', async () => {
	const { writable } = await import('svelte/store');
	return { page: writable({ params: { jobId: 'undo-job' }, url: { pathname: '/jobs/undo-job' } }) };
});
vi.mock('$lib/api/client', () => ({
	apiClient: {
		getJob: vi.fn(),
		getBatchJob: vi.fn(),
		getJobOperations: vi.fn(),
		getConfig: vi.fn(),
		revertBatchJob: vi.fn(),
		revertJobOperation: vi.fn(),
	},
}));

const operation: OperationItem = {
	id: 1,
	movie_id: 'TEST-001',
	original_path: '/incoming/TEST-001.mp4',
	new_path: '/library/TEST-001.mp4',
	operation_type: 'move',
	revert_status: 'applied',
	in_place_renamed: false,
	created_at: '2026-01-01T00:00:00Z',
};
const success: RevertResultResponse = {
	job_id: 'undo-job',
	status: 'reverted',
	total: 1,
	succeeded: 1,
	failed: 0,
	skipped: 0,
};
const failure: RevertResultResponse = {
	...success,
	status: 'organized',
	succeeded: 0,
	failed: 1,
	errors: [
		{
			operation_id: 1,
			movie_id: 'TEST-001',
			original_path: operation.original_path,
			new_path: operation.new_path,
			outcome: 'failed',
			reason: 'unexpected_path_state',
			error: 'failed to revert move: invalid cross-device link',
		},
	],
};

const pageStore = (await import('$app/stores')).page as unknown as {
	set: (value: { params: { jobId: string }; url: { pathname: string } }) => void;
};
let client: QueryClient;
let currentStatus: string;

beforeEach(() => {
	vi.resetAllMocks();
	toastStore.clear();
	pageStore.set({ params: { jobId: 'undo-job' }, url: { pathname: '/jobs/undo-job' } });
	currentStatus = 'applied';
	client = createTestQueryClient({
		defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
	});
	vi.mocked(apiClient.getJob).mockResolvedValue({
		id: 'undo-job',
		status: 'organized',
		started_at: '2026-01-01T00:00:00Z',
	} as never);
	vi.mocked(apiClient.getConfig).mockResolvedValue({ output: { allow_revert: true } } as never);
	vi.mocked(apiClient.getBatchJob).mockResolvedValue({ results: {} } as never);
	vi.mocked(apiClient.getJobOperations).mockImplementation(async () => ({
		job_id: 'undo-job',
		job_status: 'organized',
		total: 1,
		operations: [{ ...operation, revert_status: currentStatus }],
	}));
});
afterEach(() => {
	cleanup();
	client.clear();
});

const showPage = () =>
	render(JobPage, {}, { wrapper: QueryClientWrapper, wrapperProps: { client } });

async function confirmOperation(view: ReturnType<typeof showPage>) {
	await fireEvent.click(await view.findByRole('button', { name: 'Revert File' }));
	const modal = await view.findByRole('dialog');
	await fireEvent.click(within(modal).getByRole('button', { name: 'Revert file' }));
}

async function retryMovie(view: ReturnType<typeof showPage>, movieId: string) {
	const label = await view.findByText(movieId, { selector: 'span.font-semibold.text-sm' });
	await fireEvent.click(
		await within(label.parentElement!.parentElement!).findByRole('button', { name: 'Revert File' }),
	);
	await fireEvent.click(
		within(view.getByRole('dialog')).getByRole('button', { name: 'Revert file' }),
	);
	await waitFor(() => expect(view.queryByRole('dialog')).toBeNull());
}

async function undoBatch(view: ReturnType<typeof showPage>, count: number) {
	await fireEvent.click(await view.findByRole('button', { name: /Revert Batch/ }));
	await fireEvent.click(
		within(view.getByRole('dialog')).getByRole('button', {
			name: `Revert ${count} ${count === 1 ? 'file' : 'files'}`,
		}),
	);
	await waitFor(() => expect(view.queryByRole('dialog')).toBeNull());
}

describe('job history Undo outcomes and scoped feedback', () => {
	it('shows skipped Apply receipts without Undo controls and handles failure -> retry -> success', async () => {
		vi.mocked(apiClient.getJobOperations).mockResolvedValueOnce({
			job_id: 'undo-job',
			job_status: 'organized',
			total: 0,
			operations: [],
		});
		vi.mocked(apiClient.getBatchJob).mockResolvedValueOnce({
			results: {
				source: {
					file_path: '/incoming/skipped.mp4',
					video_outcome: 'skipped',
					status: 'completed',
				},
			},
		} as never);
		const v0 = showPage();
		await v0.findByText(/Entire Apply skipped; files unchanged/);
		expect(v0.queryByRole('button', { name: 'Revert File' })).toBeNull();
		v0.unmount();
		client.clear();
		toastStore.clear();

		vi.mocked(apiClient.revertJobOperation).mockImplementation(async () => {
			currentStatus = 'failed';
			return failure;
		});
		const invalidate = vi.spyOn(client, 'invalidateQueries');
		const view = showPage();
		await confirmOperation(view);
		await waitFor(() =>
			expect(get(toastStore)).toEqual([
				expect.objectContaining({
					type: 'warning',
					message: 'Reverted 0 of 1. 1 failed, 0 skipped.',
				}),
			]),
		);
		expect(view.getByRole('alert').textContent).toContain(failure.errors![0].error);
		expect(view.getByRole('alert').textContent).toContain(operation.original_path);
		expect(view.getByRole('alert').textContent).toContain(operation.new_path);
		await waitFor(() => expect(view.queryByRole('dialog')).toBeNull());
		expect(invalidate).toHaveBeenCalledWith({ queryKey: ['job', 'undo-job'] });
		expect(invalidate).toHaveBeenCalledWith({ queryKey: ['batch-jobs'] });

		vi.mocked(apiClient.revertJobOperation).mockImplementationOnce(async () => {
			currentStatus = 'reverted';
			return success;
		});
		await confirmOperation(view);
		await waitFor(() =>
			expect(get(toastStore).at(-1)).toMatchObject({
				type: 'success',
				message: 'Reverted TEST-001',
			}),
		);
		await waitFor(() => expect(view.queryByRole('alert')).toBeNull());
	});

	it.each([
		{
			name: 'skipped-only uses reason when error empty',
			reply: {
				...failure,
				failed: 0,
				skipped: 1,
				errors: [
					{ ...failure.errors![0], error: '', outcome: 'skipped', reason: 'anchor_missing' },
				],
			},
			toast: { type: 'warning', message: 'Reverted 0 of 1. 0 failed, 1 skipped.' },
			items: 1,
			contains: 'anchor_missing',
		},
		{
			name: 'mixed multipart retains all details',
			reply: {
				...failure,
				total: 3,
				succeeded: 1,
				skipped: 1,
				errors: [
					...failure.errors!,
					{
						...failure.errors![0],
						operation_id: 2,
						error: '',
						reason: 'anchor_missing',
						outcome: 'skipped',
					},
				],
			},
			toast: { type: 'warning', message: 'Reverted 1 of 3. 1 failed, 1 skipped.' },
			items: 2,
			contains: 'anchor_missing',
		},
		{
			name: 'clean success clears alert',
			reply: success,
			toast: { type: 'success', message: 'Reverted TEST-001' },
			items: 0,
		},
	])('operation revert: $name', async ({ reply, toast, items, contains }) => {
		vi.mocked(apiClient.revertJobOperation).mockResolvedValue(reply);
		const view = showPage();
		await confirmOperation(view);
		await waitFor(() => expect(get(toastStore)[0]).toMatchObject(toast));
		if (items === 0) expect(view.queryByRole('alert')).toBeNull();
		else {
			expect(within(view.getByRole('alert')).getAllByRole('listitem')).toHaveLength(items);
			if (contains) expect(view.getByRole('alert').textContent).toContain(contains);
		}
	});

	it('handles pending lock + transport failure, skipped batch toast, and unmount disposal', async () => {
		const req = deferred<RevertResultResponse>();
		vi.mocked(apiClient.revertJobOperation).mockReturnValueOnce(req.promise);
		const view = showPage();
		await confirmOperation(view);
		await waitFor(() => expect(apiClient.revertJobOperation).toHaveBeenCalledTimes(1));
		expect(
			(
				within(view.getByRole('dialog')).getByRole('button', {
					name: 'Revert file',
				}) as HTMLButtonElement
			).disabled,
		).toBe(true);
		req.reject(new Error('Connection interrupted'));
		await waitFor(() =>
			expect(get(toastStore)[0]).toMatchObject({
				type: 'error',
				message: 'Revert failed: Connection interrupted',
			}),
		);
		await waitFor(() => expect(view.queryByRole('dialog')).toBeNull());

		toastStore.clear();
		vi.mocked(apiClient.revertBatchJob).mockResolvedValue({ ...failure, failed: 0, skipped: 1 });
		await undoBatch(view, 1);
		await waitFor(() => expect(get(toastStore)[0]).toMatchObject({ type: 'warning' }));

		toastStore.clear();
		const late = deferred<RevertResultResponse>();
		vi.mocked(apiClient.revertJobOperation).mockReturnValueOnce(late.promise);
		await confirmOperation(view);
		view.unmount();
		client.clear();
		toastStore.clear();
		late.resolve(failure);
		await new Promise((r) => setTimeout(r, 0));
		expect(get(toastStore)).toEqual([]);
	});

	it('preserves other-movie errors across scoped retries and excluded batch rows', async () => {
		const other = {
			...operation,
			id: 2,
			movie_id: 'TEST-002',
			original_path: '/incoming/TEST-002.mp4',
			new_path: '/library/TEST-002.mp4',
		};
		let rows = [{ ...operation }, other];
		vi.mocked(apiClient.getJobOperations).mockImplementation(async () => ({
			job_id: 'undo-job',
			job_status: 'organized',
			total: rows.length,
			operations: rows,
		}));
		const skipped = {
			...failure.errors![0],
			operation_id: 2,
			movie_id: other.movie_id,
			original_path: other.original_path,
			new_path: other.new_path,
			error: '',
			reason: 'anchor_missing',
			outcome: 'skipped',
		};
		vi.mocked(apiClient.revertBatchJob).mockImplementation(async () => {
			rows = rows.map((r) => ({ ...r, revert_status: r.id === 1 ? 'failed' : 'applied' }));
			return { ...failure, total: 2, skipped: 1, errors: [...failure.errors!, skipped] };
		});
		const view = showPage();
		await undoBatch(view, 2);
		await waitFor(() =>
			expect(within(view.getByRole('alert')).getAllByRole('listitem')).toHaveLength(2),
		);

		vi.mocked(apiClient.revertJobOperation).mockResolvedValueOnce({
			...failure,
			errors: [{ ...failure.errors![0], error: 'destination conflict after retry' }],
		});
		await retryMovie(view, 'TEST-001');
		expect(view.getByRole('alert').textContent).toContain('destination conflict after retry');
		expect(view.getByRole('alert').textContent).toContain('anchor_missing');
		expect(view.getByRole('alert').textContent).not.toContain('invalid cross-device link');

		vi.mocked(apiClient.revertJobOperation).mockImplementationOnce(async () => {
			rows = rows.map((r) => (r.id === 1 ? { ...r, revert_status: 'reverted' } : r));
			return success;
		});
		await retryMovie(view, 'TEST-001');
		await waitFor(() =>
			expect(within(view.getByRole('alert')).getAllByRole('listitem')).toHaveLength(1),
		);
		expect(view.getByRole('alert').textContent).toContain('anchor_missing');

		vi.mocked(apiClient.revertJobOperation).mockImplementationOnce(async () => {
			rows = rows.map((r) => ({ ...r, revert_status: 'reverted' }));
			return success;
		});
		await retryMovie(view, 'TEST-002');
		await waitFor(() => expect(view.queryByRole('alert')).toBeNull());
		view.unmount();
		client.clear();
		toastStore.clear();

		rows = [{ ...operation }, other];
		vi.mocked(apiClient.revertBatchJob).mockResolvedValueOnce({
			...failure,
			total: 2,
			failed: 2,
			errors: [
				...failure.errors!,
				{
					...failure.errors![0],
					operation_id: 2,
					movie_id: 'TEST-002',
					error: 'excluded row still needs attention',
				},
			],
		});
		const v2 = showPage();
		await undoBatch(v2, 2);
		rows = [{ ...operation }, { ...other, revert_status: 'pending' }];
		await client.invalidateQueries({ queryKey: ['job', 'undo-job'] });
		vi.mocked(apiClient.revertBatchJob).mockImplementationOnce(async () => {
			rows = [
				{ ...operation, revert_status: 'reverted' },
				{ ...other, revert_status: 'pending' },
			];
			return success;
		});
		await undoBatch(v2, 1);
		await waitFor(() =>
			expect(within(v2.getByRole('alert')).getAllByRole('listitem')).toHaveLength(1),
		);
		expect(v2.getByRole('alert').textContent).toContain('excluded row still needs attention');
	});

	it('clears settled noop skips on fresh refresh, reconciles delayed refresh recovery, and keeps newer failures authoritative', async () => {
		const other = { ...operation, id: 2, movie_id: 'TEST-002' };
		const snapshot = (firstStatus: string) => ({
			job_id: 'undo-job',
			job_status: 'organized',
			total: 2,
			operations: [
				{ ...operation, revert_status: firstStatus },
				{ ...other, revert_status: 'failed' },
			],
		});
		vi.mocked(apiClient.getJobOperations).mockResolvedValue(snapshot('applied'));
		const refreshReq = deferred<ReturnType<typeof snapshot>>();
		vi.mocked(apiClient.revertBatchJob).mockImplementationOnce(async () => {
			vi.mocked(apiClient.getJobOperations).mockReturnValueOnce(refreshReq.promise);
			return {
				...failure,
				total: 2,
				skipped: 1,
				errors: [
					{ ...failure.errors![0], error: '', outcome: 'skipped', reason: 'anchor_missing' },
					{
						...failure.errors![0],
						operation_id: 2,
						movie_id: 'TEST-002',
						error: 'other row still blocked',
					},
				],
			};
		});
		const v1 = showPage();
		await undoBatch(v1, 2);
		await waitFor(() =>
			expect(within(v1.getByRole('alert')).getAllByRole('listitem')).toHaveLength(2),
		);
		refreshReq.resolve(snapshot('noop'));
		await waitFor(() =>
			expect(within(v1.getByRole('alert')).getAllByRole('listitem')).toHaveLength(1),
		);
		expect(v1.getByRole('alert').textContent).toContain('other row still blocked');
		expect(
			(v1.getByRole('button', { name: 'Nothing to revert' }) as HTMLButtonElement).disabled,
		).toBe(true);
		v1.unmount();
		client.clear();
		toastStore.clear();

		vi.mocked(apiClient.getJobOperations).mockImplementation(async () => ({
			job_id: 'undo-job',
			job_status: 'organized',
			total: 1,
			operations: [{ ...operation, revert_status: currentStatus }],
		}));
		vi.mocked(apiClient.revertJobOperation).mockResolvedValueOnce(failure);
		const v2 = showPage();
		await retryMovie(v2, 'TEST-001');
		vi.mocked(apiClient.revertJobOperation).mockImplementationOnce(async () => {
			currentStatus = 'reverted';
			vi.mocked(apiClient.getJobOperations).mockRejectedValueOnce(new Error('refresh interrupted'));
			return success;
		});
		await retryMovie(v2, 'TEST-001');
		await v2.findByText('refresh interrupted');
		await client.invalidateQueries({ queryKey: ['job', 'undo-job'] });
		await waitFor(() => expect(v2.queryByRole('alert')).toBeNull());
		expect(v2.getByRole('button', { name: 'Reverted ✓' })).toBeTruthy();
		v2.unmount();
		client.clear();
		toastStore.clear();

		currentStatus = 'applied';
		vi.mocked(apiClient.revertJobOperation).mockResolvedValueOnce(failure);
		const v3 = showPage();
		await retryMovie(v3, 'TEST-001');
		vi.mocked(apiClient.revertJobOperation).mockImplementationOnce(async () => {
			vi.mocked(apiClient.getJobOperations).mockRejectedValueOnce(new Error('refresh interrupted'));
			return success;
		});
		await retryMovie(v3, 'TEST-001');
		await v3.findByText('refresh interrupted');
		await client.invalidateQueries({ queryKey: ['job', 'undo-job'] });
		await waitFor(() => expect(v3.getByRole('button', { name: 'Revert File' })).toBeTruthy());
		vi.mocked(apiClient.revertJobOperation).mockResolvedValueOnce({
			...failure,
			errors: [{ ...failure.errors![0], error: 'newer retry failed' }],
		});
		await retryMovie(v3, 'TEST-001');
		currentStatus = 'reverted';
		await client.invalidateQueries({ queryKey: ['job', 'undo-job'] });
		expect(v3.getByRole('alert').textContent).toContain('newer retry failed');
	});

	it.each(['response', 'error'])(
		'clears on job switch and ignores late old-job %s',
		async (kind) => {
			vi.mocked(apiClient.getJob).mockImplementation(
				async (id) => ({ id, status: 'organized', started_at: '2026-01-01T00:00:00Z' }) as never,
			);
			vi.mocked(apiClient.getJobOperations).mockImplementation(async (id) => ({
				job_id: id,
				job_status: 'organized',
				total: 1,
				operations: [{ ...operation }],
			}));
			vi.mocked(apiClient.revertJobOperation).mockResolvedValueOnce(failure);
			const view = showPage();
			await confirmOperation(view);
			await waitFor(() => expect(view.getByRole('alert')).toBeTruthy());
			const req = deferred<RevertResultResponse>();
			vi.mocked(apiClient.revertJobOperation).mockReturnValueOnce(req.promise);
			await confirmOperation(view);
			await waitFor(() => expect(apiClient.revertJobOperation).toHaveBeenCalledTimes(2));
			pageStore.set({ params: { jobId: 'another-job' }, url: { pathname: '/jobs/another-job' } });
			await waitFor(() => expect(apiClient.getJobOperations).toHaveBeenCalledWith('another-job'));
			await waitFor(() => expect(view.queryByRole('alert')).toBeNull());
			await waitFor(() => expect(view.queryByRole('dialog')).toBeNull());
			await fireEvent.click(view.getByRole('button', { name: 'Revert File' }));
			const newConfirm = within(view.getByRole('dialog')).getByRole('button', {
				name: 'Revert file',
			}) as HTMLButtonElement;
			expect(newConfirm.disabled).toBe(false);
			toastStore.clear();
			if (kind === 'response') req.resolve(failure);
			else req.reject(new Error('old request failed'));
			await new Promise((r) => setTimeout(r, 0));
			expect(get(toastStore)).toEqual([]);
			expect(view.queryByRole('alert')).toBeNull();
			expect(newConfirm.disabled).toBe(false);
		},
	);
});

describe('revert-feedback pure helpers', () => {
	const err = (id: number, movie = 'A', message = `problem-${id}`): RevertFileError => ({
		operation_id: id,
		movie_id: movie,
		original_path: `/in/${id}`,
		new_path: `/out/${id}`,
		error: message,
		outcome: 'failed',
		reason: 'unexpected_path_state',
	});
	const res = (
		errors: RevertFileError[] = [],
		overrides: Partial<RevertResultResponse> = {},
	): RevertResultResponse => ({
		job_id: 'job',
		status: 'organized',
		total: 1,
		succeeded: errors.length ? 0 : 1,
		failed: errors.length,
		skipped: 0,
		errors,
		...overrides,
	});
	const rows = (states: Record<number, string>): OperationListResponse => ({
		job_id: 'job',
		job_status: 'organized',
		total: Object.keys(states).length,
		operations: Object.entries(states).map(
			([id, revert_status]) => ({ id: Number(id), revert_status }) as OperationItem,
		),
	});

	it('merges, reconciles terminal/noop/multipart/stale snapshots, and isolates job namespaces', () => {
		const old = mergeRevertFeedback(null, res([err(1), err(2, 'B')]), [1, 2]);
		expect(mergeRevertFeedback(old, res([err(1, 'A', 'new reason')]), [1]).errors).toEqual([
			err(1, 'A', 'new reason'),
			err(2, 'B'),
		]);
		expect(
			reconcileRevertFeedback(old, res(), [1], rows({ 1: 'reverted', 2: 'reverted' })).errors,
		).toEqual([err(2, 'B')]);

		const mpOld = mergeRevertFeedback(null, res([err(1), err(2), err(3, 'B')]), [1, 2, 3]);
		const mpResp = res([err(2, 'A', 'still blocked')], { total: 2, succeeded: 1 });
		expect(
			reconcileRevertFeedback(
				mergeRevertFeedback(mpOld, mpResp, [1, 2]),
				mpResp,
				[1, 2],
				rows({ 1: 'reverted', 2: 'failed', 3: 'failed' }),
			).errors,
		).toEqual([err(2, 'A', 'still blocked'), err(3, 'B')]);

		const single = mergeRevertFeedback(null, res([err(1)]), [1]);
		for (const snap of [
			undefined,
			rows({ 1: 'failed' }),
			rows({}),
			{ ...rows({ 1: 'reverted' }), job_id: 'another' },
		]) {
			expect(reconcileRevertFeedback(single, res(), [1], snap).errors).toEqual([err(1)]);
		}
		expect(reconcileRevertFeedback(single, res(), [1], rows({ 1: 'noop' })).errors).toEqual([]);
		for (const status of ['reverted', 'noop']) {
			expect(
				reconcileRevertFeedback(single, res([err(1)]), [1], rows({ 1: status })).errors,
			).toEqual([err(1)]);
		}

		const skipped = { ...err(1), error: '', outcome: 'skipped', reason: 'anchor_missing' };
		const skipResp = res([skipped, err(2, 'B')], { total: 2, failed: 1, skipped: 1 });
		expect(
			reconcileRevertFeedback(
				mergeRevertFeedback(null, skipResp, [1, 2]),
				skipResp,
				[1, 2],
				rows({ 1: 'noop', 2: 'failed' }),
			).errors,
		).toEqual([err(2, 'B')]);
		for (const status of ['applied', 'failed', 'pending', 'unknown', 'reverted']) {
			const r = res([{ ...err(1), outcome: 'skipped' }], { failed: 0, skipped: 1 });
			expect(
				reconcileRevertFeedback(mergeRevertFeedback(null, r, [1]), r, [1], rows({ 1: status }))
					.errors,
			).toEqual([{ ...err(1), outcome: 'skipped' }]);
		}

		const oldResp = res([{ ...err(1), outcome: 'skipped' }, err(2, 'B')]);
		const newer = mergeRevertFeedback(
			null,
			res([err(1, 'A', 'newer failure'), err(2, 'B')]),
			[1, 2],
		);
		expect(
			reconcileRevertFeedback(newer, oldResp, [2], rows({ 1: 'noop', 2: 'failed' })).errors,
		).toEqual(newer.errors);

		const dless = res([], { total: 2, succeeded: 0, failed: 2 });
		let state = mergeRevertFeedback(mergeRevertFeedback(null, dless, [1, 2]), dless, [2, 1]);
		expect(state.unconfirmedScopes).toEqual([[1, 2]]);
		state = reconcileRevertFeedback(state, res(), [1], rows({ 1: 'reverted', 2: 'failed' }));
		expect(state.unconfirmedScopes).toEqual([[2]]);
		state = reconcileRevertFeedback(state, res(), [2], rows({ 1: 'reverted', 2: 'reverted' }));
		expect(state.unconfirmedScopes).toEqual([]);
		expect(mergeRevertFeedback(single, { ...res(), job_id: 'new-job' }, [1]).errors).toEqual([]);
	});
});
