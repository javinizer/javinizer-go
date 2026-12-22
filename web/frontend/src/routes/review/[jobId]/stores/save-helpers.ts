import type { Movie } from '$lib/api/types';

export function buildMovieToSave(movie: Movie): Movie {
	return { ...movie };
}

export function buildMovieOverride(movie: Movie | undefined): Movie | undefined {
	return movie ? { ...movie } : undefined;
}

const jsonEq = (a: unknown, b: unknown): boolean => JSON.stringify(a) === JSON.stringify(b);

export function rebaseOverlayOntoMovie(baseline: Movie, overlay: Movie, fresh: Movie): Movie {
	const rebased: Movie = { ...fresh };
	const baseRec = baseline as unknown as Record<string, unknown>;
	const overRec = overlay as unknown as Record<string, unknown>;
	const castChanged = baseline.cast_version !== fresh.cast_version;
	const orderConflict =
		overlay.actress_order && baseline.actress_order_version !== fresh.actress_order_version;
	for (const key of Object.keys(overRec)) {
		const value = overRec[key];
		if (key === 'cast_version' || key === 'actress_order_version' || key === 'credits') continue;
		if ((key === 'actresses' || key === 'actress_order') && (castChanged || orderConflict))
			continue;
		const hadBaseline = Object.prototype.hasOwnProperty.call(baseRec, key);
		if (value === undefined) {
			if (hadBaseline && baseRec[key] !== undefined) {
				(rebased as unknown as Record<string, unknown>)[key] = undefined;
			}
			continue;
		}
		if (!hadBaseline || !jsonEq(baseRec[key], value)) {
			(rebased as unknown as Record<string, unknown>)[key] = value;
		}
	}
	return rebased;
}
