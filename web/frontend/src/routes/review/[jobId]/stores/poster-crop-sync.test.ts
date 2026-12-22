import { describe, it, expect } from 'vitest';
import type { Movie } from '$lib/api/types';
import { makeMovie as baseMovie } from '$lib/test-fixtures';
import { buildMovieToSave } from './save-helpers';
import {
	applyCropEcho,
	clearCropGeometry,
	rescrapeClearedMovieKeys,
	siblingResultFilePaths,
} from './poster-crop-sync';

const makeMovie = (overrides: Partial<Movie> = {}): Movie =>
	baseMovie({
		id: 'ABC-001',
		code: 'ABC-001',
		title: 'Subject',
		poster_url: 'https://cdn.example/poster.jpg',
		cover_url: 'https://cdn.example/cover.jpg',
		should_crop_poster: true,
		cropped_poster_url: '/api/v1/temp/posters/job/ABC-001.jpg?v=1',
		...overrides,
	});

const BOUNDS = { x: 0.1, y: 0.05, width: 0.4, height: 0.9, source_aspect: 1.667 };
const cropEcho = {
	cropped_poster_url: '/api/v1/temp/posters/job/ABC-001.jpg?v=2',
	should_crop_poster: false,
	poster_crop_bounds: BOUNDS,
	poster_crop_source_full: true,
};

describe('applyCropEcho', () => {
	it('writes echoed geometry, drops both keys on null echo, and round-trips through buildMovieToSave', () => {
		const synced = applyCropEcho(makeMovie(), cropEcho);
		expect(synced).toMatchObject({
			poster_crop_bounds: BOUNDS,
			poster_crop_source_full: true,
			should_crop_poster: false,
		});
		expect(synced.cropped_poster_url).toContain('v=2');
		expect(JSON.parse(JSON.stringify(buildMovieToSave(synced)))).toMatchObject({
			poster_crop_bounds: BOUNDS,
			poster_crop_source_full: true,
			should_crop_poster: false,
		});

		const legacy = applyCropEcho(
			makeMovie({ poster_crop_bounds: BOUNDS, poster_crop_source_full: true }),
			{
				cropped_poster_url: '/api/v1/temp/posters/job/ABC-001.jpg?v=3',
				should_crop_poster: false,
				poster_crop_bounds: null,
				poster_crop_source_full: false,
			},
		);
		expect('poster_crop_bounds' in legacy).toBe(false);
		expect('poster_crop_source_full' in legacy).toBe(false);
		expect(legacy.should_crop_poster).toBe(false);
	});

	it.each([
		[
			'adopts echoed baseline',
			makeMovie(),
			{
				...cropEcho,
				original_poster_url: 'https://cdn.example/scraped.jpg',
				original_cropped_poster_url: 'https://cdn.example/scraped-crop.jpg',
				original_should_crop_poster: true,
			},
			'https://cdn.example/scraped.jpg',
			'scraped-crop',
			true,
		],
		[
			'preserves empty original_poster_url baseline',
			makeMovie({ poster_url: '' }),
			{
				...cropEcho,
				original_poster_url: '',
				original_cropped_poster_url: 'https://cdn.example/scraped-crop.jpg',
				original_should_crop_poster: true,
			},
			'',
			'scraped-crop',
			true,
		],
		['never invents baseline', makeMovie(), cropEcho, undefined, undefined, undefined],
		[
			'never clobbers existing scraped baseline',
			makeMovie({
				original_poster_url: 'https://cdn.example/original.jpg',
				original_cropped_poster_url: 'https://cdn.example/original-crop.jpg',
				original_should_crop_poster: true,
			}),
			cropEcho,
			'https://cdn.example/original.jpg',
			'original-crop',
			true,
		],
	])('%s', (_name, input, echo, wantUrl, wantCropPart, wantShould) => {
		const synced = applyCropEcho(input, echo);
		expect(synced.original_poster_url).toBe(wantUrl);
		if (wantCropPart) expect(synced.original_cropped_poster_url).toContain(wantCropPart);
		expect(synced.original_should_crop_poster).toBe(wantShould);
	});
});

describe('siblingResultFilePaths', () => {
	const results = {
		'/a/IPX-535.mp4': { result_id: 'r1', movie_id: 'IPX-535' },
		'/a/IPX-535-cd2.mp4': { result_id: 'r2', movie_id: 'ipx-535' },
		'/a/OTHER-1.mp4': { result_id: 'r3', movie_id: 'OTHER-1' },
	};

	it.each([
		[results, 'r1', ['/a/IPX-535.mp4', '/a/IPX-535-cd2.mp4']],
		[results, 'nope', []],
		[undefined, 'r1', []],
	])('resolves siblings for %s', (map, id, want) => {
		expect(siblingResultFilePaths(map, id)).toEqual(want);
	});
});

describe('rescrapeClearedMovieKeys', () => {
	it('keys successful rescrapes case-insensitively and ignores failures/empty lists', () => {
		const keys = rescrapeClearedMovieKeys([
			{ movie_id: 'OLD-001', status: 'success', movie: { id: 'NEW-001' } },
			{ movie_id: 'ipx-735', status: 'success', movie: { id: 'IPX-735' } },
			{ movie_id: 'KEEP-002', status: 'success', movie: { id: 'KEEP-002' } },
			{ movie_id: 'FAIL-003', status: 'failed' },
		]);
		expect([...keys]).toEqual(['old-001', 'new-001', 'ipx-735', 'keep-002']);
		expect(rescrapeClearedMovieKeys([]).size).toBe(0);
	});
});

describe('clearCropGeometry', () => {
	it('marks geometry for explicit clear while preserving unrelated edits', () => {
		const cleared = clearCropGeometry(makeMovie({ title: 'Edited', poster_crop_bounds: BOUNDS }));
		expect(cleared.poster_crop_bounds).toBeNull();
		expect(cleared.title).toBe('Edited');
		expect(cleared.poster_url).toBe('https://cdn.example/poster.jpg');
		expect(JSON.parse(JSON.stringify(buildMovieToSave(cleared)))).toHaveProperty(
			'poster_crop_bounds',
			null,
		);
	});
});
