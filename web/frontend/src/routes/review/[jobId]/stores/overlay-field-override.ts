import type { Movie } from '$lib/api/types';

export function overlayFieldOverride(target: Movie, field: string, src: Movie): void {
	switch (field) {
		case 'title':
		case 'display_title':
			target.title = src.title;
			target.display_title = src.display_title;
			break;
		case 'content_id':
			target.code = src.code;
			break;
		case 'release_date':
			target.release_date = src.release_date;
			target.release_year = src.release_year;
			break;
		case 'poster_url':
		case 'should_crop_poster':
			(target as unknown as Record<string, unknown>)[field] = (
				src as unknown as Record<string, unknown>
			)[field];
			target.cropped_poster_url = src.cropped_poster_url;
			target.poster_crop_bounds = src.poster_crop_bounds ?? null;
			target.poster_crop_source_full = src.poster_crop_source_full ?? false;
			break;
		case 'cover_url':
			(target as unknown as Record<string, unknown>)[field] = (
				src as unknown as Record<string, unknown>
			)[field];
			if (!target.poster_url) {
				target.cropped_poster_url = src.cropped_poster_url;
				target.poster_crop_bounds = src.poster_crop_bounds ?? null;
				target.poster_crop_source_full = src.poster_crop_source_full ?? false;
			}
			break;
		case 'actresses':
		case 'actress':
			target.actresses = src.actresses;
			target.credits = src.credits;
			target.cast_version = src.cast_version;
			target.actress_order_version = src.actress_order_version;
			delete target.actress_order;
			break;
		default:
			(target as unknown as Record<string, unknown>)[field] = (
				src as unknown as Record<string, unknown>
			)[field];
			break;
	}
}
