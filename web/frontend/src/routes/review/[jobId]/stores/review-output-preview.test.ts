import { cleanup, waitFor } from '@testing-library/svelte';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { apiClient } from '$lib/api/client';
import type { BatchJobResponse, Movie } from '$lib/api/types';
import { createQueryClientTracker } from '../../../../../test/harness/dom';
import { makeSingleReviewJob } from '../../../../../test/harness/review';
import { mountReviewState } from '../../../../../test/harness/review-mount';

vi.mock('$lib/query/queries', () => ({ createConfigQuery: () => ({ data: null }) }));
vi.mock('$lib/stores/websocket', () => ({
	websocketStore: { subscribe: () => () => {}, clearMessages: vi.fn() },
}));

const tracker = createQueryClientTracker();
const filePath = '/synthetic/movie.mp4';
let serverJob: BatchJobResponse;

const folderFor = (movie: Movie) =>
	(movie.actresses ?? [])
		.map(
			(actress) =>
				movie.credits?.find((credit) => credit.actress_id === actress.id)?.override_name ||
				actress.first_name,
		)
		.join(', ');

beforeEach(() => {
	sessionStorage.clear();
	serverJob = makeSingleReviewJob('a');
	serverJob.results[filePath].movie!.actresses = [
		{ id: 1, first_name: 'Alpha' },
		{ id: 2, first_name: 'Beta' },
	];
	vi.spyOn(apiClient, 'getBatchJob').mockImplementation(async () => structuredClone(serverJob));
	vi.spyOn(apiClient, 'getExistingNFO').mockResolvedValue({} as never);
	vi.spyOn(apiClient, 'updateBatchMovie').mockImplementation(async (_job, _result, movie) => {
		serverJob.results[filePath].movie = JSON.parse(JSON.stringify(movie));
		return {} as never;
	});
	vi.spyOn(apiClient, 'previewOrganize').mockImplementation(async (_job, _result, request) => {
		const folder = folderFor(request.movie ?? serverJob.results[filePath].movie!);
		return { folder_name: folder, file_name: 'a', full_path: `/synthetic/output/${folder}/a` };
	});
});
afterEach(() => {
	cleanup();
	tracker.clear();
	vi.restoreAllMocks();
	sessionStorage.clear();
});

async function mountWithPreview() {
	const { state } = await mountReviewState({
		destination: '/synthetic/output',
		clients: tracker.clients,
	});
	await waitFor(() => expect(state.preview?.folder_name).toBe('Alpha, Beta'));
	return state;
}

it.each([
	['reordered', (cast: Movie['actresses']) => [...cast!].reverse(), 'Beta, Alpha'],
	[
		'renamed',
		(cast: Movie['actresses']) => [{ ...cast![0], first_name: 'Gamma' }, cast![1]],
		'Gamma, Beta',
	],
])('refreshes the output preview after %s actresses auto-save', async (_name, edit, folder) => {
	const state = await mountWithPreview();
	state.updateCurrentMovie({
		...state.currentMovie!,
		actresses: edit(state.currentMovie!.actresses),
	});
	await state.saveAllEdits();
	expect(state.editedMovies.size).toBe(0);
	await waitFor(() => expect(state.preview?.folder_name).toBe(folder));
});

it('refreshes the output preview after a movie-specific name is persisted', async () => {
	const state = await mountWithPreview();
	const mutation = state.beginCreditMutation('credit:1', 'a')!;
	serverJob.results[filePath].movie!.credits = [
		{ id: 1, actress_id: 1, override_name: 'Credited', user_override: true } as never,
	];
	await mutation.finish();
	await waitFor(() => expect(state.preview?.folder_name).toBe('Credited, Beta'));
});

it('does not refetch the output preview when a job refresh leaves the movie unchanged', async () => {
	const state = await mountWithPreview();
	const calls = vi.mocked(apiClient.previewOrganize).mock.calls.length;
	await state.beginCreditMutation('credit:1', 'a')!.finish();
	await new Promise((resolve) => setTimeout(resolve, 350));
	expect(apiClient.previewOrganize).toHaveBeenCalledTimes(calls);
});
