import { render, cleanup } from '@testing-library/svelte';
import { tick } from 'svelte';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { apiClient } from '$lib/api/client';
import type { Movie } from '$lib/api/types';
import { deferred } from '$lib/test-fixtures';
import { buildDisplayTitlePreviewSignature } from '$lib/utils/display-title-preview';
import MovieEditor from './MovieEditor.svelte';
import * as m from '$lib/paraglide/messages';

beforeEach(() => vi.useFakeTimers());
afterEach(() => {
	cleanup();
	vi.useRealTimers();
	vi.restoreAllMocks();
});

const movieFixture = (): Movie =>
	({
		id: 'MIRD-281',
		title: 'Stable title',
		genres: [],
		actresses: [
			{ id: 7, first_name: 'Stable', last_name: 'Name', thumb_url: 'https://example.test/old.jpg' },
		],
		credits: [
			{ actress_id: 7, credited_name: 'Stable Name', render_visible: true, order_index: 0 },
		],
		poster_url: 'https://example.test/old-poster.jpg',
	}) as Movie;

const flushPreview = async (ms = 250) => {
	await tick();
	await vi.advanceTimersByTimeAsync(ms);
	await tick();
};

const mount = (extra: Record<string, unknown> = {}) => {
	const movie = movieFixture();
	const view = render(MovieEditor, {
		movie,
		originalMovie: movie,
		onUpdate: vi.fn(),
		jobId: 'job-1',
		resultId: 'result-1',
		...extra,
	});
	return { movie, view };
};

it('avoids refetch/debounce reset on irrelevant polls and refetches on real title edits', async () => {
	const preview = vi
		.spyOn(apiClient, 'previewDisplayTitle')
		.mockResolvedValue({ display_title: 'Stable rendered title' });
	const { movie, view } = mount();
	await flushPreview();
	expect(preview).toHaveBeenCalledTimes(1);
	const refreshed = {
		...movie,
		poster_url: 'https://example.test/new-poster.jpg',
		actresses: movie.actresses!.map((a) => ({ ...a, thumb_url: 'https://example.test/new.jpg' })),
	};
	expect(buildDisplayTitlePreviewSignature(refreshed)).toBe(
		buildDisplayTitlePreviewSignature(movie),
	);
	await view.rerender({ movie: refreshed });
	await flushPreview();
	expect(preview).toHaveBeenCalledTimes(1);
	await view.rerender({ movie: { ...refreshed, title: 'A genuine title edit' } });
	await flushPreview();
	expect(preview).toHaveBeenCalledTimes(2);
	view.unmount();

	preview.mockClear();
	const debounced = mount();
	await flushPreview(100);
	await debounced.view.rerender({
		movie: { ...debounced.movie, poster_url: 'https://example.test/new.jpg' },
	});
	await flushPreview(105);
	expect(preview).toHaveBeenCalledTimes(1);
});

it('keeps unavailable preview stable on irrelevant poll and ignores stale disabled-target response', async () => {
	vi.spyOn(apiClient, 'previewDisplayTitle').mockRejectedValue(new Error('preview unavailable'));
	const errView = mount();
	await flushPreview();
	expect(errView.view.queryByText(m.movie_display_title_preview_error())).not.toBeNull();
	await errView.view.rerender({
		movie: { ...errView.movie, poster_url: 'https://example.test/new.jpg' },
	});
	await tick();
	expect(errView.view.queryByText(m.movie_display_title_preview_error())).not.toBeNull();
	expect(errView.view.queryByText(m.movie_display_title_preview_loading())).toBeNull();
	errView.view.unmount();

	const req = deferred<{ display_title: string }>();
	vi.spyOn(apiClient, 'previewDisplayTitle').mockReturnValue(req.promise);
	const stale = mount();
	await flushPreview();
	await stale.view.rerender({ jobId: undefined, resultId: undefined });
	await tick();
	req.resolve({ display_title: 'Stale old result' });
	await tick();
	await stale.view.rerender({ jobId: 'job-2', resultId: 'result-2' });
	await tick();
	expect(stale.view.queryByText('Stale old result')).toBeNull();
});

it.each(['resultId', 'profileId'] as const)('refetches preview when %s changes', async (key) => {
	const preview = vi
		.spyOn(apiClient, 'previewDisplayTitle')
		.mockResolvedValueOnce({ display_title: 'Old title' })
		.mockResolvedValueOnce({ display_title: 'New title' });
	const { view } = mount(key === 'profileId' ? { profileId: '' } : {});
	await flushPreview();
	expect(view.queryByText('Old title')).not.toBeNull();
	await view.rerender(key === 'resultId' ? { resultId: 'result-2' } : { profileId: 'prof-anime' });
	await tick();
	expect(Boolean(view.queryByText('Old title'))).toBe(key === 'profileId');
	await flushPreview();
	expect(preview).toHaveBeenCalledTimes(2);
	if (key === 'resultId') expect(preview.mock.lastCall?.[1]).toBe('result-2');
	expect(view.queryByText('New title')).not.toBeNull();
});
