import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { FileResult, Movie } from '$lib/api/types';

const { confirmDialogMock, getExistingNFOMock } = vi.hoisted(() => ({
	confirmDialogMock: vi.fn(),
	getExistingNFOMock: vi.fn(),
}));

vi.mock('$lib/stores/dialog.svelte', () => ({
	confirmDialog: confirmDialogMock,
}));

vi.mock('$lib/api/client', () => ({
	apiClient: {
		getExistingNFO: getExistingNFOMock,
		getPreviewImageURL: (url: string) => `/preview?url=${encodeURIComponent(url)}`,
	},
}));

import { createReviewMediaActions } from './review-media-actions.svelte';

function deferred<T>() {
	let resolve!: (value: T) => void;
	const promise = new Promise<T>((done) => {
		resolve = done;
	});
	return { promise, resolve };
}

function makeMovie(overrides: Partial<Movie> = {}): Movie {
	return {
		id: 'IPX-535',
		title: 'Initial Title',
		cover_url: 'https://example.com/old-cover.jpg',
		poster_url: 'https://example.com/old-poster.jpg',
		...overrides,
	} as Movie;
}

function makeResult(movie: Movie, overrides: Partial<FileResult> = {}): FileResult {
	return {
		result_id: 'res-1',
		file_path: '/media/IPX-535.mp4',
		movie_id: movie.id,
		status: 'completed',
		movie,
		...overrides,
	} as FileResult;
}

describe('createReviewMediaActions confirmation freshness', () => {
	let cleanup: (() => void) | undefined;

	beforeEach(() => {
		confirmDialogMock.mockReset();
		getExistingNFOMock.mockReset().mockResolvedValue({ exists: false });
	});

	afterEach(() => {
		cleanup?.();
		cleanup = undefined;
	});

	it('re-reads the latest movie after confirming useScreenshotAsCover', async () => {
		const dialog = deferred<boolean>();
		confirmDialogMock.mockReturnValueOnce(dialog.promise);

		let jobId = 'job-1';
		let movie = makeMovie({ title: 'Initial Title', director: 'Old Director' });
		let result = makeResult(movie);
		const updateCurrentMovie = vi.fn();

		let actions!: ReturnType<typeof createReviewMediaActions>;
		cleanup = $effect.root(() => {
			actions = createReviewMediaActions({
				getJobId: () => jobId,
				getJob: () => null,
				getCurrentResult: () => result,
				getCurrentMovie: () => movie,
				getEditedMovies: () => new Map(),
				updateCurrentMovie,
				clearPosterPreviewOverride: vi.fn(),
				applyPosterFromUrl: vi.fn(),
			});
		});

		const pending = actions.useScreenshotAsCover('https://example.com/shot-1.jpg');

		movie = makeMovie({ title: 'Refreshed Title', director: 'Updated Director' });
		result = makeResult(movie);

		dialog.resolve(true);
		await pending;

		expect(updateCurrentMovie).toHaveBeenCalledTimes(1);
		expect(updateCurrentMovie).toHaveBeenCalledWith(
			expect.objectContaining({
				title: 'Refreshed Title',
				director: 'Updated Director',
				cover_url: 'https://example.com/shot-1.jpg',
			}),
		);
	});

	it('aborts useScreenshotAsCover if result or job changes while confirmation is open', async () => {
		const dialog = deferred<boolean>();
		confirmDialogMock.mockReturnValueOnce(dialog.promise);

		let jobId = 'job-1';
		let movie = makeMovie();
		let result = makeResult(movie);
		const updateCurrentMovie = vi.fn();

		let actions!: ReturnType<typeof createReviewMediaActions>;
		cleanup = $effect.root(() => {
			actions = createReviewMediaActions({
				getJobId: () => jobId,
				getJob: () => null,
				getCurrentResult: () => result,
				getCurrentMovie: () => movie,
				getEditedMovies: () => new Map(),
				updateCurrentMovie,
				clearPosterPreviewOverride: vi.fn(),
				applyPosterFromUrl: vi.fn(),
			});
		});

		const pending = actions.useScreenshotAsCover('https://example.com/shot-1.jpg');

		const otherMovie = makeMovie({ id: 'ABC-999', title: 'Other Movie' });
		result = makeResult(otherMovie, { result_id: 'res-2', file_path: '/media/ABC-999.mp4' });
		movie = otherMovie;

		dialog.resolve(true);
		await pending;

		expect(updateCurrentMovie).not.toHaveBeenCalled();

		const dialog2 = deferred<boolean>();
		confirmDialogMock.mockReturnValueOnce(dialog2.promise);
		const pending2 = actions.useScreenshotAsCover('https://example.com/shot-2.jpg');
		jobId = 'job-2';
		dialog2.resolve(true);
		await pending2;

		expect(updateCurrentMovie).not.toHaveBeenCalled();
	});

	it('aborts useScreenshotAsPoster if selection changes while confirmation is open', async () => {
		const dialog = deferred<boolean>();
		confirmDialogMock.mockReturnValueOnce(dialog.promise);

		let jobId = 'job-1';
		let movie = makeMovie();
		let result = makeResult(movie);
		const clearPosterPreviewOverride = vi.fn();
		const applyPosterFromUrl = vi.fn();

		let actions!: ReturnType<typeof createReviewMediaActions>;
		cleanup = $effect.root(() => {
			actions = createReviewMediaActions({
				getJobId: () => jobId,
				getJob: () => null,
				getCurrentResult: () => result,
				getCurrentMovie: () => movie,
				getEditedMovies: () => new Map(),
				updateCurrentMovie: vi.fn(),
				clearPosterPreviewOverride,
				applyPosterFromUrl,
			});
		});

		const pending = actions.useScreenshotAsPoster('https://example.com/shot-1.jpg');

		const otherMovie = makeMovie({ id: 'ABC-999' });
		result = makeResult(otherMovie, { result_id: 'res-2', file_path: '/media/ABC-999.mp4' });
		movie = otherMovie;

		dialog.resolve(true);
		await pending;

		expect(clearPosterPreviewOverride).not.toHaveBeenCalled();
		expect(applyPosterFromUrl).not.toHaveBeenCalled();

		const dialog2 = deferred<boolean>();
		confirmDialogMock.mockReturnValueOnce(dialog2.promise);
		const pending2 = actions.useScreenshotAsPoster('https://example.com/shot-2.jpg');
		dialog2.resolve(true);
		await pending2;

		expect(clearPosterPreviewOverride).toHaveBeenCalledTimes(1);
		expect(applyPosterFromUrl).toHaveBeenCalledWith('res-2', 'https://example.com/shot-2.jpg');
	});
});
