import { untrack } from 'svelte';
import { SvelteMap } from 'svelte/reactivity';
import { browser } from '$app/environment';
import { BaseClient } from '$lib/api/clients/common';
import type { FileResult, Movie } from '$lib/api/types';
import equal from 'fast-deep-equal';
import {
	resolvePosterUrl as resolvePosterUrlPure,
	type PosterPreviewOverride,
} from '../review-utils';

export interface ReviewOverlayStorageDeps {
	getJobId: () => string;
	getCurrentResult: () => FileResult | undefined;
}

export function createReviewOverlayStorage(deps: ReviewOverlayStorageDeps) {
	const editedMovies = new SvelteMap<string, Movie>();
	const posterPreviewOverrides = new SvelteMap<string, PosterPreviewOverride>();

	const editedMoviesStorageKey = $derived(`javinizer.review.editedMovies.${deps.getJobId()}`);
	const posterPreviewOverridesStorageKey = $derived(
		`javinizer.review.posterPreviewOverrides.${deps.getJobId()}`,
	);

	function getEffectiveMovie(filePath: string, original: Movie | null | undefined): Movie | null {
		if (!original) return null;
		return editedMovies.get(filePath) || original;
	}

	function resolvePosterUrl(movie: Movie, filePath: string): string | undefined {
		return resolvePosterUrlPure(movie, filePath, posterPreviewOverrides, () =>
			BaseClient.getSessionID(),
		);
	}

	function updateCurrentMovie(movie: Movie) {
		const currentResult = deps.getCurrentResult();
		if (!currentResult?.movie) return;

		const isActuallyModified = !equal(movie, currentResult.movie);

		if (isActuallyModified) {
			editedMovies.delete(currentResult.file_path);
			editedMovies.set(currentResult.file_path, movie);

			if (
				movie.poster_url !== currentResult.movie?.poster_url ||
				movie.cropped_poster_url !== currentResult.movie?.cropped_poster_url
			) {
				posterPreviewOverrides.delete(currentResult.file_path);
			}
		} else {
			editedMovies.delete(currentResult.file_path);
		}
	}

	function resetCurrentMovie() {
		const currentResult = deps.getCurrentResult();
		if (!currentResult?.movie) return;
		editedMovies.delete(currentResult.file_path);
	}

	function clearPosterPreviewOverride() {
		const currentResult = deps.getCurrentResult();
		if (!currentResult) return;
		posterPreviewOverrides.delete(currentResult.file_path);
	}

	function clearEditStorage() {
		if (!browser) return;
		sessionStorage.removeItem(editedMoviesStorageKey);
		sessionStorage.removeItem(posterPreviewOverridesStorageKey);
	}

	function clearEditedMovies() {
		editedMovies.clear();
	}

	function clearPosterPreviewOverrides() {
		posterPreviewOverrides.clear();
	}

	function hasChanges(filePath: string): boolean {
		return editedMovies.has(filePath);
	}

	$effect(() => {
		if (!browser) return;
		untrack(() => {
			editedMovies.clear();
			posterPreviewOverrides.clear();
		});
		const savedEditedMovies = sessionStorage.getItem(editedMoviesStorageKey);
		if (savedEditedMovies) {
			try {
				const parsed = JSON.parse(savedEditedMovies) as Record<string, Movie>;
				untrack(() => {
					for (const [k, v] of Object.entries(parsed)) {
						editedMovies.set(k, v);
					}
				});
			} catch {
				sessionStorage.removeItem(editedMoviesStorageKey);
			}
		}
		const savedOverrides = sessionStorage.getItem(posterPreviewOverridesStorageKey);
		if (savedOverrides) {
			try {
				const parsed = JSON.parse(savedOverrides) as Record<string, PosterPreviewOverride>;
				untrack(() => {
					for (const [k, v] of Object.entries(parsed)) {
						posterPreviewOverrides.set(k, v);
					}
				});
			} catch {
				sessionStorage.removeItem(posterPreviewOverridesStorageKey);
			}
		}
	});

	$effect(() => {
		if (!browser) return;
		if (editedMovies.size === 0) {
			sessionStorage.removeItem(editedMoviesStorageKey);
			return;
		}
		const entries: Record<string, Movie> = {};
		editedMovies.forEach((v, k) => {
			entries[k] = v;
		});
		sessionStorage.setItem(editedMoviesStorageKey, JSON.stringify(entries));
	});

	$effect(() => {
		if (!browser) return;
		if (posterPreviewOverrides.size === 0) {
			sessionStorage.removeItem(posterPreviewOverridesStorageKey);
			return;
		}
		const entries: Record<string, PosterPreviewOverride> = {};
		posterPreviewOverrides.forEach((v, k) => {
			entries[k] = v;
		});
		sessionStorage.setItem(posterPreviewOverridesStorageKey, JSON.stringify(entries));
	});

	return {
		editedMovies,
		posterPreviewOverrides,
		getEffectiveMovie,
		resolvePosterUrl,
		updateCurrentMovie,
		resetCurrentMovie,
		clearPosterPreviewOverride,
		clearEditStorage,
		clearEditedMovies,
		clearPosterPreviewOverrides,
		hasChanges,
	};
}
