import { describe, it, expect } from 'vitest';
import { calculateCompleteness } from './completeness';
import type { Movie, CompletenessConfig } from '$lib/api/types';
import { makeMovie } from '$lib/test-fixtures';

const essentialMovie: Movie = makeMovie({
	poster_url: 'https://example.com/poster.jpg',
	cover_url: 'https://example.com/cover.jpg',
	actresses: [{ id: 1, first_name: 'Jane' }],
	genres: [{ id: 1, name: 'Drama' }],
});

const importantMovie: Movie = {
	...essentialMovie,
	description: 'A great movie',
	maker: 'Studio A',
	release_date: '2024-01-01',
	director: 'Director A',
	runtime: 120,
	trailer_url: 'https://example.com/trailer.mp4',
	screenshot_urls: ['url1', 'url2', 'url3'],
};

const fullMovie: Movie = {
	...importantMovie,
	label: 'Label A',
	series: 'Series A',
	rating_score: 8.5,
	original_title: 'Original Title',
	translations: [{ id: 1, language: 'en', title: 'English Title' }],
};

describe('calculateCompleteness', () => {
	it.each([
		['title-only', makeMovie(), 10, 'incomplete'],
		['below 40 boundary', { ...essentialMovie, actresses: [], genres: [] }, 30, 'incomplete'],
		['40 boundary', { ...essentialMovie, genres: [] }, 40, 'partial'],
		['essential-only', essentialMovie, 50, 'partial'],
		[
			'partial with description',
			{ ...essentialMovie, description: 'A description' },
			55,
			'partial',
		],
		['partial screenshots', { ...importantMovie, screenshot_urls: ['url1'] }, 83, 'complete'],
		['essential + important', importantMovie, 85, 'complete'],
		['fully populated', fullMovie, 100, 'complete'],
		[
			'explicitly undefined optional fields',
			makeMovie({
				poster_url: undefined,
				cover_url: undefined,
				actresses: undefined,
				genres: undefined,
				description: undefined,
				maker: undefined,
				release_date: undefined,
				director: undefined,
				runtime: undefined,
				trailer_url: undefined,
				screenshot_urls: undefined,
				label: undefined,
				series: undefined,
				rating_score: undefined,
				original_title: undefined,
				translations: undefined,
			}),
			10,
			'incomplete',
		],
	] as Array<[string, Movie, number, string]>)(
		'scores %s -> %i (%s)',
		(_name, movie, score, tier) => {
			const res = calculateCompleteness(movie);
			expect(res.score).toBe(score);
			expect(res.tier).toBe(tier);
			expect(Number.isInteger(res.score)).toBe(true);
		},
	);

	it.each([
		['runtime=0', { runtime: 0 }, 'Runtime', false],
		['runtime=NaN', { runtime: NaN }, 'Runtime', false],
		['runtime=-1', { runtime: -1 }, 'Runtime', false],
		['runtime=90', { runtime: 90 }, 'Runtime', true],
		['rating_score=0', { rating_score: 0 }, 'Rating', false],
		['rating_score=NaN', { rating_score: NaN }, 'Rating', false],
		['release_year=0', { release_year: 0 }, 'Release Date', false],
		['empty release_date', { release_date: '' }, 'Release Date', false],
		['whitespace description', { description: '   ' }, 'Description', false],
		['empty actresses', { actresses: [] }, 'Actresses', false],
		['non-empty actresses', { actresses: [{ id: 1, first_name: 'Jane' }] }, 'Actresses', true],
		['empty genres', { genres: [] }, 'Genres', false],
		['non-empty genres', { genres: [{ id: 1, name: 'Drama' }] }, 'Genres', true],
		['0 screenshots', { screenshot_urls: [] }, 'Screenshots', false],
		['2 screenshots', { screenshot_urls: ['u1', 'u2'] }, 'Screenshots', true],
		['3 screenshots', { screenshot_urls: ['u1', 'u2', 'u3'] }, 'Screenshots', true],
	] as Array<[string, Partial<Movie>, string, boolean]>)(
		'field fill rule: %s -> %s=%s',
		(_label, patch, fieldName, filled) => {
			const cat = calculateCompleteness(makeMovie(patch)).breakdown.find(
				(c) => c.name === fieldName,
			);
			expect(cat?.filled).toBe(filled);
		},
	);

	it('graduates screenshot scores (0 < 1/2 < 3+)', () => {
		const s0 = calculateCompleteness({ ...importantMovie, screenshot_urls: [] }).score;
		const s1 = calculateCompleteness({ ...importantMovie, screenshot_urls: ['u1'] }).score;
		const s2 = calculateCompleteness({ ...importantMovie, screenshot_urls: ['u1', 'u2'] }).score;
		const s3 = calculateCompleteness(importantMovie).score;
		expect(s2).toBeGreaterThan(s0);
		expect(s3).toBeGreaterThan(s1);
	});

	it('produces 17 breakdown entries with expected tiers and weights summing to 1.0', () => {
		const { breakdown } = calculateCompleteness(makeMovie());
		expect(breakdown.map((c) => c.name)).toEqual([
			'Title',
			'Poster',
			'Cover',
			'Actresses',
			'Genres',
			'Description',
			'Maker',
			'Release Date',
			'Director',
			'Runtime',
			'Trailer',
			'Screenshots',
			'Label',
			'Series',
			'Rating',
			'Original Title',
			'Translations',
		]);
		expect(breakdown.reduce((s, c) => s + c.weight, 0)).toBeCloseTo(1.0, 10);
		for (const [tier, count, weight] of [
			['essential', 5, 0.1],
			['important', 7, 0.05],
			['nice-to-have', 5, 0.03],
		] as const) {
			const group = breakdown.filter((c) => c.tier === tier);
			expect(group).toHaveLength(count);
			for (const c of group) {
				expect(c.weight).toBeCloseTo(weight, 10);
				expect(typeof c.filled).toBe('boolean');
			}
		}
	});

	it('applies custom config weights, field tier moves, normalization, and disabled fallback', () => {
		const customConfig: CompletenessConfig = {
			enabled: true,
			tiers: {
				essential: { weight: 70, fields: ['title', 'poster_url'] },
				important: { weight: 20, fields: ['description', 'maker'] },
				nice_to_have: { weight: 10, fields: ['label'] },
			},
		};
		const minimal = calculateCompleteness(makeMovie(), customConfig);
		expect(minimal.breakdown).toHaveLength(5);
		expect(minimal.breakdown.filter((c) => c.tier === 'essential').map((c) => c.name)).toEqual([
			'Title',
			'Poster',
		]);
		const partialMovie = makeMovie({ poster_url: 'https://example.com/poster.jpg' });
		expect(calculateCompleteness(partialMovie, customConfig).score).not.toBe(
			calculateCompleteness(partialMovie).score,
		);
		expect(
			calculateCompleteness(
				makeMovie({ poster_url: 'p', description: 'd', maker: 'm', label: 'l' }),
				customConfig,
			),
		).toMatchObject({ score: 100, tier: 'complete' });

		const moved = calculateCompleteness(makeMovie(), {
			enabled: true,
			tiers: {
				essential: { weight: 50, fields: ['title', 'label'] },
				important: { weight: 35, fields: ['description'] },
				nice_to_have: { weight: 15, fields: ['poster_url'] },
			},
		});
		expect(moved.breakdown.find((c) => c.name === 'Label')?.tier).toBe('essential');
		expect(moved.breakdown.find((c) => c.name === 'Poster')?.tier).toBe('nice-to-have');

		const disabled = calculateCompleteness(makeMovie(), { ...customConfig, enabled: false });
		const def = calculateCompleteness(makeMovie());
		expect(disabled.score).toBe(def.score);
		expect(disabled.breakdown.length).toBe(def.breakdown.length);
		expect(calculateCompleteness(makeMovie(), undefined).score).toBe(def.score);

		const unnormalized: CompletenessConfig = {
			enabled: true,
			tiers: {
				essential: { weight: 60, fields: ['title', 'poster_url'] },
				important: { weight: 30, fields: ['description'] },
				nice_to_have: { weight: 20, fields: ['label'] },
			},
		};
		expect(
			calculateCompleteness(
				makeMovie({ poster_url: 'p', description: 'd', label: 'l' }),
				unnormalized,
			),
		).toMatchObject({ score: 100, tier: 'complete' });
		const onlyTitle = calculateCompleteness(makeMovie(), unnormalized).score;
		expect(onlyTitle).toBeGreaterThanOrEqual(0);
		expect(onlyTitle).toBeLessThanOrEqual(100);
	});
});
