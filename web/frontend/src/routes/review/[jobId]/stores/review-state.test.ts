import { describe, it, expect } from 'vitest';
import { createReviewSelectionModel } from './review-selection.svelte';
import type { Movie } from '$lib/api/types';
import { makeMovie } from '$lib/test-fixtures';

interface MovieGroup {
	movieId: string;
	results: { file_path: string }[];
	primaryResult: { file_path: string; movie: Movie | null };
}

const createModel = (movieGroups: MovieGroup[]) =>
	createReviewSelectionModel({
		getMovieGroups: () => movieGroups,
		getEffectiveMovie: (_path, original) => original ?? null,
		getCompletenessConfig: () => undefined,
	});

const makeGroup = (movieId: string, overrides: Partial<Movie> = {}): MovieGroup => ({
	movieId,
	results: [{ file_path: `/path/to/${movieId}.mp4` }],
	primaryResult: {
		file_path: `/path/to/${movieId}.mp4`,
		movie: makeMovie({ id: movieId, title: `${movieId} Title`, ...overrides }),
	},
});

describe('review selection model', () => {
	const groups = ['IPX-535', 'ABC-123', 'SSIS-001', 'SSIS-002', 'SSIS-003'].map((id) =>
		makeGroup(id),
	);

	it('manages toggle, anchor, shift-range (forward/reverse/no-anchor), and selectionMode gating', () => {
		const state = createModel(groups);
		state.toggleMovieSelection('IPX-535', false);
		expect(state.selectedCount).toBe(0);

		state.toggleSelectionMode();
		state.toggleMovieSelection('IPX-535', false);
		expect(state.selectedMovieIds.has('IPX-535')).toBe(true);
		expect(state.lastSelectedMovieId).toBe('IPX-535');

		state.toggleMovieSelection('ABC-123', false);
		expect(state.lastSelectedMovieId).toBe('ABC-123');
		state.toggleMovieSelection('ABC-123', false);
		expect(state.selectedMovieIds.has('ABC-123')).toBe(false);
		expect(state.lastSelectedMovieId).toBe('ABC-123');

		state.toggleMovieSelection('IPX-535', false);
		expect(state.selectedCount).toBe(0);

		state.toggleMovieSelection('IPX-535', false);
		state.toggleMovieSelection('SSIS-002', true);
		expect([...state.selectedMovieIds]).toEqual(['IPX-535', 'ABC-123', 'SSIS-001', 'SSIS-002']);

		state.toggleSelectionMode();
		expect(state.selectedCount).toBe(0);
		expect(state.lastSelectedMovieId).toBeNull();

		state.toggleSelectionMode();
		state.toggleMovieSelection('ABC-123', true);
		expect([...state.selectedMovieIds]).toEqual(['ABC-123']);

		state.deselectAllMovies();
		expect(state.lastSelectedMovieId).toBeNull();
		state.toggleMovieSelection('SSIS-002', false);
		state.toggleMovieSelection('ABC-123', true);
		expect([...state.selectedMovieIds].sort()).toEqual(['ABC-123', 'SSIS-001', 'SSIS-002']);
	});

	it('supports selectMovieRange, selectAllMovies, deselectAllMovies, and allSelected', () => {
		const state = createModel(groups);
		expect(state.allSelected).toBe(false);
		state.selectMovieRange(1, 3);
		expect([...state.selectedMovieIds]).toEqual(['ABC-123', 'SSIS-001', 'SSIS-002']);
		expect(state.allSelected).toBe(false);

		state.deselectAllMovies();
		state.selectMovieRange(3, 1);
		expect([...state.selectedMovieIds]).toEqual(['ABC-123', 'SSIS-001', 'SSIS-002']);

		state.deselectAllMovies();
		state.selectMovieRange(2, 2);
		expect([...state.selectedMovieIds]).toEqual(['SSIS-001']);

		state.selectAllMovies();
		expect(state.selectedCount).toBe(5);
		expect(state.allSelected).toBe(true);
		state.selectedMovieIds.add('EXTRA-ID');
		expect(state.allSelected).toBe(true);
		expect(createModel([]).allSelected).toBe(false);
	});

	it('filters by completeness tiers, computes tierCounts, and scopes selectAllMovies', () => {
		const tiered = [
			makeGroup('INCOMPLETE-1'),
			makeGroup('PARTIAL-1', {
				poster_url: 'https://example.com/poster.jpg',
				cover_url: 'https://example.com/cover.jpg',
				actresses: [{ id: 1, first_name: 'A' }],
				genres: [{ id: 1, name: 'Drama' }],
			}),
			makeGroup('COMPLETE-1', {
				poster_url: 'https://example.com/poster.jpg',
				cover_url: 'https://example.com/cover.jpg',
				actresses: [{ id: 1, first_name: 'A' }],
				genres: [{ id: 1, name: 'Drama' }],
				description: 'A description',
				maker: 'Studio',
				release_date: '2024-01-01',
				director: 'Director',
				runtime: 120,
				trailer_url: 'https://example.com/trailer.mp4',
				screenshot_urls: ['u1', 'u2', 'u3'],
				label: 'Label',
				series: 'Series',
			}),
		];
		const state = createModel(tiered);
		expect(state.tierCounts).toEqual({ incomplete: 1, partial: 1, complete: 1 });
		expect(state.filteredMovieGroups).toHaveLength(3);

		for (const [keep, dropA, dropB, wantId] of [
			['incomplete', 'partial', 'complete', 'INCOMPLETE-1'],
			['partial', 'incomplete', 'complete', 'PARTIAL-1'],
			['complete', 'incomplete', 'partial', 'COMPLETE-1'],
		] as const) {
			const s = createModel(tiered);
			s.toggleCompletenessTier(dropA);
			s.toggleCompletenessTier(dropB);
			expect(s.filteredMovieGroups.map((g) => g.movieId)).toEqual([wantId]);
			s.selectAllMovies();
			expect([...s.selectedMovieIds]).toEqual([wantId]);
			s.toggleCompletenessTier(keep);
			expect(s.completenessFilter.size).toBe(0);
			expect(s.filteredMovieGroups).toHaveLength(0);
			s.toggleCompletenessTier(keep);
			expect(s.completenessFilter.has(keep)).toBe(true);
		}
	});

	it('handles missing metadata, out-of-bounds ranges, anchor deletion, and full reset', () => {
		const missingGroups: MovieGroup[] = [
			{
				movieId: 'MISSING',
				results: [],
				primaryResult: { file_path: '/missing.mkv', movie: null },
			},
			makeGroup('A'),
		];
		const s1 = createModel(missingGroups);
		expect(s1.filteredMovieGroups).toBe(missingGroups);
		expect(s1.tierCounts).toEqual({ incomplete: 1, partial: 0, complete: 0 });
		s1.toggleCompletenessTier('complete');
		expect(s1.filteredMovieGroups.map((g) => g.movieId)).toEqual(['A']);

		const s2 = createModel([makeGroup('A')]);
		s2.selectMovieRange(-2, 2);
		expect([...s2.selectedMovieIds]).toEqual(['A']);

		const s3 = createModel(['A', 'B', 'C'].map((id) => makeGroup(id)));
		s3.toggleSelectionMode();
		s3.toggleMovieSelection('A', false);
		s3.toggleMovieSelection('B', false);
		s3.deleteSelectedMovieId('A');
		expect(s3.lastSelectedMovieId).toBe('B');
		s3.deleteSelectedMovieId('B');
		expect(s3.lastSelectedMovieId).toBeNull();
		s3.toggleMovieSelection('C', true);
		expect([...s3.selectedMovieIds]).toEqual(['C']);

		const idsRef = s3.selectedMovieIds;
		const filterRef = s3.completenessFilter;
		s3.toggleCompletenessTier('incomplete');
		s3.reset();
		expect(s3.selectedMovieIds).toBe(idsRef);
		expect(s3.completenessFilter).toBe(filterRef);
		expect(s3.selectionMode).toBe(false);
		expect(s3.lastSelectedMovieId).toBeNull();
		expect(s3.selectedCount).toBe(0);
		expect([...s3.completenessFilter]).toEqual(['incomplete', 'partial', 'complete']);
	});
});
