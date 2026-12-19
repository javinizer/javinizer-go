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

export function editedMoviesKey(jobId: string): string {
	return `javinizer.review.editedMovies.${jobId}`;
}

export function posterPreviewOverridesKey(jobId: string): string {
	return `javinizer.review.posterPreviewOverrides.${jobId}`;
}

export function removeStoredOverlayPaths(storageKey: string, paths: string[]) {
	if (paths.length === 0 || typeof sessionStorage === 'undefined') return;

	try {
		const raw = sessionStorage.getItem(storageKey);
		if (raw === null) return;
		const parsed = JSON.parse(raw) as Record<string, unknown>;
		if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return;

		let changed = false;
		for (const filePath of new Set(paths)) {
			if (Object.prototype.hasOwnProperty.call(parsed, filePath)) {
				delete parsed[filePath];
				changed = true;
			}
		}
		if (!changed) return;

		if (Object.keys(parsed).length === 0) {
			sessionStorage.removeItem(storageKey);
		} else {
			sessionStorage.setItem(storageKey, JSON.stringify(parsed));
		}
	} catch {
		// Storage may be unavailable or malformed. Leave it intact for recovery.
	}
}

export function persistStoredEditedMovies(
	jobId: string,
	editedMovies: ReadonlyMap<string, Movie>,
): boolean {
	const remaining: Record<string, Movie> = {};
	for (const [fp, mv] of editedMovies) remaining[fp] = mv;
	const key = editedMoviesKey(jobId);
	try {
		if (Object.keys(remaining).length > 0) {
			sessionStorage.setItem(key, JSON.stringify(remaining));
		} else {
			sessionStorage.removeItem(key);
		}
		return true;
	} catch {
		return false;
	}
}

export interface ReviewOverlayStorageDeps {
	getJobId: () => string;
	getCurrentResult: () => FileResult | undefined;
}

export function createReviewOverlayStorage(deps: ReviewOverlayStorageDeps) {
	const editedMovies = new SvelteMap<string, Movie>();
	const posterPreviewOverrides = new SvelteMap<string, PosterPreviewOverride>();

	const editedMoviesStorageKey = $derived(editedMoviesKey(deps.getJobId()));
	const posterPreviewOverridesStorageKey = $derived(posterPreviewOverridesKey(deps.getJobId()));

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
