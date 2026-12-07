import { browser } from '$app/environment';
import { VIEW_URL_PARAM, type ReviewViewMode } from '$lib/utils/review-tab-sync';

const SHOW_FIELD_SCRAPER_SOURCES_KEY = 'javinizer.review.showFieldScraperSources';
const VIEW_MODE_KEY = 'javinizer.review.viewMode';

function urlParamToViewMode(param: string | null): ReviewViewMode | null {
	if (param === 'detail') return 'detail';
	if (param === 'poster') return 'grid-poster';
	if (param === 'cover') return 'grid-cover';
	return null;
}

export function createReviewViewPrefs() {
	let showFieldScraperSources = $state(false);
	let viewMode = $state<ReviewViewMode>('detail');
	let viewModeInitialized = $state(false);

	$effect(() => {
		if (!browser) return;
		localStorage.setItem(
			SHOW_FIELD_SCRAPER_SOURCES_KEY,
			showFieldScraperSources ? 'true' : 'false',
		);
	});

	$effect(() => {
		if (!browser) return;
		if (!viewModeInitialized) return;
		localStorage.setItem(VIEW_MODE_KEY, viewMode);
	});

	function initFromStorage(defaultReviewView: string | undefined) {
		if (!browser) return;
		showFieldScraperSources = localStorage.getItem(SHOW_FIELD_SCRAPER_SOURCES_KEY) === 'true';
		const savedViewMode = localStorage.getItem(VIEW_MODE_KEY);
		const urlViewMode = urlParamToViewMode(
			new URL(window.location.href).searchParams.get(VIEW_URL_PARAM),
		);
		if (urlViewMode) {
			viewMode = urlViewMode;
		} else if (
			savedViewMode === 'grid-cover' ||
			savedViewMode === 'grid-poster' ||
			savedViewMode === 'grid'
		) {
			viewMode = savedViewMode === 'grid' ? 'grid-poster' : savedViewMode;
		} else {
			const cfgDefault = defaultReviewView ?? 'grid-poster';
			if (cfgDefault === 'grid-cover' || cfgDefault === 'grid-poster' || cfgDefault === 'detail') {
				viewMode = cfgDefault;
			} else {
				console.warn(
					`Invalid webui.default_review_view value "${cfgDefault}", falling back to "grid-poster"`,
				);
				viewMode = 'grid-poster';
			}
		}
		viewModeInitialized = true;
	}

	return {
		get showFieldScraperSources() {
			return showFieldScraperSources;
		},
		set showFieldScraperSources(v: boolean) {
			showFieldScraperSources = v;
		},
		get viewMode() {
			return viewMode;
		},
		set viewMode(v: ReviewViewMode) {
			viewMode = v;
		},
		get viewModeInitialized() {
			return viewModeInitialized;
		},
		initFromStorage,
	};
}
