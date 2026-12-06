import { SvelteMap } from 'svelte/reactivity';
import type { FileResult, Movie } from '$lib/api/types';
import { BaseClient } from '$lib/api/clients/common';
import {
	clamp,
	getDefaultPosterCropBox,
	restoreCropBox,
	type PosterCropBox,
	type PosterCropMetrics,
	type PosterCropState,
} from '../review-utils';

function sessionParam(): string {
	const sid = BaseClient.getSessionID();
	return sid ? `?session=${encodeURIComponent(sid)}` : '';
}

export interface PosterCropDragState {
	startX: number;
	startY: number;
	originX: number;
	originY: number;
}

export interface PosterAssetIdentity {
	revision: number;
	fingerprint: string;
}

export interface ReviewPosterCropStoreDeps {
	getBrowser: () => boolean;
	getJobId: () => string;
	isCurrentOperation?: (jobId: string, generation: number) => boolean;
	getRouteGeneration?: () => number;
	getCurrentMovie: () => Movie | null;
	getCurrentResult: () => FileResult | undefined;
	getCropAssetIdentity?: () => Promise<PosterAssetIdentity | null>;
	prepareCropAsset?: (
		sourceURL: string,
	) => Promise<{ displayURL: string; identity: PosterAssetIdentity }>;
	releaseCropAsset?: (displayURL: string) => void;
	applyPosterFromUrlAsync: (resultId: string, url: string) => Promise<void>;
	mutatePosterCropAsync: (
		jobId: string,
		resultId: string,
		crop: PosterCropBox,
		maxPosterHeight?: number,
		identity?: PosterAssetIdentity,
	) => Promise<void>;
	now?: () => number;
}

export async function fetchPreparedCropAsset(sourceURL: string): Promise<{
	displayURL: string;
	identity: PosterAssetIdentity;
}> {
	const response = await fetch(sourceURL, {
		method: 'GET',
		credentials: 'same-origin',
		cache: 'no-store',
		headers: BaseClient.getSessionID() ? { 'X-Session-ID': BaseClient.getSessionID()! } : {},
	});
	if (!response.ok) {
		throw new Error('poster source request failed');
	}
	const rawRevision = response.headers.get('X-Poster-Revision');
	const fingerprint = (response.headers.get('X-Poster-Fingerprint') ?? '').toLowerCase();
	const revision = rawRevision === null ? Number.NaN : Number(rawRevision);
	if (!Number.isSafeInteger(revision) || revision < 0 || !/^[0-9a-f]{64}$/.test(fingerprint)) {
		throw new Error('poster source identity is unavailable');
	}
	const body = await response.blob();
	return {
		displayURL: URL.createObjectURL(body),
		identity: { revision, fingerprint },
	};
}

export function revokeCropAssetURL(displayURL: string): void {
	if (displayURL.startsWith('blob:')) URL.revokeObjectURL(displayURL);
}

export function createReviewPosterCropStore(deps: ReviewPosterCropStoreDeps) {
	const now = deps.now ?? Date.now;
	let showPosterCropModal = $state(false);
	let posterCropLoadError = $state<string | null>(null);
	let cropSourceURL = $state('');
	let cropImageElement = $state<HTMLImageElement | null>(null);
	let cropMetrics = $state<PosterCropMetrics | null>(null);
	let cropBox = $state<PosterCropBox | null>(null);
	let maxPosterHeight = $state<number | null>(null);
	let cropDragState = $state<PosterCropDragState | null>(null);
	let cropApplying = $state(false);
	let posterCropStates = new SvelteMap<string, PosterCropState>();

	let cropAssetIdentity: PosterAssetIdentity | null = null;
	let cropAssetPreparing = false;
	let cropAssetGeneration = 0;
	let cropDisplayURL: string | null = null;

	function discardPreparedCropAsset() {
		cropAssetGeneration += 1;
		cropAssetPreparing = false;
		cropAssetIdentity = null;
		if (cropDisplayURL) {
			deps.releaseCropAsset?.(cropDisplayURL);
			cropDisplayURL = null;
		}
	}

	function refreshPosterCropMetrics() {
		if (!cropImageElement || !cropMetrics) return;

		const displayWidth = cropImageElement.clientWidth;
		const displayHeight = cropImageElement.clientHeight;
		if (displayWidth <= 0 || displayHeight <= 0) return;

		cropMetrics = {
			...cropMetrics,
			displayWidth,
			displayHeight,
			imageOffsetX: cropImageElement.offsetLeft,
			imageOffsetY: cropImageElement.offsetTop,
		};
	}

	function handlePosterCropImageLoad(event: Event) {
		if (cropAssetPreparing) return;
		posterCropLoadError = null;

		const imageElement = event.currentTarget as HTMLImageElement | null;
		if (!imageElement) return;
		cropImageElement = imageElement;

		const sourceWidth = imageElement.naturalWidth;
		const sourceHeight = imageElement.naturalHeight;
		if (sourceWidth <= 0 || sourceHeight <= 0) {
			posterCropLoadError = 'Failed to read poster dimensions';
			return;
		}

		const displayWidth = imageElement.clientWidth;
		const displayHeight = imageElement.clientHeight;
		if (displayWidth <= 0 || displayHeight <= 0) {
			posterCropLoadError = 'Failed to measure poster layout';
			return;
		}

		cropMetrics = {
			sourceWidth,
			sourceHeight,
			displayWidth,
			displayHeight,
			imageOffsetX: imageElement.offsetLeft,
			imageOffsetY: imageElement.offsetTop,
		};

		const currentResult = deps.getCurrentResult();
		const savedCrop = currentResult ? posterCropStates.get(currentResult.file_path) : undefined;

		cropBox = savedCrop
			? restoreCropBox(savedCrop, sourceWidth, sourceHeight)
			: getDefaultPosterCropBox(sourceWidth, sourceHeight);

		refreshPosterCropMetrics();
	}

	function getLegacyPosterCropSourceURL(sourceURL: string): string | null {
		if (!sourceURL.includes('-full.jpg')) return null;
		const currentMovie = deps.getCurrentMovie();
		if (!currentMovie) return null;
		const posterMovieId =
			deps.getCurrentResult()?.movie?.id || deps.getCurrentResult()?.movie_id || currentMovie.id;
		const fallbackURL = `/api/v1/temp/posters/${deps.getJobId()}/${posterMovieId}.jpg${sessionParam()}`;
		return `${fallbackURL}${fallbackURL.includes('?') ? '&' : '?'}v=${now()}`;
	}

	function handlePosterCropImageError() {
		const fallbackURL = getLegacyPosterCropSourceURL(cropSourceURL);
		if (fallbackURL) {
			cropSourceURL = fallbackURL;
			return;
		}

		posterCropLoadError = 'Poster source is not available for manual cropping';
		cropMetrics = null;
		cropBox = null;
	}

	function openPosterCropModal() {
		const currentMovie = deps.getCurrentMovie();
		if (!currentMovie) return;

		const currentResult = deps.getCurrentResult();
		const effectiveSourceOf = (movie: { poster_url?: string; cover_url?: string }) =>
			movie.poster_url || movie.cover_url || '';
		const currentEffective = effectiveSourceOf(currentMovie);
		const storedEffective = currentResult?.movie ? effectiveSourceOf(currentResult.movie) : '';
		if (currentEffective !== storedEffective) {
			cropSourceURL = '';
			posterCropLoadError =
				'Poster URL was changed but not applied. Apply it with "Poster from URL" first, then crop.';
			cropMetrics = null;
			cropBox = null;
			showPosterCropModal = true;
			return;
		}
		const posterMovieId = currentResult?.movie?.id || currentResult?.movie_id || currentMovie.id;
		const sourceURL = `/api/v1/temp/posters/${deps.getJobId()}/${posterMovieId}-full.jpg${sessionParam()}`;
		const resolvedSourceURL = `${sourceURL}${sourceURL.includes('?') ? '&' : '?'}v=${now()}`;
		discardPreparedCropAsset();
		cropAssetPreparing = Boolean(deps.prepareCropAsset);
		cropSourceURL = deps.prepareCropAsset
			? 'data:image/gif;base64,R0lGODlhAQABAAD/ACwAAAAAAQABAAACADs='
			: resolvedSourceURL;
		posterCropLoadError = null;
		cropMetrics = null;
		cropBox = null;
		maxPosterHeight = null;
		cropImageElement = null;
		cropDragState = null;
		showPosterCropModal = true;

		if (deps.prepareCropAsset) {
			const generation = cropAssetGeneration;
			const prepareCropAsset = deps.prepareCropAsset;
			const installPreparedCropAsset = (asset: {
				displayURL: string;
				identity: PosterAssetIdentity;
			}) => {
				if (generation !== cropAssetGeneration) {
					deps.releaseCropAsset?.(asset.displayURL);
					return;
				}
				cropAssetIdentity = asset.identity;
				cropAssetPreparing = false;
				cropDisplayURL = asset.displayURL;
				cropSourceURL = asset.displayURL;
			};
			const failPreparedCropAsset = () => {
				if (generation !== cropAssetGeneration) return;
				cropAssetPreparing = false;
				cropAssetIdentity = null;
				posterCropLoadError = 'Unable to load the installed poster source for manual cropping';
				cropMetrics = null;
				cropBox = null;
			};
			const prepare = (sourceURLToPrepare: string, allowLegacyFallback: boolean) => {
				void prepareCropAsset(sourceURLToPrepare)
					.then(installPreparedCropAsset)
					.catch(() => {
						if (generation !== cropAssetGeneration) return;
						const fallbackURL = allowLegacyFallback
							? getLegacyPosterCropSourceURL(resolvedSourceURL)
							: null;
						if (fallbackURL) {
							prepare(fallbackURL, false);
							return;
						}
						failPreparedCropAsset();
					});
			};
			prepare(resolvedSourceURL, true);
		}
	}

	function movePosterCropBox(event: MouseEvent) {
		if (!cropDragState || !cropBox) return;

		event.preventDefault();
		refreshPosterCropMetrics();
		if (!cropMetrics) return;

		const scaleX = cropMetrics.displayWidth / cropMetrics.sourceWidth;
		const scaleY = cropMetrics.displayHeight / cropMetrics.sourceHeight;
		if (scaleX <= 0 || scaleY <= 0) return;

		const deltaXSource = (event.clientX - cropDragState.startX) / scaleX;
		const deltaYSource = (event.clientY - cropDragState.startY) / scaleY;
		const maxX = Math.max(0, cropMetrics.sourceWidth - cropBox.width);
		const maxY = Math.max(0, cropMetrics.sourceHeight - cropBox.height);

		cropBox = {
			...cropBox,
			x: clamp(Math.round(cropDragState.originX + deltaXSource), 0, maxX),
			y: clamp(Math.round(cropDragState.originY + deltaYSource), 0, maxY),
		};
	}

	function stopPosterCropDrag() {
		cropDragState = null;
		if (!deps.getBrowser()) return;
		window.removeEventListener('mousemove', movePosterCropBox);
		window.removeEventListener('mouseup', stopPosterCropDrag);
	}

	function closePosterCropModal() {
		stopPosterCropDrag();
		discardPreparedCropAsset();
		showPosterCropModal = false;
	}

	function startPosterCropDrag(event: MouseEvent) {
		if (!deps.getBrowser() || event.button !== 0 || !cropMetrics || !cropBox) return;

		event.preventDefault();
		cropDragState = {
			startX: event.clientX,
			startY: event.clientY,
			originX: cropBox.x,
			originY: cropBox.y,
		};

		window.addEventListener('mousemove', movePosterCropBox);
		window.addEventListener('mouseup', stopPosterCropDrag);
	}

	function resetPosterCropBox() {
		if (!cropMetrics) return;
		cropBox = getDefaultPosterCropBox(cropMetrics.sourceWidth, cropMetrics.sourceHeight);
	}

	function getPosterCropOverlayStyle(): string {
		if (!cropMetrics || !cropBox) return '';

		const scaleX = cropMetrics.displayWidth / cropMetrics.sourceWidth;
		const scaleY = cropMetrics.displayHeight / cropMetrics.sourceHeight;
		const left = Math.round(cropMetrics.imageOffsetX + cropBox.x * scaleX);
		const top = Math.round(cropMetrics.imageOffsetY + cropBox.y * scaleY);
		const width = Math.round(cropBox.width * scaleX);
		const height = Math.round(cropBox.height * scaleY);

		return `left:${left}px;top:${top}px;width:${width}px;height:${height}px;box-shadow:0 0 0 9999px rgba(0,0,0,0.45);`;
	}

	async function applyPosterCrop() {
		const currentMovie = deps.getCurrentMovie();
		const currentResult = deps.getCurrentResult();
		if (!currentMovie || !currentResult || !cropBox) return;

		const operationJobId = deps.getJobId();
		const operationGeneration = deps.getRouteGeneration?.() ?? 0;
		const isCurrentOperation = () =>
			!deps.isCurrentOperation || deps.isCurrentOperation(operationJobId, operationGeneration);
		cropApplying = true;
		try {
			const serverPosterUrl = currentResult.movie?.poster_url;
			if (
				currentMovie.poster_url &&
				serverPosterUrl &&
				currentMovie.poster_url !== serverPosterUrl
			) {
				await deps.applyPosterFromUrlAsync(currentResult.result_id, currentMovie.poster_url);
				if (!isCurrentOperation()) return;
			}

			let identity = cropAssetIdentity;
			if (deps.prepareCropAsset) {
				if (cropAssetPreparing || !identity) {
					posterCropLoadError =
						'Unable to verify the displayed poster source. Reopen the crop and try again.';
					return;
				}
			} else if (deps.getCropAssetIdentity) {
				try {
					identity = await deps.getCropAssetIdentity();
					if (!isCurrentOperation()) return;
				} catch {
					posterCropLoadError =
						'Unable to verify the installed poster source. Reopen the crop and try again.';
					return;
				}
				if (!identity) {
					posterCropLoadError =
						'Unable to verify the installed poster source. Reopen the crop and try again.';
					return;
				}
			}
			if (!isCurrentOperation()) return;
			if (identity) {
				await deps.mutatePosterCropAsync(
					deps.getJobId(),
					currentResult.result_id,
					cropBox,
					maxPosterHeight ?? undefined,
					identity,
				);
			} else {
				await deps.mutatePosterCropAsync(
					deps.getJobId(),
					currentResult.result_id,
					cropBox,
					maxPosterHeight ?? undefined,
				);
			}
		} catch {
		} finally {
			if (isCurrentOperation()) cropApplying = false;
		}
	}

	function handleWindowResize() {
		if (!showPosterCropModal) return;
		refreshPosterCropMetrics();
	}

	function cleanup() {
		stopPosterCropDrag();
		discardPreparedCropAsset();
	}

	function resetForJob() {
		showPosterCropModal = false;
		posterCropLoadError = null;
		cropSourceURL = '';
		cropImageElement = null;
		cropMetrics = null;
		cropBox = null;
		maxPosterHeight = null;
		cropDragState = null;
		cropApplying = false;
		posterCropStates.clear();
	}

	function loadFromStorage(storageKey: string) {
		if (!deps.getBrowser()) return;
		const savedCrops = localStorage.getItem(storageKey);
		if (!savedCrops) return;
		try {
			const parsed = JSON.parse(savedCrops) as Record<string, PosterCropState>;
			for (const [key, value] of Object.entries(parsed)) {
				posterCropStates.set(key, value);
			}
		} catch {
			localStorage.removeItem(storageKey);
		}
	}

	function persistToStorage(storageKey: string) {
		if (!deps.getBrowser() || posterCropStates.size === 0) return;
		const entries: Record<string, PosterCropState> = {};
		posterCropStates.forEach((v, k) => {
			entries[k] = v;
		});
		localStorage.setItem(storageKey, JSON.stringify(entries));
	}

	return {
		get showPosterCropModal() {
			return showPosterCropModal;
		},
		set showPosterCropModal(v: boolean) {
			showPosterCropModal = v;
		},
		get posterCropLoadError() {
			return posterCropLoadError;
		},
		set posterCropLoadError(v: string | null) {
			posterCropLoadError = v;
		},
		get cropSourceURL() {
			return cropSourceURL;
		},
		set cropSourceURL(v: string) {
			cropSourceURL = v;
		},
		get cropImageElement() {
			return cropImageElement;
		},
		set cropImageElement(v: HTMLImageElement | null) {
			cropImageElement = v;
		},
		get cropMetrics() {
			return cropMetrics;
		},
		set cropMetrics(v: PosterCropMetrics | null) {
			cropMetrics = v;
		},
		get cropBox() {
			return cropBox;
		},
		set cropBox(v: PosterCropBox | null) {
			cropBox = v;
		},
		get maxPosterHeight() {
			return maxPosterHeight;
		},
		set maxPosterHeight(v: number | null) {
			maxPosterHeight = v;
		},
		get cropDragState() {
			return cropDragState;
		},
		set cropDragState(v: PosterCropDragState | null) {
			cropDragState = v;
		},
		get cropApplying() {
			return cropApplying;
		},
		set cropApplying(v: boolean) {
			cropApplying = v;
		},
		get posterCropStates() {
			return posterCropStates;
		},
		refreshPosterCropMetrics,
		handlePosterCropImageLoad,
		handlePosterCropImageError,
		openPosterCropModal,
		closePosterCropModal,
		startPosterCropDrag,
		stopPosterCropDrag,
		resetPosterCropBox,
		getPosterCropOverlayStyle,
		applyPosterCrop,
		handleWindowResize,
		cleanup,
		resetForJob,
		loadFromStorage,
		persistToStorage,
	};
}
