import { cleanup, configure, fireEvent, render, waitFor } from '@testing-library/svelte';
import { createTestQueryClient } from '$lib/test-setup';
import { deferred, makeBatchJob, makeFileResult, makeMovie } from '$lib/test-fixtures';
import type { QueryClient } from '@tanstack/svelte-query';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import { apiClient } from '$lib/api/client';
import type { BatchJobResponse } from '$lib/api/types';
import Page from './+page.svelte';
import type { createReviewState } from './stores/review-state.svelte';

const observedReview = vi.hoisted(() => ({
	state: null as ReturnType<typeof createReviewState> | null,
}));
vi.mock('./stores/review-state.svelte', async (importOriginal) => {
	const actual = await importOriginal<typeof import('./stores/review-state.svelte')>();
	return {
		...actual,
		createReviewState: (...args: Parameters<typeof createReviewState>) => {
			const state = actual.createReviewState(...args);
			observedReview.state = state;
			return state;
		},
	};
});
vi.mock('$app/stores', async () => {
	const { writable } = await import('svelte/store');
	return {
		page: writable({
			params: { jobId: 'credit-job' },
			url: new URL('http://localhost/review/credit-job?view=detail'),
		}),
	};
});
vi.mock('$lib/query/queries', () => ({
	createFavoriteGenresQuery: () => ({ data: { favorites: [] }, isError: false }),
	createConfigQuery: () => ({
		data: {
			output: { operation_mode: 'organize' },
			metadata: {},
			webui: { default_review_view: 'detail' },
		},
	}),
}));
vi.mock('$lib/stores/websocket', () => ({
	websocketStore: { subscribe: () => () => {}, clearMessages: vi.fn() },
}));

const filePath = '/synthetic/MOV-001.mp4';
const original = (): BatchJobResponse =>
	makeBatchJob({
		id: 'credit-job',
		destination: '/synthetic/output',
		results: {
			[filePath]: makeFileResult({
				file_path: filePath,
				result_id: 'result-1',
				movie_id: 'MOV-001',
				revision: 1,
				movie: makeMovie({
					id: 'MOV-001',
					code: 'mov001',
					title: 'Synthetic movie',
					actresses: [{ id: 7, first_name: 'Catalog', last_name: 'Name' }],
					credits: [{ id: 41, actress_id: 7 }],
					genres: [],
				}),
			}),
		},
	});

const pageStore = (await import('$app/stores')).page as unknown as {
	set: (value: { params: { jobId: string }; url: URL }) => void;
};
const setRoute = (jobId = 'credit-job', view = 'detail') =>
	pageStore.set({
		params: { jobId },
		url: new URL(`http://localhost/review/${jobId}?view=${view}`),
	});

const clients: QueryClient[] = [];
function mount() {
	const client = createTestQueryClient({
		defaultOptions: {
			queries: { retry: false, gcTime: 0 },
			mutations: { retry: false, gcTime: 0 },
		},
	});
	clients.push(client);
	return render(Page, {}, { wrapper: QueryClientWrapper, wrapperProps: { client } });
}

vi.setConfig({ testTimeout: 30000 });
configure({ asyncUtilTimeout: 5000 });

beforeEach(() => {
	setRoute();
	localStorage.clear();
	sessionStorage.clear();
	Object.defineProperty(Element.prototype, 'animate', {
		configurable: true,
		value: () => ({ cancel: vi.fn(), finished: Promise.resolve(), onfinish: null }),
	});
	Object.defineProperty(Element.prototype, 'getAnimations', {
		configurable: true,
		value: () => [],
	});
	vi.spyOn(apiClient, 'reviewVideoCollisions').mockResolvedValue({
		items: [],
		new: 1,
		replaced: 0,
		skipped: 0,
		unresolved: 0,
		same_file: 0,
	});
	vi.spyOn(apiClient, 'previewOrganize').mockResolvedValue({} as never);
	vi.spyOn(apiClient, 'getExistingNFO').mockResolvedValue({} as never);
	vi.spyOn(apiClient, 'previewDisplayTitle').mockResolvedValue({
		display_title: 'Synthetic display title',
	});
	vi.spyOn(apiClient, 'getScrapers').mockResolvedValue([
		{ name: 'synthetic', enabled: true },
	] as never);
	vi.spyOn(apiClient, 'listCollisions').mockResolvedValue({
		collisions: [
			{
				id: 1,
				credit_id: 41,
				movie_content_id: 'mov001',
				field: 'credited_name',
				reported_value: 'Scraped Name',
				canonical_value: 'Catalog Name',
				status: 'open',
				occurrences: 1,
				current_actress_id: 7,
				allowed_resolutions: ['keep_identity', 'adopt_canonical'],
			},
		],
	});
});
afterEach(() => {
	cleanup();
	clients.splice(0).forEach((c) => c.clear());
	vi.restoreAllMocks();
});

it('keeps unsaved drafts out of destination review and clears collisions when removing actor', async () => {
	let current = original();
	const read = vi
		.spyOn(apiClient, 'getBatchJob')
		.mockImplementation(async () => structuredClone(current));
	const writes = vi.spyOn(apiClient, 'updateBatchMovie');
	const view = mount();
	await waitFor(() => expect(observedReview.state?.job).toBeTruthy());
	const state = observedReview.state!;
	state.editedMovies.set(filePath, {
		...original().results[filePath].movie!,
		title: 'Unsaved title',
	});
	vi.mocked(apiClient.reviewVideoCollisions).mockClear();
	await state.reviewVideoCollisions();
	expect(writes).not.toHaveBeenCalled();
	expect(apiClient.reviewVideoCollisions).not.toHaveBeenCalled();
	expect(state.editedMovies.get(filePath)?.title).toBe('Unsaved title');
	expect(state.videoCollisionError).toMatch(/Save metadata changes/);
	expect(state.videoCollisionBlocked).toBe(true);
	view.unmount();

	const dialog = await import('$lib/stores/dialog.svelte');
	vi.spyOn(dialog, 'confirmDialog').mockResolvedValue(true);
	read.mockClear();
	vi.mocked(apiClient.listCollisions).mockClear();
	writes.mockImplementation(async () => {
		current = structuredClone(current);
		current.results[filePath].revision = 2;
		current.results[filePath].movie!.actresses = [];
		current.results[filePath].movie!.credits![0].suppressed = true;
		vi.mocked(apiClient.listCollisions).mockResolvedValue({ collisions: [] });
		return {} as never;
	});
	const v2 = mount();
	await waitFor(() => expect(v2.getByRole('button', { name: /Keep catalog/ })).toBeTruthy());
	await fireEvent.click(v2.getAllByRole('button', { name: 'Remove' }).at(-1)!);
	await waitFor(() => expect(writes).toHaveBeenCalledOnce());
	await waitFor(() => expect(read).toHaveBeenCalledTimes(2));
	await waitFor(() => expect(v2.queryByRole('button', { name: 'This movie only' })).toBeNull());
	expect(vi.mocked(apiClient.listCollisions).mock.calls.length).toBeGreaterThanOrEqual(2);
	await waitFor(() => expect(v2.queryByRole('button', { name: /Keep catalog/ })).toBeNull());
	expect(v2.queryByText('Actress-credit conflicts', { exact: true })).toBeNull();
});

it.each(['credit_conflict', 'credit_status_unavailable'] as const)(
	'shows live Apply guidance and respects job retry eligibility for %s',
	async (errorCode) => {
		let current = original();
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
		const apply = vi.spyOn(apiClient, 'organizeBatchJob').mockImplementation(async () => {
			current = structuredClone(current);
			current.status = errorCode === 'credit_conflict' ? 'completed' : 'failed';
			current.apply_generation = 1;
			current.completed = 0;
			current.failed = 1;
			current.results[filePath].status = 'failed';
			current.results[filePath].error_code = errorCode;
			current.results[filePath].error =
				errorCode === 'credit_conflict'
					? 'apply blocked by an open credit collision'
					: 'apply blocked because credit collision status is unavailable';
			return { apply_generation: 1 } as never;
		});
		const view = mount();
		await view.findByRole('button', { name: /Keep catalog/ });
		const organize = view.getAllByRole('button', {
			name: /Organize.*1.*file/i,
		})[0] as HTMLButtonElement;
		await waitFor(() => expect(organize.disabled).toBe(false));
		await fireEvent.click(organize);
		await waitFor(() => expect(apply).toHaveBeenCalledOnce());
		const retry = (await view.findByRole('button', { name: /Retry Failed/i })) as HTMLButtonElement;
		expect((view.getByRole('tab', { name: /Movies/ }) as HTMLButtonElement).disabled).toBe(false);
		for (const name of [/Keep catalog/, /Adopt as truth/, /This movie only/i]) {
			expect(view.getByRole('button', { name })).toBeTruthy();
		}
		expect(view.queryByRole('button', { name: /Search Manually/i })).toBeNull();
		expect(
			view.getByRole('button', {
				name:
					errorCode === 'credit_conflict'
						? 'Review actress-credit conflicts'
						: 'Check actress-credit status',
			}),
		).toBeTruthy();
		if (errorCode === 'credit_conflict') {
			expect(retry.disabled).toBe(false);
			await fireEvent.click(retry);
			await waitFor(() => expect(apply).toHaveBeenCalledTimes(2));
			expect(apply.mock.calls[1][1].retry_file_paths).toEqual([filePath]);
		} else {
			expect(retry.disabled).toBe(true);
			expect(apply).toHaveBeenCalledOnce();
		}
		expect(apiClient.listCollisions).toHaveBeenCalledWith('mov001');
	},
);

it('blocks Organize during movie-specific write and blocks expanded editor during Organize', async () => {
	vi.spyOn(apiClient, 'getBatchJob').mockResolvedValue(original());
	vi.mocked(apiClient.listCollisions).mockResolvedValue({ collisions: [] });
	const writeReq = deferred<void>();
	const override = vi
		.spyOn(apiClient, 'updateCreditOverride')
		.mockReturnValueOnce(writeReq.promise);
	const apply = vi
		.spyOn(apiClient, 'organizeBatchJob')
		.mockResolvedValue({ apply_generation: 1 } as never);
	const view = mount();
	await fireEvent.click(await view.findByRole('button', { name: 'This movie only' }));
	await fireEvent.input(view.getByLabelText('Name for this movie'), {
		target: { value: 'Movie-specific saved name' },
	});
	await fireEvent.click(view.getByRole('button', { name: 'Set name' }));
	await waitFor(() => expect(override).toHaveBeenCalledWith(41, 'Movie-specific saved name', true));
	expect((view.getByRole('button', { name: 'Set name' }) as HTMLButtonElement).disabled).toBe(true);
	const organize = view.getAllByRole('button', {
		name: /Organize.*1.*file/i,
	})[0] as HTMLButtonElement;
	expect(organize.disabled).toBe(true);
	await fireEvent.click(organize);
	expect(apply).not.toHaveBeenCalled();
	writeReq.resolve();
	await waitFor(() => expect(apiClient.getBatchJob).toHaveBeenCalledTimes(2));
	await waitFor(() => expect(organize.disabled).toBe(false));
	await fireEvent.click(organize);
	await waitFor(() => expect(apply).toHaveBeenCalledOnce());
	view.unmount();

	override.mockReset().mockResolvedValue();
	apply.mockClear();
	const v2 = mount();
	await fireEvent.click(await v2.findByRole('button', { name: 'This movie only' }));
	await fireEvent.input(v2.getByLabelText('Name for this movie'), {
		target: { value: 'Changed during Organize' },
	});
	await fireEvent.click(v2.getAllByRole('button', { name: /Organize.*1.*file/i })[0]);
	await waitFor(() => expect(apply).toHaveBeenCalledOnce());
	expect((v2.getByRole('button', { name: 'This movie only' }) as HTMLButtonElement).disabled).toBe(
		true,
	);
	expect((v2.getByRole('button', { name: 'Set name' }) as HTMLButtonElement).disabled).toBe(true);
	await fireEvent.click(v2.getByRole('button', { name: 'Set name' }));
	expect(override).not.toHaveBeenCalled();
});

it.each([true, false])(
	'ignores old override completion after job navigation (same file: %s)',
	async (sameFile) => {
		const a = original();
		const b = structuredClone(a);
		b.id = 'other-job';
		const otherPath = sameFile ? filePath : '/synthetic/OTHER-001.mp4';
		b.results[otherPath] = {
			...b.results[filePath],
			file_path: otherPath,
			result_id: 'result-b',
			movie_id: 'OTHER-001',
			movie: {
				...b.results[filePath].movie!,
				id: 'OTHER-001',
				code: 'other001',
				credits: [{ id: 99, actress_id: 7 }],
			},
		};
		if (!sameFile) delete b.results[filePath];
		let readsB = 0;
		let rejectBRefresh = false;
		vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async (id) => {
			if (id === 'credit-job') return structuredClone(a);
			readsB++;
			if (rejectBRefresh) throw new Error('Job B refresh triggered by old A override');
			return structuredClone(b);
		});
		vi.mocked(apiClient.listCollisions).mockResolvedValue({ collisions: [] });
		const writeReq = deferred<void>();
		vi.spyOn(apiClient, 'updateCreditOverride').mockReturnValueOnce(writeReq.promise);
		const apply = vi.spyOn(apiClient, 'organizeBatchJob').mockResolvedValue({} as never);
		const view = mount();
		await fireEvent.click(await view.findByRole('button', { name: 'This movie only' }));
		await fireEvent.input(view.getByLabelText('Name for this movie'), {
			target: { value: 'A saved name' },
		});
		await fireEvent.click(view.getByRole('button', { name: 'Set name' }));
		setRoute('other-job');
		await waitFor(() => expect(apiClient.listCollisions).toHaveBeenCalledWith('other001'));
		const readsBefore = readsB;
		rejectBRefresh = true;
		writeReq.resolve();
		await new Promise((r) => setTimeout(r, 50));
		expect(readsB).toBe(readsBefore);
		expect(view.queryByText('Job B refresh triggered by old A override')).toBeNull();
		await fireEvent.click(view.getAllByRole('button', { name: /Organize.*1.*file/i })[0]);
		await waitFor(() => expect(apply).toHaveBeenCalledOnce());
		expect(apply.mock.calls[0][0]).toBe('other-job');
	},
);

it.each(['credit_conflict', 'credit_status_unavailable'] as const)(
	'retains %s resolution after reload without inventing retry options',
	async (errorCode) => {
		const current = original();
		Object.assign(current.results[filePath], {
			status: 'failed',
			error_code: errorCode,
			error: 'Credit gate rejected Apply',
		});
		Object.assign(current, { status: 'failed', failed: 2, completed: 0 });
		current.results['/synthetic/unidentified.mp4'] = makeFileResult({
			file_path: '/synthetic/unidentified.mp4',
			movie_id: 'unknown',
			result_id: 'raw-failure',
			status: 'failed',
			error: 'No scraper result',
			movie: undefined,
		});
		vi.spyOn(apiClient, 'getBatchJob').mockResolvedValue(current);
		const apply = vi.spyOn(apiClient, 'organizeBatchJob').mockResolvedValue({} as never);
		const resolve = vi.spyOn(apiClient, 'resolveCollision').mockImplementation(async () => {
			vi.mocked(apiClient.listCollisions).mockResolvedValue({ collisions: [] });
			return { remaining_open: 0 } as never;
		});
		const view = mount();
		await fireEvent.click(await view.findByRole('button', { name: /Keep catalog/ }));
		await waitFor(() => expect(resolve).toHaveBeenCalledOnce());
		await waitFor(() => expect(observedReview.state?.isSavingEdits).toBe(false));
		expect(
			(view.getByRole('button', { name: /Retry Failed/i }) as HTMLButtonElement).disabled,
		).toBe(true);
		expect(view.getByText(/This saved job cannot be retried here/i)).toBeTruthy();
		await fireEvent.click(view.getByRole('tab', { name: /Failed/ }));
		expect(view.getAllByRole('button', { name: /Search Manually/i })).toHaveLength(1);
		expect(view.getByText('unidentified.mp4')).toBeTruthy();
		await observedReview.state?.retryFailed();
		expect(apply).not.toHaveBeenCalled();
	},
);

it.each(['Set name', 'Clear override'])(
	'blocks Apply on failed %s, preserves the draft, and permits an explicit retry',
	async (action) => {
		const fixture = original();
		fixture.results[filePath].movie!.credits![0] = {
			id: 41,
			actress_id: 7,
			override_name: 'Old name',
			user_override: true,
		};
		vi.spyOn(apiClient, 'getBatchJob').mockResolvedValue(fixture);
		vi.mocked(apiClient.listCollisions).mockResolvedValue({ collisions: [] });
		const override = vi
			.spyOn(apiClient, 'updateCreditOverride')
			.mockRejectedValueOnce(new Error('Name write failed'));
		const apply = vi.spyOn(apiClient, 'organizeBatchJob').mockResolvedValue({} as never);
		const view = mount();
		await fireEvent.click(await view.findByRole('button', { name: 'This movie only' }));
		await fireEvent.input(view.getByLabelText('Name for this movie'), {
			target: { value: 'New draft' },
		});
		await fireEvent.click(view.getByRole('button', { name: action }));
		await view.findByText('Name write failed');
		const organize = view.getAllByRole('button', {
			name: /Organize.*1.*file/i,
		})[0] as HTMLButtonElement;
		expect(organize.disabled).toBe(true);
		expect((view.getByLabelText('Name for this movie') as HTMLInputElement).value).toBe(
			'New draft',
		);
		await fireEvent.click(organize);
		expect(apply).not.toHaveBeenCalled();
		override.mockResolvedValueOnce();
		await fireEvent.click(view.getByRole('button', { name: action }));
		await waitFor(() => expect(organize.disabled).toBe(false));
		expect(override).toHaveBeenCalledTimes(2);
	},
);

it('wires Continue summary, poster-grid guidance jump, and pending-resolution non-remount guard', async () => {
	let current = original();
	vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(current));
	vi.mocked(apiClient.listCollisions).mockResolvedValue({ collisions: [] });
	vi.spyOn(apiClient, 'organizeBatchJob').mockImplementation(async () => {
		current = structuredClone(current);
		current.status = 'organized';
		current.apply_generation = 1;
		return { apply_generation: 1 } as never;
	});
	const v1 = mount();
	await fireEvent.click((await v1.findAllByRole('button', { name: /Organize.*1.*file/i }))[0]);
	await v1.findByText('Organization Complete!');
	observedReview.state!.fileStatuses.clear();
	await v1.findByText(/All 1 file\(s\) organized successfully/);
	const { goto } = await import('$app/navigation');
	vi.mocked(goto).mockClear();
	await fireEvent.click(v1.getByRole('button', { name: /Return to Browse now/i }));
	expect(goto).toHaveBeenCalledWith('/browse');
	v1.unmount();

	const withSecond = original();
	const second = '/synthetic/SECOND.mp4';
	withSecond.results[second] = {
		...withSecond.results[filePath],
		file_path: second,
		result_id: 'second',
		movie_id: 'SECOND',
		status: 'failed',
		error_code: 'credit_conflict',
		error: 'apply blocked by an open credit collision',
		movie: { ...withSecond.results[filePath].movie!, id: 'SECOND', code: 'second002' },
	};
	withSecond.failed = 1;
	vi.spyOn(apiClient, 'getBatchJob').mockResolvedValue(withSecond);
	Object.defineProperty(Element.prototype, 'scrollIntoView', {
		configurable: true,
		value: vi.fn(),
	});
	setRoute('credit-job', 'poster');
	const v2 = mount();
	const action = await v2.findByRole('button', { name: 'Review actress-credit conflicts' });
	await fireEvent.click(action);
	await waitFor(() => expect(apiClient.listCollisions).toHaveBeenCalledWith('second002'));
	const panel = await v2.findByRole('region', { name: 'Actress-credit conflicts' });
	await waitFor(() => expect(document.activeElement).toBe(panel));
	expect(observedReview.state?.currentMovie?.code).toBe('second002');
	expect(observedReview.state?.viewMode).toBe('detail');
	await v2.findByText(/No open actress-credit conflicts were found/);
	const n = vi.mocked(apiClient.listCollisions).mock.calls.length;
	await fireEvent.click(action);
	await waitFor(() =>
		expect(vi.mocked(apiClient.listCollisions).mock.calls.length).toBeGreaterThan(n),
	);
	v2.unmount();

	const pendingJob = original();
	Object.assign(pendingJob.results[filePath], {
		status: 'failed',
		error_code: 'credit_conflict',
		error: 'previous credit conflict',
	});
	vi.spyOn(apiClient, 'getBatchJob').mockResolvedValue(pendingJob);
	vi.mocked(apiClient.listCollisions).mockResolvedValue({
		collisions: [
			{
				id: 1,
				credit_id: 41,
				movie_content_id: 'mov001',
				field: 'credited_name',
				reported_value: 'Scraped Name',
				canonical_value: 'Catalog Name',
				status: 'open',
				occurrences: 1,
				current_actress_id: 7,
				allowed_resolutions: ['keep_identity', 'adopt_canonical'],
			},
		],
	});
	const resGate = deferred<{ remaining_open: number }>();
	vi.spyOn(apiClient, 'resolveCollision').mockReturnValueOnce(resGate.promise as never);
	setRoute('credit-job', 'detail');
	const v3 = mount();
	const gAction = (await v3.findByRole('button', {
		name: 'Review actress-credit conflicts',
	})) as HTMLButtonElement;
	await fireEvent.click(await v3.findByRole('button', { name: /Keep catalog/ }));
	await waitFor(() => expect(gAction.disabled).toBe(true));
	const reqRef = observedReview.state!.creditGuidanceRequest;
	const reads = vi.mocked(apiClient.listCollisions).mock.calls.length;
	await fireEvent.click(gAction);
	expect(observedReview.state!.openCreditGuidance(filePath)).toBe(false);
	expect(observedReview.state!.creditGuidanceRequest).toBe(reqRef);
	expect(vi.mocked(apiClient.listCollisions).mock.calls.length).toBe(reads);
	vi.mocked(apiClient.listCollisions).mockResolvedValue({ collisions: [] });
	resGate.resolve({ remaining_open: 0 });
	await waitFor(() => expect(gAction.disabled).toBe(false));
	await waitFor(() => expect(v3.queryByRole('button', { name: /Keep catalog/ })).toBeNull());
	expect(vi.mocked(apiClient.listCollisions).mock.calls.length).toBeGreaterThan(reads);
});
