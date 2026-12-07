import { apiClient } from '$lib/api/client';
import type {
	BatchJobResponse,
	ExistingNFOResponse,
	FieldDifference,
	FileResult,
	Movie,
} from '$lib/api/types';
import { confirmDialog } from '$lib/stores/dialog.svelte';
import { clearCropGeometry, siblingResultFilePaths } from './poster-crop-sync';
import * as m from '$lib/paraglide/messages';

export interface ReviewMediaActionsDeps {
	getJobId: () => string;
	getJob: () => BatchJobResponse | null;
	getCurrentResult: () => FileResult | undefined;
	getCurrentMovie: () => Movie | null;
	getEditedMovies: () => Map<string, Movie>;
	updateCurrentMovie: (movie: Movie) => void;
	clearPosterPreviewOverride: () => void;
	applyPosterFromUrl: (resultId: string, url: string) => void;
}

export function createReviewMediaActions(deps: ReviewMediaActionsDeps) {
	let showImageViewer = $state(false);
	let imageViewerImages = $state<string[]>([]);
	let imageViewerIndex = $state(0);
	let imageViewerTitle = $state<string | undefined>(undefined);

	let existingNfo = $state<ExistingNFOResponse | null>(null);
	let nfoDifferences = $state<FieldDifference[] | undefined>(undefined);
	let existingNfoTimer: ReturnType<typeof setTimeout> | undefined;
	let existingNfoGen = 0;

	const posterBaseline = $derived.by(() => {
		const currentResult = deps.getCurrentResult();
		if (!currentResult || !currentResult.movie) return undefined;
		const loaded = currentResult.movie;
		return {
			poster_url: loaded.original_poster_url || loaded.poster_url || '',
			cropped_poster_url: loaded.original_cropped_poster_url || loaded.cropped_poster_url || '',
			should_crop_poster: loaded.original_should_crop_poster ?? loaded.should_crop_poster ?? false,
		};
	});

	const coverBaseline = $derived.by(() => {
		const currentResult = deps.getCurrentResult();
		if (!currentResult || !currentResult.movie) return undefined;
		const loaded = currentResult.movie;
		return loaded.original_cover_url || loaded.cover_url || '';
	});

	const canResetPoster = $derived.by(() => {
		const currentResult = deps.getCurrentResult();
		const currentMovie = deps.getCurrentMovie();
		if (!currentResult || !currentMovie) return false;
		const original = posterBaseline;
		if (!original) return false;
		if (!original.poster_url && currentMovie.poster_crop_bounds == null) return false;
		return (
			currentMovie.poster_url !== original.poster_url ||
			currentMovie.cropped_poster_url !== original.cropped_poster_url ||
			currentMovie.should_crop_poster !== original.should_crop_poster ||
			currentMovie.poster_crop_bounds != null
		);
	});

	const canResetCover = $derived.by(() => {
		const currentResult = deps.getCurrentResult();
		const currentMovie = deps.getCurrentMovie();
		if (!currentResult || !currentMovie) return false;
		const original = coverBaseline;
		if (original === undefined || original === '') return false;
		return currentMovie.cover_url !== original;
	});

	function resetPoster() {
		const currentResult = deps.getCurrentResult();
		const currentMovie = deps.getCurrentMovie();
		if (!currentResult || !currentMovie) return;
		const original = posterBaseline;
		if (!original) return;
		if (!original.poster_url && currentMovie.poster_crop_bounds == null) return;

		const posterChanged =
			currentMovie.poster_url !== original.poster_url ||
			currentMovie.cropped_poster_url !== original.cropped_poster_url ||
			currentMovie.should_crop_poster !== original.should_crop_poster ||
			currentMovie.poster_crop_bounds != null;
		if (!posterChanged) return;

		if (original.poster_url !== '' && original.poster_url !== currentMovie.poster_url) {
			deps.applyPosterFromUrl(currentResult.result_id, original.poster_url);
		} else {
			deps.updateCurrentMovie(
				clearCropGeometry({
					...currentMovie,
					cropped_poster_url: original.cropped_poster_url,
					should_crop_poster: original.should_crop_poster,
				}),
			);
			const job = deps.getJob();
			if (job) {
				const editedMovies = deps.getEditedMovies();
				for (const fp of siblingResultFilePaths(
					job.results as Record<string, FileResult>,
					currentResult.result_id,
				)) {
					if (fp === currentResult.file_path) continue;
					const sibling = editedMovies.get(fp);
					if (sibling) {
						editedMovies.set(
							fp,
							clearCropGeometry({
								...sibling,
								poster_url: original.poster_url,
								cropped_poster_url: original.cropped_poster_url,
								should_crop_poster: original.should_crop_poster,
							}),
						);
					}
				}
			}
			deps.clearPosterPreviewOverride();
		}
	}

	function resetCover() {
		const currentResult = deps.getCurrentResult();
		const currentMovie = deps.getCurrentMovie();
		if (!currentResult || !currentMovie) return;
		const original = coverBaseline;
		if (original === undefined || original === '') return;
		if (currentMovie.cover_url === original) return;
		deps.updateCurrentMovie({ ...currentMovie, cover_url: original });
	}

	async function useScreenshotAsPoster(url: string) {
		const targetJobId = deps.getJobId();
		const currentResult = deps.getCurrentResult();
		const currentMovie = deps.getCurrentMovie();
		if (!currentMovie || !currentResult) return;
		const targetResultId = currentResult.result_id;
		const targetFilePath = currentResult.file_path;

		const confirmed = await confirmDialog(
			m.review_set_as_poster_title(),
			m.review_set_as_poster_confirm(),
		);
		if (!confirmed) return;

		const latestResult = deps.getCurrentResult();
		const latestMovie = deps.getCurrentMovie();
		if (
			deps.getJobId() !== targetJobId ||
			latestResult?.result_id !== targetResultId ||
			latestResult?.file_path !== targetFilePath ||
			!latestMovie
		) {
			return;
		}

		deps.clearPosterPreviewOverride();
		deps.applyPosterFromUrl(latestResult.result_id, url);
	}

	async function useScreenshotAsCover(url: string) {
		const targetJobId = deps.getJobId();
		const currentResult = deps.getCurrentResult();
		const currentMovie = deps.getCurrentMovie();
		if (!currentMovie || !currentResult) return;
		const targetResultId = currentResult.result_id;
		const targetFilePath = currentResult.file_path;

		const confirmed = await confirmDialog(
			m.review_set_as_cover_title(),
			m.review_set_as_cover_confirm(),
		);
		if (!confirmed) return;

		const latestResult = deps.getCurrentResult();
		const latestMovie = deps.getCurrentMovie();
		if (
			deps.getJobId() !== targetJobId ||
			latestResult?.result_id !== targetResultId ||
			latestResult?.file_path !== targetFilePath ||
			!latestMovie
		) {
			return;
		}

		deps.updateCurrentMovie({ ...latestMovie, cover_url: url });
	}

	function previewImageURL(url: string | undefined): string {
		if (!url) return '';
		if (url.startsWith('/api/v1/') || url.startsWith('/')) return url;
		return apiClient.getPreviewImageURL(url);
	}

	function openScreenshotViewer(index: number) {
		const currentMovie = deps.getCurrentMovie();
		if (!currentMovie?.screenshot_urls) return;
		imageViewerImages = currentMovie.screenshot_urls.map((url) => previewImageURL(url));
		imageViewerIndex = index;
		imageViewerTitle = undefined;
		showImageViewer = true;
	}

	function openCoverViewer() {
		const currentMovie = deps.getCurrentMovie();
		if (!currentMovie?.cover_url) return;
		imageViewerImages = [previewImageURL(currentMovie.cover_url)];
		imageViewerIndex = 0;
		imageViewerTitle = 'Cover/Fanart';
		showImageViewer = true;
	}

	function closeImageViewer() {
		showImageViewer = false;
	}

	$effect(() => {
		const jid = deps.getJobId();
		const rid = deps.getCurrentResult()?.result_id;
		const gen = ++existingNfoGen;
		if (existingNfoTimer) clearTimeout(existingNfoTimer);
		if (!jid || !rid) {
			existingNfo = null;
			nfoDifferences = undefined;
			return;
		}
		existingNfo = null;
		nfoDifferences = undefined;
		existingNfoTimer = setTimeout(async () => {
			try {
				const resp = await apiClient.getExistingNFO(jid, rid);
				if (gen !== existingNfoGen) return;
				existingNfo = resp;
				nfoDifferences = resp.nfo_differences;
			} catch {
				if (gen !== existingNfoGen) return;
				existingNfo = null;
				nfoDifferences = undefined;
			}
		}, 200);
		return () => {
			if (existingNfoTimer) clearTimeout(existingNfoTimer);
		};
	});

	function resetForJob() {
		if (existingNfoTimer) clearTimeout(existingNfoTimer);
		existingNfoGen += 1;
		showImageViewer = false;
		imageViewerImages = [];
		imageViewerIndex = 0;
		imageViewerTitle = undefined;
		existingNfo = null;
		nfoDifferences = undefined;
	}

	return {
		get showImageViewer() {
			return showImageViewer;
		},
		set showImageViewer(v: boolean) {
			showImageViewer = v;
		},
		get imageViewerImages() {
			return imageViewerImages;
		},
		set imageViewerImages(v: string[]) {
			imageViewerImages = v;
		},
		get imageViewerIndex() {
			return imageViewerIndex;
		},
		set imageViewerIndex(v: number) {
			imageViewerIndex = v;
		},
		get imageViewerTitle() {
			return imageViewerTitle;
		},
		set imageViewerTitle(v: string | undefined) {
			imageViewerTitle = v;
		},
		get existingNfo() {
			return existingNfo;
		},
		get nfoDifferences() {
			return nfoDifferences;
		},
		get canResetPoster() {
			return canResetPoster;
		},
		get canResetCover() {
			return canResetCover;
		},
		resetPoster,
		resetCover,
		useScreenshotAsPoster,
		useScreenshotAsCover,
		previewImageURL,
		openScreenshotViewer,
		openCoverViewer,
		closeImageViewer,
		resetForJob,
	};
}
