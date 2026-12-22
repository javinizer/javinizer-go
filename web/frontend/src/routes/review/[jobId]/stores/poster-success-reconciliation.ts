import type { BatchJobResponse, Movie, PosterCropResponse } from '$lib/api/types';
import { siblingResultFilePaths } from './poster-crop-sync';

export function reconcilePosterSuccess(
	job: BatchJobResponse,
	editedMovies: ReadonlyMap<string, Movie>,
	resultId: string,
	response: Pick<PosterCropResponse, 'revision' | 'revisions'>,
	transformMovie: (movie: Movie) => Movie,
): { job: BatchJobResponse; editedMovieUpdates: Map<string, Movie> } {
	const partPaths = siblingResultFilePaths(job.results, resultId);
	const updatedJob: BatchJobResponse = { ...job, results: { ...job.results } };
	for (const filePath of partPaths) {
		const result = updatedJob.results[filePath];
		if (result?.movie) {
			updatedJob.results[filePath] = { ...result, movie: transformMovie(result.movie) };
		}
	}

	if (response.revisions && Object.keys(response.revisions).length > 0) {
		const resultToPath = new Map(
			Object.entries(updatedJob.results).map(([filePath, result]) => [result.result_id, filePath]),
		);
		for (const [id, revision] of Object.entries(response.revisions)) {
			const filePath = resultToPath.get(id);
			if (filePath) {
				updatedJob.results[filePath] = { ...updatedJob.results[filePath], revision };
			}
		}
	} else if (response.revision !== undefined) {
		for (const [filePath, result] of Object.entries(updatedJob.results)) {
			if (result?.result_id === resultId) {
				updatedJob.results[filePath] = { ...result, revision: response.revision };
			}
		}
	}

	const editedMovieUpdates = new Map<string, Movie>();
	for (const filePath of partPaths) {
		const movie = editedMovies.get(filePath);
		if (movie) editedMovieUpdates.set(filePath, transformMovie(movie));
	}
	return { job: updatedJob, editedMovieUpdates };
}
