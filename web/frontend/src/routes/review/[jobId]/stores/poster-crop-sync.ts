import type { CropBounds, Movie } from '$lib/api/types';

export interface CropEcho {
	cropped_poster_url: string;
	should_crop_poster: boolean;
	poster_crop_bounds: CropBounds | null;
	poster_crop_source_full: boolean;
	original_poster_url?: string;
	original_cropped_poster_url?: string;
	original_should_crop_poster?: boolean | null;
	poster_revision?: number;
	poster_fingerprint?: string;
}

export function applyCropEcho(movie: Movie, echo: CropEcho): Movie {
	const base: Movie = {
		...movie,
		cropped_poster_url: echo.cropped_poster_url,
		should_crop_poster: echo.should_crop_poster,
		...(echo.original_poster_url !== undefined
			? {
					original_poster_url: echo.original_poster_url,
					original_cropped_poster_url: echo.original_cropped_poster_url,
					original_should_crop_poster: echo.original_should_crop_poster ?? null,
				}
			: {}),
	};
	delete base.poster_crop_bounds;
	delete base.poster_crop_source_full;
	if (echo.poster_crop_bounds == null) {
		return base;
	}
	return {
		...base,
		poster_crop_bounds: echo.poster_crop_bounds,
		poster_crop_source_full: echo.poster_crop_source_full,
	};
}

export function siblingResultFilePaths(
	results: Record<string, { result_id?: string; movie_id?: string }> | undefined,
	resultId: string,
): string[] {
	if (!results) return [];
	const entry = Object.values(results).find((r) => r?.result_id === resultId);
	const movieId = entry?.movie_id;
	if (!movieId) return [];
	const folded = movieId.toLowerCase();
	return Object.entries(results)
		.filter(([, r]) => (r?.movie_id ?? '').toLowerCase() === folded)
		.map(([filePath]) => filePath);
}

export function rescrapeClearedMovieKeys(
	results: ReadonlyArray<{ movie_id: string; status: string; movie?: { id?: string } }>,
): Set<string> {
	const keys = new Set<string>();
	for (const r of results) {
		if (r.status !== 'success') continue;
		if (r.movie_id) keys.add(r.movie_id.toLowerCase());
		if (r.movie?.id) keys.add(r.movie.id.toLowerCase());
	}
	return keys;
}

export function clearCropGeometry(movie: Movie): Movie {
	return { ...movie, poster_crop_bounds: null };
}
