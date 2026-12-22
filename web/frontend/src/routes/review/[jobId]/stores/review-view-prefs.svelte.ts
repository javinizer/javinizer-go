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

class ReviewViewPrefs {
	showFieldScraperSources = $state(false);
	viewMode = $state<ReviewViewMode>('detail');
	viewModeInitialized = $state(false);

	constructor() {
		$effect(() => {
			if (!browser) return;
			localStorage.setItem(
				SHOW_FIELD_SCRAPER_SOURCES_KEY,
				this.showFieldScraperSources ? 'true' : 'false',
			);
		});
		$effect(() => {
			if (!browser || !this.viewModeInitialized) return;
			localStorage.setItem(VIEW_MODE_KEY, this.viewMode);
		});
	}

	initFromStorage = (defaultReviewView: string | undefined) => {
		if (!browser) return;
		this.showFieldScraperSources = localStorage.getItem(SHOW_FIELD_SCRAPER_SOURCES_KEY) === 'true';
		const savedViewMode = localStorage.getItem(VIEW_MODE_KEY);
		const urlViewMode = urlParamToViewMode(
			new URL(window.location.href).searchParams.get(VIEW_URL_PARAM),
		);
		if (urlViewMode) {
			this.viewMode = urlViewMode;
		} else if (
			savedViewMode === 'grid-cover' ||
			savedViewMode === 'grid-poster' ||
			savedViewMode === 'grid'
		) {
			this.viewMode = savedViewMode === 'grid' ? 'grid-poster' : savedViewMode;
		} else {
			const cfgDefault = defaultReviewView ?? 'grid-poster';
			if (cfgDefault === 'grid-cover' || cfgDefault === 'grid-poster' || cfgDefault === 'detail') {
				this.viewMode = cfgDefault;
			} else {
				console.warn(
					`Invalid webui.default_review_view value "${cfgDefault}", falling back to "grid-poster"`,
				);
				this.viewMode = 'grid-poster';
			}
		}
		this.viewModeInitialized = true;
	};
}

export function createReviewViewPrefs() {
	return new ReviewViewPrefs();
}
