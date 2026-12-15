import type { BatchJobResponse, Movie } from '$lib/api/types';

export function mergePersistedMovieIntoBatchJob(
	job: BatchJobResponse,
	lookupKeys: readonly string[],
	persistedMovie: Movie,
): BatchJobResponse {
	const normalizedKeys = new Set(lookupKeys.map((key) => key.trim().toLowerCase()).filter(Boolean));
	for (const result of Object.values(job.results ?? {})) {
		const resultKeys = [
			result.movie_id,
			result.movie?.id,
			result.movie?.code,
			result.movie?.content_id,
		];
		if (
			resultKeys.some((key) => key !== undefined && normalizedKeys.has(key.trim().toLowerCase()))
		) {
			result.movie = JSON.parse(JSON.stringify(persistedMovie)) as Movie;
		}
	}
	return job;
}

export function buildMovieToSave(movie: Movie): Movie {
	return { ...movie };
}

export function buildMovieOverride(movie: Movie | undefined): Movie | undefined {
	return movie ? { ...movie } : undefined;
}

const jsonEq = (a: unknown, b: unknown): boolean => JSON.stringify(a) === JSON.stringify(b);

// rebaseOverlayOntoMovie keeps a REJECTED save's user intent without letting
// it clobber the concurrent edit that caused the rejection (codex P1): the
// post-reject refetch installs newer revisions, so retaining the whole
// pre-conflict overlay would let the next save pass CAS and overwrite the
// concurrent operation's changes. Rebase ONLY the user's field-level deltas
// (fields whose value differs from the pre-save server baseline) onto the
// fresh server movie; every untouched field follows the server. A changed id
// is user rekey intent and rides along like any other field.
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
