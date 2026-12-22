import { describe, it, expect } from 'vitest';
import type { Movie } from '$lib/api/types';
import { makeMovie as baseMovie } from '$lib/test-fixtures';
import { buildMovieToSave, buildMovieOverride, rebaseOverlayOntoMovie } from './save-helpers';

const makeMovie = (overrides: Partial<Movie> = {}): Movie =>
	baseMovie({
		id: 'orig-id',
		code: 'orig-code',
		title: 'Orig Title',
		display_title: 'Orig Title',
		maker: 'Orig Maker',
		director: 'Orig Director',
		release_date: '2020-01-01',
		release_year: 2020,
		...overrides,
	});

describe('buildMovieToSave / buildMovieOverride', () => {
	it('clones movies and returns undefined for undefined override', () => {
		const m = makeMovie();
		expect(buildMovieToSave(m)).toEqual(m);
		expect(buildMovieToSave(m)).not.toBe(m);
		expect(buildMovieOverride(undefined)).toBeUndefined();
		expect(buildMovieOverride(m)).toEqual(m);
		expect(buildMovieOverride(m)).not.toBe(m);
	});
});

describe('rebaseOverlayOntoMovie', () => {
	it.each([
		[
			'untouched fields follow fresh server value',
			makeMovie(),
			makeMovie({ maker: 'User Maker' }),
			makeMovie({ title: 'Server Title', display_title: 'Server Title' }),
			{ title: 'Server Title', maker: 'User Maker' },
		],
		[
			'no deltas returns fresh',
			makeMovie(),
			makeMovie(),
			makeMovie({ director: 'Server Director' }),
			makeMovie({ director: 'Server Director' }),
		],
		[
			'nested edits survive while untouched fields follow fresh',
			makeMovie({ actresses: [{ first_name: 'A' }] as never, poster_url: 'https://orig/p.jpg' }),
			makeMovie({ actresses: [{ first_name: 'B' }] as never, poster_url: 'https://orig/p.jpg' }),
			makeMovie({ actresses: [{ first_name: 'A' }] as never, poster_url: 'https://server/p.jpg' }),
			{ actresses: [{ first_name: 'B' }], poster_url: 'https://server/p.jpg' },
		],
		[
			'changed id rides along as user rekey intent',
			makeMovie({ id: 'OLD-1' }),
			makeMovie({ id: 'NEW-1' }),
			makeMovie({ id: 'OLD-1', title: 'Server Title' }),
			{ id: 'NEW-1', title: 'Server Title' },
		],
		[
			'keeps fresh cast generation while preserving safe edits',
			makeMovie({ cast_version: 'cast-v1', actresses: [{ id: 1 }], updated_at: 'old-time' }),
			makeMovie({ cast_version: 'stale-cast', actresses: [{ id: 9 }], maker: 'User Maker' }),
			makeMovie({
				cast_version: 'cast-v2',
				actresses: [{ id: 2 }],
				updated_at: 'new-time',
				title: 'Canonical Title',
			}),
			{
				cast_version: 'cast-v2',
				actresses: [{ id: 2 }],
				maker: 'User Maker',
				updated_at: 'new-time',
				title: 'Canonical Title',
			},
		],
		[
			'preserves edits on omitempty keys absent from baseline',
			makeMovie(),
			makeMovie({
				poster_crop_bounds: { x: 0.1, y: 0.2, width: 0.5, height: 0.6 },
				poster_crop_source_full: true,
				trailer_url: 'https://cdn.example/trailer.mp4',
			}),
			makeMovie({ title: 'Server Title' }),
			{
				title: 'Server Title',
				poster_crop_bounds: { x: 0.1, y: 0.2, width: 0.5, height: 0.6 },
				poster_crop_source_full: true,
				trailer_url: 'https://cdn.example/trailer.mp4',
			},
		],
	])('%s', (_name, baseline, overlay, fresh, want) => {
		expect(rebaseOverlayOntoMovie(baseline, overlay, fresh)).toMatchObject(want);
	});

	it('preserves explicit clear of previously-seen field and skips clear when absent from baseline', () => {
		const b1 = makeMovie();
		const o1 = makeMovie();
		(o1 as unknown as Record<string, unknown>).maker = undefined;
		expect(
			rebaseOverlayOntoMovie(b1, o1, makeMovie({ maker: 'Server Maker' })).maker,
		).toBeUndefined();

		const b2 = makeMovie();
		delete (b2 as unknown as Record<string, unknown>).content_id;
		const o2 = makeMovie();
		(o2 as unknown as Record<string, unknown>).content_id = undefined;
		const f2 = makeMovie();
		(f2 as unknown as Record<string, unknown>).content_id = 'cid-x';
		expect(
			(rebaseOverlayOntoMovie(b2, o2, f2) as unknown as Record<string, unknown>).content_id,
		).toBe('cid-x');
	});
});
